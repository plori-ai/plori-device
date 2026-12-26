package devicewire

type BrowserToolSchema struct {
	Name  string
	Input map[string]any
}

func BrowserToolSchemas() []BrowserToolSchema {
	defs := []struct {
		name     string
		required []string
	}{
		{ToolBrowserNavigate, []string{ArgURL}},
		{ToolBrowserReadPage, []string{ArgURL, ArgFormat}},
		{ToolBrowserBack, nil},
		{ToolBrowserDescribe, nil},
		{ToolBrowserSettle, nil},
		{ToolBrowserDownloadInfo, []string{ArgSelector}},
		{ToolBrowserScroll, nil},
		{ToolBrowserExpand, []string{ArgSelector}},
		{ToolBrowserClick, []string{ArgSelector}},
		{ToolBrowserUpload, []string{ArgSelector, ArgFiles}},
		{ToolBrowserFill, []string{ArgSelector, ArgValue}},
		{ToolBrowserSelectOption, []string{ArgSelector, ArgValue}},
		{ToolBrowserPressKey, []string{ArgSelector, ArgKey}},
		{ToolBrowserNetworkRequests, nil}, {ToolBrowserConsoleMessages, nil}, {ToolBrowserClose, nil},
		{ToolBrowserScreenshot, nil},
	}
	tools := make([]BrowserToolSchema, 0, len(defs))
	for _, d := range defs {
		props := map[string]any{}
		args := d.required
		if d.name == ToolBrowserSettle {
			args = []string{ArgSelector}
		}
		for _, a := range args {
			prop := map[string]any{"type": "string"}
			switch a {
			case ArgSelector:
				prop["pattern"] = `^\[data-plori-el="(0|[1-9][0-9]{0,3})"\]$`
				if d.name == ToolBrowserDownloadInfo {
					prop["pattern"] = `^(\[data-plori-el="(0|[1-9][0-9]{0,3})"\]|` + SelectorFocused + `)$`
				}
			case ArgKey:
				prop["enum"] = []string{"Enter"}
			}
			props[a] = prop
		}
		if d.name == ToolBrowserDescribe {
			props[ArgIncludeFileInputs] = map[string]string{"type": "boolean"}
		}
		if d.name == ToolBrowserReadPage {
			props[ArgFormat] = map[string]any{"type": "string", "enum": []string{"markdown", "text", "html", "links"}}
			props[ArgWaitFor] = map[string]string{"type": "string"}
			props[ArgTimeoutSeconds] = map[string]any{"type": "integer", "minimum": 1, "maximum": 120}
		}
		if d.name == ToolBrowserUpload {
			props[ArgFiles] = map[string]any{
				"type":     "array",
				"minItems": 1,
				"maxItems": MaxBrowserUploadFiles,
				"items": map[string]any{
					"type":                 "object",
					"minProperties":        1,
					"maxProperties":        1,
					"additionalProperties": false,
					"properties": map[string]any{
						ArgLocalPath:   map[string]string{"type": "string"},
						ArgDownloadURL: map[string]string{"type": "string"},
					},
				},
			}
		}
		schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(d.required) > 0 {
			schema["required"] = d.required
		}
		tools = append(tools, BrowserToolSchema{Name: d.name, Input: schema})
	}
	return tools
}
