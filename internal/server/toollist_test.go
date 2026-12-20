package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"mcp_coder/internal/config"
	"mcp_coder/internal/workspace"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// listedTools connects an in-memory client and returns what tools/list sends.
func listedTools(t *testing.T) []*mcp.Tool {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{t.TempDir()}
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

	var tools []*mcp.Tool
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		tools = append(tools, tool)
	}
	return tools
}

// job_status and job_kill take the workspaceId that names the caller: said
// to be ignored, it was left off, and an agent's own job answered as the
// anonymous agent's (Dionysus F20, TODO #171).
func TestTheJobToolsSayTheWorkspaceIDNamesYou(t *testing.T) {
	for _, tool := range listedTools(t) {
		if tool.Name != "job_status" && tool.Name != "job_kill" {
			continue
		}
		raw, _ := json.Marshal(tool.InputSchema)
		if !strings.Contains(string(raw), "It names you") || strings.Contains(string(raw), "ignored") {
			t.Errorf("%s's workspaceId: %s", tool.Name, raw)
		}
	}
}

// The tool list is paid for in every session before the first call, so its size
// is a cost worth watching.
func TestToolListWeight(t *testing.T) {
	total := 0
	for _, tool := range listedTools(t) {
		desc := len(tool.Description)
		in, _ := json.Marshal(tool.InputSchema)
		if tool.OutputSchema != nil {
			t.Errorf("%s still advertises an output schema", tool.Name)
		}
		t.Logf("%-16s description %5d  input %5d", tool.Name, desc, len(in))
		total += desc + len(in)
	}
	t.Logf("total %d bytes", total)
	// Round 4 cut the list from about 31 KiB to 20 KiB; the budget keeps it there.
	// The train tool (READYs and trains, TODO #866) took it past 22 KiB, by 0.9.
	const budget = 23 << 10
	if total > budget {
		t.Errorf("the tool list is %d bytes, over the %d byte budget; shorten a description before adding more", total, budget)
	}
}
