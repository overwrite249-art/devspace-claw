package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp_coder/internal/config"
	"mcp_coder/internal/workspace"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// An argument slip is answered in the tool's words, with what to send: the
// SDK said 'validating "arguments": validating root: required: missing
// properties: ["workspaceId"]' and added a hint about JSON shapes, which was
// not the problem. The names other tools use for an argument (file_path,
// old_string, cmd, cwd) just work, which saves the retry (A1).
func TestArgumentSlipsAreAnsweredInTheToolsWords(t *testing.T) {
	root := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{root}
	srv := &Server{cfg: cfg, registry: workspace.NewRegistry(cfg)}
	ctx := context.Background()
	clientT, serverT := mcp.NewInMemoryTransports()
	ss, err := srv.createMcpServer().Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	call := func(name string, args map[string]any) (string, bool) {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var b strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				b.WriteString(tc.Text)
			}
		}
		if res.IsError {
			return b.String(), true
		}
		raw, _ := json.Marshal(res.StructuredContent)
		return b.String() + string(raw), false
	}
	opened, _ := call("open_workspace", map[string]any{"path": root})
	var id struct {
		WorkspaceID string `json:"workspaceId"`
	}
	_ = json.Unmarshal([]byte(opened[strings.Index(opened, "{"):]), &id)
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("one\ntwo\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got, failed := call("read", map[string]any{"path": "f.txt"}); !failed || got != "read needs workspaceId: From open_workspace." {
		t.Errorf("read without workspaceId: %q", got)
	}
	got, failed := call("read", map[string]any{"workspaceId": id.WorkspaceID, "path": "f.txt", "offest": 2})
	if !failed || !strings.HasPrefix(got, `read has no argument "offest"; did you mean offset?`) ||
		!strings.Contains(got, "read takes: workspaceId, path, paths, offset, limit") || strings.Contains(got, "validating") || strings.Contains(got, "Hint") {
		t.Errorf("read with offest: %q", got)
	}
	// The names other tools give these arguments.
	if got, failed := call("read", map[string]any{"workspaceId": id.WorkspaceID, "file_path": "f.txt"}); failed || !strings.Contains(got, "two") {
		t.Errorf("read with file_path: %q", got)
	}
	if got, failed := call("edit", map[string]any{"workspaceId": id.WorkspaceID, "file_path": "f.txt", "old_string": "two", "new_string": "2"}); failed {
		t.Errorf("edit with old_string and new_string: %q", got)
	}
	if data, _ := os.ReadFile(filepath.Join(root, "f.txt")); string(data) != "one\n2\n" {
		t.Errorf("the edit made %q", data)
	}
	if got, failed := call("bash", map[string]any{"workspaceId": id.WorkspaceID, "cmd": "pwd", "cwd": "."}); failed || !strings.Contains(got, filepath.Base(root)) {
		t.Errorf("bash with cmd and cwd: %q", got)
	}
	// A regex is grep's pattern, not a glob's: it is only suggested, or glob
	// would run ".*" as a glob and answer an honest-looking "no files".
	if got, failed := call("glob", map[string]any{"workspaceId": id.WorkspaceID, "regex": ".*\\.txt$"}); !failed || !strings.Contains(got, `glob has no argument "regex"; did you mean pattern?`) {
		t.Errorf("glob with regex: %q", got)
	}
	// A type slip keeps the hint about JSON values.
	if got, failed := call("read", map[string]any{"workspaceId": id.WorkspaceID, "path": "f.txt", "limit": map[string]any{"n": 1}}); !failed || !strings.Contains(got, "Hint: send arguments as one JSON object") {
		t.Errorf("read with an object for limit: %q", got)
	}
}

// mcp_call answers with another server's words: its validation errors are
// that server's, so this one adds no hint about arguments it never checked.
func TestAnotherServersErrorGetsNoArgumentHint(t *testing.T) {
	text := "validating \"arguments\": validating root: required: missing properties: [\"x\"]\nHint: theirs"
	result := &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
	addArgumentHint(result, "mcp_call", nil)
	if got := result.Content[0].(*mcp.TextContent).Text; got != text {
		t.Errorf("mcp_call's error became %q", got)
	}
}
