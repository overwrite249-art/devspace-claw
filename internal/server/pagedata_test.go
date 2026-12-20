package server

import (
	"net/http"
	"strings"
	"testing"

	"mcp_coder/internal/chat"
	"mcp_coder/internal/chatauth"
	"mcp_coder/internal/config"
	"mcp_coder/internal/redact"
	"mcp_coder/internal/workspace"
)

// The server's own secrets are masked in what the room and the page show,
// the TOTP secret too once it is set (Iris #1012 m3).
func TestTheServersSecretsAreMaskedWhereverTheyStand(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{t.TempDir()}
	cfg.StateDir, cfg.ConfigDir = t.TempDir(), t.TempDir()
	cfg.AuthToken = "mcp-token-0123456789"
	t.Setenv("MCP_CODER_HINT_DIR", t.TempDir())
	t.Setenv("TUNNEL_TOKEN", "cloudflared-token-abcdef")
	srv := &Server{cfg: cfg, registry: workspace.NewRegistry(cfg)}
	srv.openChat()
	t.Cleanup(func() { srv.closeChat(); redact.SetValues() })
	line := "curl -s mcp-token-0123456789 cloudflared-token-abcdef"
	if got := pageCommand(line); strings.Contains(got, "0123456789") || strings.Contains(got, "abcdef") {
		t.Errorf("the token and the tunnel's: %q", got)
	}
	secret, _ := chatauth.NewTOTPSecret()
	if err := chatauth.SaveSecret(cfg.ConfigDir, chatauth.TOTPFile, secret); err != nil {
		t.Fatal(err)
	}
	srv.watchSecrets()
	if got := pageCommand("echo " + secret); strings.Contains(got, secret) {
		t.Errorf("the TOTP secret: %q", got)
	}
}

// A secret value of the server's pasted into a message reaches no page: the
// poll, the history and the search serve it masked; the log keeps it
// (Iris n1 on #1003, TODO #1017).
func TestTheServersSecretsAreMaskedInServedMessages(t *testing.T) {
	srv := remoteServer(t, false)
	t.Cleanup(func() { redact.SetValues() })
	redact.SetValues("tunnel-secret-0123456789")
	if _, err := srv.chat.store.Post(chat.FromUser, "use tunnel-secret-0123456789 for the box", "", ""); err != nil {
		t.Fatal(err)
	}
	p := newPhone(t, srv)
	p.signIn(phonePassword, "")
	for _, path := range []string{"/chat/api/poll?init=1", "/chat/api/history?before=0&limit=50", "/chat/api/search?q=box&limit=50"} {
		w := p.do(http.MethodGet, path, "")
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "0123456789") || !strings.Contains(w.Body.String(), "use *** for the box") {
			t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	// A query that is a secret's prefix finds nothing: it would tell the
	// secret apart (Iris n1 on #1017).
	if w := p.do(http.MethodGet, "/chat/api/search?q=tunnel-secret-01&limit=50", ""); !strings.Contains(w.Body.String(), "\"total\":0") || strings.Contains(w.Body.String(), "for the box") {
		t.Errorf("a search for the secret's prefix: %s", w.Body.String())
	}
	// The TODO list's texts and notes too (Iris m1 on #1017).
	if _, err := srv.chat.store.AddTodoFrom(chat.FromUser, "rotate tunnel-secret-0123456789", "pending", "old: tunnel-secret-0123456789", "", 0); err != nil {
		t.Fatal(err)
	}
	if w := p.do(http.MethodGet, "/chat/api/poll?init=1", ""); strings.Contains(w.Body.String(), "0123456789") || !strings.Contains(w.Body.String(), "rotate ***") {
		t.Errorf("the poll's TODO list: %s", w.Body.String())
	}
	msgs, _ := srv.chat.store.After(0, "", 50)
	kept := false
	for _, m := range msgs {
		kept = kept || strings.Contains(m.Text, "tunnel-secret-0123456789")
	}
	if !kept {
		t.Error("the log lost what was written")
	}
}

// The agents' chips: the lead's role and each one's item in work.
func TestTheAgentsChipsHaveRoleAndItem(t *testing.T) {
	chips := agentChips([]chat.Agent{{Name: "Zeus", Lead: true}, {Name: "Apollo"}, {Name: "Iris"}}, []chat.Item{
		{ID: 1000, Status: "done", Owner: "Apollo"},
		{ID: 1001, Status: "working", Owner: "apollo"},
		{ID: 1003, Status: "working", Owner: "Apollo"},
		{ID: 1004, Status: "pending", Owner: "Iris"},
	})
	want := []struct{ role, item string }{{"lead", ""}, {"agent", "#1001"}, {"agent", ""}}
	for i, w := range want {
		if chips[i].Role != w.role || chips[i].Item != w.item {
			t.Errorf("%s: %q %q, want %q %q", chips[i].Name, chips[i].Role, chips[i].Item, w.role, w.item)
		}
	}
}
