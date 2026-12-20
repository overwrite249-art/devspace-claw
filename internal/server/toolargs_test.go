package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp_coder/internal/config"
	"mcp_coder/internal/tools"
	"mcp_coder/internal/workspace"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func mustSchema[T any](t *testing.T) *jsonschema.Schema {
	t.Helper()
	s, err := jsonschema.For[T](nil)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRepairArguments(t *testing.T) {
	editSchema := mustSchema[tools.EditInput](t)
	readSchema := mustSchema[tools.ReadInput](t)

	tests := []struct {
		name   string
		raw    string
		schema *jsonschema.Schema
		want   string // JSON the repaired arguments must equal; empty means unchanged
	}{
		{
			name:   "already valid stays untouched",
			raw:    `{"workspaceId":"w","path":"a","edits":[{"oldText":"x","newText":"y"}]}`,
			schema: editSchema,
		},
		{
			name:   "stringified edits array",
			raw:    `{"workspaceId":"w","path":"a","edits":"[{\"oldText\":\"x\",\"newText\":\"y\"}]"}`,
			schema: editSchema,
			want:   `{"workspaceId":"w","path":"a","edits":[{"oldText":"x","newText":"y"}]}`,
		},
		{
			name:   "doubly escaped edits array",
			raw:    `{"path":"a","edits":"\"[{\\\"oldText\\\":\\\"x\\\"}]\""}`,
			schema: editSchema,
			want:   `{"edits":[{"oldText":"x"}],"path":"a"}`,
		},
		{
			name:   "one path where a list is expected",
			raw:    `{"workspaceId":"w","paths":"a.go"}`,
			schema: readSchema,
			want:   `{"paths":["a.go"],"workspaceId":"w"}`,
		},
		{
			name:   "one edit object where a list is expected",
			raw:    `{"path":"a","edits":{"oldText":"x","newText":"y"}}`,
			schema: editSchema,
			want:   `{"edits":[{"newText":"y","oldText":"x"}],"path":"a"}`,
		},
		{
			name:   "bool and int as strings inside nested blocks",
			raw:    `{"path":"a","dryRun":"true","edits":[{"oldText":"x","replaceAll":"true","expectedOccurrences":"2"}]}`,
			schema: editSchema,
			want:   `{"dryRun":true,"edits":[{"expectedOccurrences":2,"oldText":"x","replaceAll":true}],"path":"a"}`,
		},
		{
			name:   "null optional fields are dropped",
			raw:    `{"workspaceId":"w","path":"a","limit":null,"offset":null}`,
			schema: readSchema,
			want:   `{"path":"a","workspaceId":"w"}`,
		},
		{
			name:   "snake case and wrong case keys",
			raw:    `{"workspace_id":"w","Path":"a","max-bytes":"100"}`,
			schema: readSchema,
			want:   `{"maxBytes":100,"path":"a","workspaceId":"w"}`,
		},
		{
			name:   "whole arguments object sent as a string",
			raw:    `"{\"workspaceId\":\"w\",\"path\":\"a\"}"`,
			schema: readSchema,
			want:   `{"path":"a","workspaceId":"w"}`,
		},
		{
			name:   "a string that looks like JSON stays a string when the schema wants a string",
			raw:    `{"workspaceId":"w","path":"a.json","content":"[1,2]"}`,
			schema: mustSchema[tools.WriteInput](t),
		},
		{
			name:   "array shaped string that is not JSON is left alone",
			raw:    `{"path":"a","edits":"[not json"}`,
			schema: editSchema,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed := repairArguments(json.RawMessage(tt.raw), tt.schema)
			if tt.want == "" {
				if changed || string(got) != tt.raw {
					t.Fatalf("expected no change, got changed=%v %s", changed, got)
				}
				return
			}
			if !changed {
				t.Fatalf("expected a repair, got none for %s", tt.raw)
			}
			var a, b any
			if err := json.Unmarshal(got, &a); err != nil {
				t.Fatalf("repaired arguments are not JSON: %v\n%s", err, got)
			}
			_ = json.Unmarshal([]byte(tt.want), &b)
			ga, _ := json.Marshal(a)
			gb, _ := json.Marshal(b)
			if string(ga) != string(gb) {
				t.Fatalf("repaired arguments differ:\n got %s\nwant %s", ga, gb)
			}
		})
	}
}

// TestMalformedArgumentsWorkEndToEnd drives a real in-memory session, so it also
// proves the middleware runs before the SDK's own schema validation.
func TestMalformedArgumentsWorkEndToEnd(t *testing.T) {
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
	client := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()

	call := func(name string, args any) *mcp.CallToolResult {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return res
	}
	text := func(r *mcp.CallToolResult) string {
		var b strings.Builder
		for _, c := range r.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				b.WriteString(tc.Text)
			}
		}
		return b.String()
	}

	opened := call("open_workspace", map[string]any{"path": root})
	if opened.IsError {
		t.Fatal(text(opened))
	}
	var ws struct {
		WorkspaceID string `json:"workspaceId"`
	}
	raw, _ := json.Marshal(opened.StructuredContent)
	_ = json.Unmarshal(raw, &ws)

	if r := call("write", map[string]any{"workspace_id": ws.WorkspaceID, "path": "f.txt", "content": "one\ntwo\n"}); r.IsError {
		t.Fatal(text(r))
	}

	edits := `[{"oldText":"two","newText":"2"}]`
	r := call("edit", map[string]any{"workspaceId": ws.WorkspaceID, "path": "f.txt", "edits": edits, "dryRun": "false"})
	if r.IsError {
		t.Fatal(text(r))
	}
	got, _ := os.ReadFile(filepath.Join(root, "f.txt"))
	if string(got) != "one\n2\n" {
		t.Fatalf("stringified edits were not applied: %q", got)
	}

	// Something that cannot be repaired still fails, with a pointer to the fix.
	bad := call("edit", map[string]any{"workspaceId": ws.WorkspaceID, "path": "f.txt", "edits": 12})
	if !bad.IsError || !strings.Contains(text(bad), "Hint:") {
		t.Fatalf("expected an error with a hint, got: %s", text(bad))
	}
}
