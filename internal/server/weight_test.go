package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp_coder/internal/config"
	"mcp_coder/internal/workspace"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// weightSession is an in-memory client over a temp workspace with a few
// files. Results come split, the shape whose structured half is metadata only.
func weightSession(t *testing.T) (*mcp.ClientSession, string, string) {
	t.Helper()
	root := t.TempDir()
	for i := 0; i < 300; i++ {
		name := filepath.Join(root, "src", fmt.Sprintf("file%03d.go", i))
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			t.Fatal(err)
		}
		body := "package src\n\nfunc Handler" + fmt.Sprint(i) + "() error { return nil }\n"
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{root}
	cfg.Results = config.ResultsSplit
	srv := &Server{cfg: cfg, registry: workspace.NewRegistry(cfg)}

	ctx := context.Background()
	clientT, serverT := mcp.NewInMemoryTransports()
	ss, err := srv.createMcpServer().Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	opened, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "open_workspace", Arguments: map[string]any{"path": root}})
	if err != nil || opened.IsError {
		t.Fatalf("open_workspace: %v %+v", err, opened)
	}
	raw, _ := json.Marshal(opened.StructuredContent)
	var ws struct {
		WorkspaceID string `json:"workspaceId"`
	}
	_ = json.Unmarshal(raw, &ws)
	return session, ws.WorkspaceID, root
}

// sizes reports how many bytes of a result are text and how many are structured.
func sizes(res *mcp.CallToolResult) (text, structured int) {
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += len(tc.Text)
		}
	}
	if res.StructuredContent != nil {
		raw, _ := json.Marshal(res.StructuredContent)
		structured = len(raw)
	}
	return text, structured
}

// The structured half of a result is metadata. If it grows to rival the text,
// something is being sent twice.
func TestStructuredContentStaysSmall(t *testing.T) {
	session, id, _ := weightSession(t)
	ctx := context.Background()

	calls := []struct {
		tool string
		args map[string]any
	}{
		{"ls", map[string]any{"workspaceId": id, "path": "src"}},
		{"glob", map[string]any{"workspaceId": id, "pattern": "**/*.go"}},
		{"grep", map[string]any{"workspaceId": id, "pattern": "Handler1"}},
		{"read", map[string]any{"workspaceId": id, "path": "src/file001.go"}},
		{"read", map[string]any{"workspaceId": id, "paths": []string{"src/file001.go", "src/file002.go"}}},
		{"write", map[string]any{"workspaceId": id, "path": "new.txt", "content": "hi\n"}},
		{"edit", map[string]any{"workspaceId": id, "path": "new.txt", "oldText": "hi", "newText": "ho"}},
		{"mkdir", map[string]any{"workspaceId": id, "path": "d"}},
		{"move", map[string]any{"workspaceId": id, "sourcePath": "new.txt", "targetPath": "d/new.txt"}},
		{"recent_changes", map[string]any{"workspaceId": id}},
		{"remove", map[string]any{"workspaceId": id, "path": "d", "recursive": true}},
		{"bash", map[string]any{"workspaceId": id, "command": "echo hello"}},
		{"list_roots", map[string]any{}},
		{"job_status", map[string]any{}},
		{"server_status", map[string]any{}},
	}

	for _, call := range calls {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: call.tool, Arguments: call.args})
		if err != nil {
			t.Errorf("%s: %v", call.tool, err)
			continue
		}
		text, structured := sizes(res)
		t.Logf("%-15s text %6d  structured %4d", call.tool, text, structured)

		// Structured content is metadata. None of it should be large, and
		// none of it should repeat what the text already says.
		if structured > 400 {
			raw, _ := json.Marshal(res.StructuredContent)
			t.Errorf("%s: structured content is %d bytes: %s", call.tool, structured, raw)
		}
		if call.tool == "list_roots" {
			continue // a path is both the answer and the identifier
		}
		var body strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				body.WriteString(tc.Text)
			}
		}
		raw, _ := json.Marshal(res.StructuredContent)
		var fields map[string]any
		_ = json.Unmarshal(raw, &fields)
		for key, value := range fields {
			str, ok := value.(string)
			if !ok || len(str) < 40 || key == "sha256" || key == "modifiedAt" {
				continue
			}
			if strings.Contains(body.String(), str) {
				t.Errorf("%s: structured %q repeats the text result", call.tool, key)
			}
		}
	}

	// Default listings stay within a modest text budget.
	for tool, args := range map[string]map[string]any{
		"ls":   {"workspaceId": id, "path": "src"},
		"glob": {"workspaceId": id, "pattern": "**/*.go"},
		"grep": {"workspaceId": id, "pattern": "Handler"},
	} {
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if text, _ := sizes(res); text > 8*1024 {
			t.Errorf("%s default output is %d bytes, want at most 8 KiB", tool, text)
		}
	}
}
