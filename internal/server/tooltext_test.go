package server

import (
	"context"
	"strings"
	"testing"

	"mcp_coder/internal/config"
	"mcp_coder/internal/workspace"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// toolDescriptions lists the tools as a client sees them.
func toolDescriptions(t *testing.T) map[string]string {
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
	defer func() { _ = ss.Close() }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	descriptions := map[string]string{}
	for _, tool := range list.Tools {
		descriptions[tool.Name] = tool.Description
	}
	return descriptions
}

// The descriptions say what they mean: bash's last sentence read "For tests,
// builds and git: read files with read …", the opposite of its point, and
// remove's "to keep something, move it" left an agent guessing (A3, A8).
func TestToolDescriptionsSayWhatTheyMean(t *testing.T) {
	d := toolDescriptions(t)
	if !strings.Contains(d["bash"], "Use it for tests, builds and git; read files with read and change them with edit,") || strings.Contains(d["bash"], "For tests, builds and git:") {
		t.Errorf("bash: %s", d["bash"])
	}
	if strings.Contains(d["remove"], "to keep something") || !strings.Contains(d["remove"], "The workspace root and .git are refused.") {
		t.Errorf("remove: %s", d["remove"])
	}
}

// What a parameter's own description says is not said again in the tool's:
// bash told its 30 s, 120 s and 32 KiB twice, read its 32 and 64 KiB, in
// every session's tool list (A7). One word for one thing: move said
// "folders" for the directories it creates (A6).
func TestToolDescriptionsSayEachThingOnce(t *testing.T) {
	d := toolDescriptions(t)
	for _, said := range []string{"30 s", "32 KiB", "over 120"} {
		if strings.Contains(d["bash"], said) {
			t.Errorf("bash says %q, which its parameters say: %s", said, d["bash"])
		}
	}
	if strings.Contains(d["read"], "32 KiB") || strings.Contains(d["read"], "64 KiB") {
		t.Errorf("read: %s", d["read"])
	}
	if !strings.Contains(d["move"], "missing parent directories are created") {
		t.Errorf("move: %s", d["move"])
	}
}
