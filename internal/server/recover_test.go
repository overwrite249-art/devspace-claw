package server

import (
	"context"
	"strings"
	"testing"

	"mcp_coder/internal/config"
	"mcp_coder/internal/workspace"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A tool that panics answers with an error, and the server keeps serving.
func TestAPanickingToolLeavesTheServerRunning(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{t.TempDir()}
	srv := &Server{cfg: cfg, registry: workspace.NewRegistry(cfg)}
	server := srv.createMcpServer()
	type empty struct{}
	mcp.AddTool(server, &mcp.Tool{Name: "boom"}, func(context.Context, *mcp.CallToolRequest, empty) (*mcp.CallToolResult, any, error) {
		var line []byte
		_ = line[:3] // the kind of slip that took the server down
		return nil, nil, nil
	})

	ctx := context.Background()
	clientT, serverT := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	res := callTool(t, session, "boom", map[string]any{}, nil)
	if !res.IsError || !strings.Contains(contentText(res), "internal error") {
		t.Fatalf("panicking tool answered %+v: %s", res, contentText(res))
	}
	if res := callTool(t, session, "list_roots", nil, nil); res.IsError {
		t.Fatalf("the server stopped serving after a panic: %s", contentText(res))
	}
}

func TestRecoverMiddlewareOutsideToolCalls(t *testing.T) {
	handler := recoverMiddleware(func(context.Context, string, mcp.Request) (mcp.Result, error) { panic("boom") })
	if _, err := handler(context.Background(), "tools/list", nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
}
