package main

import (
	"net"
	"strings"
	"testing"

	"mcp_coder/internal/chat"
	"mcp_coder/internal/config"
)

func TestChatBase(t *testing.T) {
	cases := []struct {
		host string
		port int
		want string
	}{
		{"127.0.0.1", 7676, "http://127.0.0.1:7676"},
		{"0.0.0.0", 8080, "http://127.0.0.1:8080"},
		{"", 7676, "http://127.0.0.1:7676"},
		{"::1", 7676, "http://[::1]:7676"},
	}
	for _, c := range cases {
		cfg := config.DefaultConfig()
		cfg.Host, cfg.Port = c.host, c.port
		if got := chatBase(cfg); got != c.want {
			t.Errorf("chatBase(%q, %d) = %q, want %q", c.host, c.port, got, c.want)
		}
	}
}

// With no server listening, a message is kept in the log for the next start.
func TestChatSendWithoutAServerWritesTheLog(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close() // a port that nothing listens on

	cfg := config.DefaultConfig()
	cfg.StateDir = t.TempDir()
	var out, errOut strings.Builder
	if code := chatSend(cfg, "http://"+addr, "remember the migration", &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "saved #1") {
		t.Errorf("output = %q", out.String())
	}

	out.Reset()
	if code := chatLog(cfg, "http://"+addr, 5, &out, &errOut); code != 0 || !strings.Contains(out.String(), "remember the migration") {
		t.Fatalf("log exit %d: %q %q", code, out.String(), errOut.String())
	}

	store, err := chat.Open(cfg.StateDir + "/chat")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if msgs, _ := store.After(0, chat.FromUser, 5); len(msgs) != 1 || msgs[0].Via != "cli" {
		t.Fatalf("stored = %+v", msgs)
	}
}

// Without a server, clear works on the log; without a yes it deletes nothing.
func TestChatClearWithoutAServer(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	_ = listener.Close()

	cfg := config.DefaultConfig()
	cfg.StateDir = t.TempDir()
	var out, errOut strings.Builder
	if code := chatSend(cfg, "http://"+addr, "soon gone", &out, &errOut); code != 0 {
		t.Fatalf("send exit %d: %s", code, errOut.String())
	}
	out.Reset()
	if code := chatClear(cfg, "http://"+addr, &out, &errOut); code != 0 || !strings.Contains(out.String(), "Cleared 1 message") {
		t.Fatalf("clear exit %d: %q %q", code, out.String(), errOut.String())
	}
	out.Reset()
	if code := chatLog(cfg, "http://"+addr, 5, &out, &errOut); code != 0 || !strings.Contains(out.String(), "No messages yet") {
		t.Fatalf("log after clear: %q", out.String())
	}
}

func TestRunChatClearAsksFirst(t *testing.T) {
	var out, errOut strings.Builder
	if code := runChat([]string{"clear"}, strings.NewReader("n\n"), &out, &errOut); code != 1 || !strings.Contains(out.String(), "Nothing deleted") {
		t.Fatalf("exit %d: %q", code, out.String())
	}
}

func TestRunChatRejectsUnknownSubcommands(t *testing.T) {
	var out, errOut strings.Builder
	if code := runChat([]string{"dance"}, strings.NewReader(""), &out, &errOut); code != 2 {
		t.Fatalf("exit %d", code)
	}
}
