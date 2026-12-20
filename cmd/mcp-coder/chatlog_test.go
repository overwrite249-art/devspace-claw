package main

import (
	"net"
	"strings"
	"testing"

	"mcp_coder/internal/chat"
	"mcp_coder/internal/config"
)

// chat log prints messages in a terminal too: an escape sequence in one is
// shown, not run.
func TestChatLogDefusesEscapes(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close() // no server: the log is read from disk

	cfg := config.DefaultConfig()
	cfg.StateDir = t.TempDir()
	store, err := chat.Open(cfg.StateDir + "/chat")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Post(chat.FromAgent, "done\x1b[2J\x1b]0;pwned\a", "mcp", ""); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()

	var out, errOut strings.Builder
	if code := chatLog(cfg, "http://"+addr, 5, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if got := out.String(); strings.ContainsAny(got, "\x1b\a") || !strings.Contains(got, "done␛[2J␛]0;pwned␇") {
		t.Errorf("chat log printed %q", got)
	}
}
