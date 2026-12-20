package main

import (
	"net"
	"strings"
	"testing"

	"mcp_coder/internal/chat"
	"mcp_coder/internal/config"
)

// closedPort is a port nothing listens on.
func closedPort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	_ = listener.Close()
	return port
}

// mcp-coder chat with no server running said "Chat page: …" and opened a
// browser on a page that could not load; it says to start the server (T12).
func TestChatWithoutAServerSaysToStartOne(t *testing.T) {
	useTempConfig(t)
	t.Setenv("MCP_CODER_PORT", closedPort(t))
	var out, errOut strings.Builder
	if code := runChat(nil, strings.NewReader(""), &out, &errOut); code != 1 {
		t.Errorf("exit %d", code)
	}
	if out.Len() != 0 || !strings.Contains(errOut.String(), "No server is running") || !strings.Contains(errOut.String(), "mcp-coder serve") {
		t.Errorf("stdout %q, stderr %q", out.String(), errOut.String())
	}
}

// chat log names the agents and whom an aside was for: in a room every line
// said "agent". A count that is not one is refused, not read as 20.
func TestChatLogNamesTheAgents(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.StateDir = t.TempDir()
	store, err := chat.Open(cfg.StateDir + "/chat")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Zeus", "Hermes"} {
		if _, _, err := store.Join(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.PostTo(chat.FromAgent, "an aside", "mcp", "Zeus", "Hermes"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PostTo(chat.FromAgent, "for you", "mcp", "Zeus", chat.ToUser); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

	var out, errOut strings.Builder
	if code := chatLog(cfg, "http://127.0.0.1:"+closedPort(t), 10, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	got := out.String()
	if !strings.Contains(got, " Zeus to Hermes ") || !strings.Contains(got, " Zeus 20") || strings.Contains(got, " agent ") {
		t.Errorf("chat log:\n%s", got)
	}

	useTempConfig(t)
	t.Setenv("MCP_CODER_PORT", closedPort(t)) // never the real server
	out.Reset()
	errOut.Reset()
	if code := runChat([]string{"log", "abc"}, strings.NewReader(""), &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "abc") {
		t.Errorf("chat log abc: exit %d, %q", code, errOut.String())
	}
}
