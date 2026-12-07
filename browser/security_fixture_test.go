//go:build desktop_security_eval

package browser

import (
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDesktopSecurityFixture(t *testing.T) {
	s := managedServer(t, filepath.Join(t.TempDir(), "profile"))
	s.testChromeArgs = append(s.testChromeArgs, "--proxy-server=http://127.0.0.1:0")
	if err := s.MCP().Run(t.Context(), &mcp.StdioTransport{}); err != nil {
		t.Fatal(err)
	}
}
