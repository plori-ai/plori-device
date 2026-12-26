package core

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/devicewire"
)

type FileHost interface {
	BorrowFolder(RunScope) (Folder, func())
	AcquireFileLease() func()
	StopJobs(string, []string) []string
	RevokeFiles()
}

type Folder interface {
	List(context.Context, devicewire.ComputerListArgs) (devicewire.ComputerListResult, *devicewire.ComputerError)
	Read(context.Context, devicewire.ComputerReadArgs) (devicewire.ComputerReadResult, *devicewire.ComputerError)
	Write(context.Context, devicewire.ComputerWriteArgs) (devicewire.ComputerWriteResult, *devicewire.ComputerError)
	Edit(context.Context, devicewire.ComputerEditArgs) (devicewire.ComputerEditResult, *devicewire.ComputerError)
	Search(context.Context, devicewire.ComputerSearchArgs) (devicewire.ComputerSearchResult, *devicewire.ComputerError)
	Start(context.Context, devicewire.ComputerStartArgs) (devicewire.ComputerRunResult, *devicewire.ComputerError)
	Status(context.Context, devicewire.ComputerJobStatusArgs) (devicewire.ComputerJobStatusResult, *devicewire.ComputerError)
	ListJobs(context.Context, devicewire.ComputerJobListArgs) (devicewire.ComputerJobListResult, *devicewire.ComputerError)
	KillJob(context.Context, devicewire.ComputerJobKillArgs) (devicewire.ComputerJobKillResult, *devicewire.ComputerError)
	ViewImage(context.Context, devicewire.ComputerViewImageArgs) (devicewire.ComputerViewImageResult, *devicewire.ComputerError)
}

func (r *rpcSession) acquireFileLease(host FileHost) {
	r.release = host.AcquireFileLease()
	close(r.hookDone)
}

func (c *Core) RegisterFiles(host FileHost) {
	c.mu.Lock()
	drains := c.closeFilesLocked("")
	c.files = host
	if host == nil {
		delete(c.servers, devicewire.ServerFiles)
	} else {
		if c.servers == nil {
			c.servers = make(map[devicewire.Server]*mcp.Server)
		}
		c.servers[devicewire.ServerFiles] = filesServer(host)
	}
	c.changedLocked()
	c.mu.Unlock()
	drains.wait()
}

func (c *Core) rejectFiles() {
	c.mu.Lock()
	host := c.files
	c.mu.Unlock()
	if host != nil {
		host.RevokeFiles()
	}
}

func (c *Core) disconnectFiles() {
	c.mu.Lock()
	drains := c.closeFilesLocked("")
	c.mu.Unlock()
	drains.wait()
}

func (c *Core) RevokeFolder(grantID string) {
	c.mu.Lock()
	drains := c.closeFilesLocked(grantID)
	c.mu.Unlock()
	drains.wait()
}

func (c *Core) closeFilesLocked(grantID string) sessionDrains {
	var drains sessionDrains
	for key, s := range c.sessions {
		if key.server == devicewire.ServerFiles && (grantID == "" || s.scope.FolderGrantID == grantID) {
			drains = append(drains, c.closeSession(key))
		}
	}
	return drains
}

func filesServer(host FileHost) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: string(devicewire.ServerFiles), Version: "1"}, nil)
	fileTool(s, host, devicewire.ToolComputerList, Folder.List)
	fileTool(s, host, devicewire.ToolComputerRead, Folder.Read)
	fileTool(s, host, devicewire.ToolComputerWrite, Folder.Write)
	fileTool(s, host, devicewire.ToolComputerEdit, Folder.Edit)
	fileTool(s, host, devicewire.ToolComputerSearch, Folder.Search)
	fileTool(s, host, devicewire.ToolComputerRun, Folder.Start)
	fileTool(s, host, devicewire.ToolComputerJobStatus, Folder.Status)
	fileTool(s, host, devicewire.ToolComputerJobList, Folder.ListJobs)
	fileTool(s, host, devicewire.ToolComputerJobKill, Folder.KillJob)
	fileTool(s, host, devicewire.ToolComputerViewImage, Folder.ViewImage)
	return s
}

func fileTool[A, R any](s *mcp.Server, host FileHost, name string, call func(Folder, context.Context, A) (R, *devicewire.ComputerError)) {
	properties := map[string]map[string]string{}
	required := []string{}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[A]()) {
		if field.Anonymous {
			continue
		}
		key, option, _ := strings.Cut(field.Tag.Get("json"), ",")
		kind := field.Type
		if kind.Kind() == reflect.Pointer {
			kind = kind.Elem()
		}
		typ := map[reflect.Kind]string{reflect.String: "string", reflect.Int: "integer", reflect.Int64: "integer", reflect.Bool: "boolean"}[kind.Kind()]
		properties[key] = map[string]string{"type": typ}
		if option != "omitempty" {
			required = append(required, key)
		}
	}
	schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false, "required": required}
	s.AddTool(&mcp.Tool{Name: name, InputSchema: schema}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args A
		if !decodeFileArgs(req.Params.Arguments, properties, required, &args) {
			return fileResult(nil, &devicewire.ComputerError{Code: devicewire.ComputerInvalidArgument, Action: "Check the tool arguments and try again."})
		}
		scope, ok := RunScopeFrom(ctx)
		if ok && scope.RunID != "" && scope.ThreadID != "" && scope.FolderGrantID != "" {
			folder, release := host.BorrowFolder(scope)
			if folder != nil {
				defer release()
				result, problem := call(folder, ctx, args)
				return fileResult(result, problem)
			}
		}
		return fileResult(nil, &devicewire.ComputerError{Code: devicewire.ComputerGrantRevoked, Action: "Choose the folder again in Plori Desktop."})
	})
}

func decodeFileArgs(raw []byte, properties map[string]map[string]string, required []string, args any) bool {
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if !utf8.Valid(raw) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	first, err := d.Token()
	if err != nil || first != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		k, err := d.Token()
		key, ok := k.(string)
		if err != nil || !ok || properties[key] == nil || seen[key] {
			return false
		}
		seen[key] = true
		value, err := d.Token()
		if err != nil || value == nil {
			return false
		}
	}
	for _, key := range required {
		if !seen[key] {
			return false
		}
	}
	if json.Unmarshal(raw, args) != nil {
		return false
	}
	start, ok := args.(*devicewire.ComputerStartArgs)
	return !ok || strings.TrimSpace(start.StartID) != ""
}

func fileResult(value any, problem *devicewire.ComputerError) (*mcp.CallToolResult, error) {
	if problem != nil {
		value = problem
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	content := []mcp.Content{&mcp.TextContent{Text: string(data)}}
	if image, ok := value.(devicewire.ComputerViewImageResult); ok {
		content = append(content, &mcp.ImageContent{Data: image.Data, MIMEType: image.MIMEType})
	}
	return &mcp.CallToolResult{IsError: problem != nil, Content: content}, nil
}
