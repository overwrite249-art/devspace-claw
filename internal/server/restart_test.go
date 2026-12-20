package server

import (
	"context"
	"testing"

	"mcp_coder/internal/config"
	"mcp_coder/internal/workspace"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// serverOn is a server over cfg's state folder with its chat open and an
// in-memory client: two over one folder, one after the other, are a restart.
func serverOn(t *testing.T, cfg *config.Config) (*Server, *mcp.ClientSession) {
	t.Helper()
	srv := &Server{cfg: cfg, registry: workspace.NewRegistry(cfg)}
	srv.openChat()
	if srv.chat == nil {
		t.Fatal("chat did not open")
	}
	ctx := context.Background()
	clientT, serverT := mcp.NewInMemoryTransports()
	ss, err := srv.createMcpServer().Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "restart-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = session.Close()
		_ = ss.Close()
	})
	return srv, session
}
