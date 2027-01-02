package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/plori-ai/plori-device/devicewire"
)

func deviceError(code devicewire.ErrorCode) error {
	return fmt.Errorf("%w", code)
}

func (c *Core) Tools(ctx context.Context, server devicewire.Server) ([]*mcp.Tool, error) {
	c.mu.Lock()
	srv := c.enabledServer(server)
	c.mu.Unlock()
	if srv == nil || server == devicewire.ServerFiles {
		return nil, deviceError(devicewire.ErrCapabilityOff)
	}
	a, b := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(WithRunScope(ctx, RunScope{Local: true}), b, nil)
	if err != nil {
		return nil, err
	}
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "plori-desktop", Version: "1"}, nil)
	cs, err := client.Connect(ctx, a, nil)
	if err != nil {
		return nil, err
	}
	defer cs.Close()
	var tools []*mcp.Tool
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

func (c *Core) Call(ctx context.Context, run string, server devicewire.Server, tool string, args json.RawMessage) (*mcp.CallToolResult, error) {
	return c.call(ctx, sessionKey{run: run, server: server, local: true}, tool, args)
}

func (c *Core) CallBrowser(ctx context.Context, run string, remote bool, tool string, args json.RawMessage) (*mcp.CallToolResult, error) {
	return c.call(ctx, sessionKey{run: run, server: devicewire.ServerBrowser, local: true, agentPage: true, remote: remote}, tool, args)
}

func (c *Core) call(ctx context.Context, key sessionKey, tool string, args json.RawMessage) (*mcp.CallToolResult, error) {
	params, err := json.Marshal(mcp.CallToolParamsRaw{Name: tool, Arguments: args})
	if err != nil {
		return nil, err
	}
	payload := fmt.Appendf(nil, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":%s}`, params)
	session, previous, next, failure, err := c.requestSession(ctx, key, "", "")
	if err != nil {
		return nil, err
	}
	if failure != "" {
		return nil, deviceError(failure)
	}
	select {
	case <-previous:
	case <-ctx.Done():
		go func() { <-previous; close(next) }()
		return nil, ctx.Err()
	}
	defer close(next)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := session.dispatch(ctx, ctx, payload)
	if (key.server == devicewire.ServerAndroid || key.server == devicewire.ServerIOS) && session.stopped.Load() {
		return nil, deviceError(devicewire.ErrCapabilityOff)
	}
	if err != nil {
		if key.remote && errors.Is(err, ctx.Err()) {
			return nil, deviceError(devicewire.ErrResultUnknown)
		}
		c.mu.Lock()
		if c.sessions[key] == session {
			c.closeSession(key)
		}
		c.mu.Unlock()
		return nil, deviceError(devicewire.ErrResultUnknown)
	}
	var reply struct {
		Error  *jsonrpc.Error
		Result *mcp.CallToolResult
	}
	if json.Unmarshal(data, &reply) != nil {
		return nil, deviceError(devicewire.ErrResultUnknown)
	}
	if reply.Error != nil {
		if code, ok := devicewire.ErrorCodeFromRPC(int(reply.Error.Code)); ok {
			return nil, deviceError(code)
		}
		return nil, reply.Error
	}
	if reply.Result == nil {
		return nil, deviceError(devicewire.ErrResultUnknown)
	}
	return reply.Result, nil
}

func (c *Core) ReleaseRun(run string) {
	sessionDrains{c.release(run, true)}.wait()
}

func (c *Core) EndRun(run string) {
	c.mu.Lock()
	var drains sessionDrains
	for key := range c.sessions {
		if key.local && key.run == run {
			drains = append(drains, c.closeSession(key))
		}
	}
	for key := range c.stopped {
		if key.local && key.run == run {
			delete(c.stopped, key)
		}
	}
	c.mu.Unlock()
	drains.wait()
}
