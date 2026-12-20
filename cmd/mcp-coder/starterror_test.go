package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mcp_coder/internal/config"
	"mcp_coder/internal/server"
)

// A start on a taken port says who has it and what to do: an mcp-coder
// already running there (its chat page), or another program, and how to give
// this server another port. It said "Server error: server error: listen tcp
// 127.0.0.1:7676: bind: address already in use" (T14).
func TestAStartOnATakenPortSaysWhatToDo(t *testing.T) {
	takenBy := func(t *testing.T, handler http.Handler) *config.Config {
		t.Helper()
		var addr string
		if handler != nil {
			srv := httptest.NewServer(handler)
			t.Cleanup(srv.Close)
			addr = srv.Listener.Addr().String()
		} else {
			held, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = held.Close() })
			addr = held.Addr().String()
		}
		cfg := config.DefaultConfig()
		host, port, _ := net.SplitHostPort(addr)
		cfg.Host = host
		_, _ = fmt.Sscan(port, &cfg.Port)
		return cfg
	}
	startOn := func(cfg *config.Config) error {
		addr := net.JoinHostPort(cfg.Host, fmt.Sprint(cfg.Port))
		_, err := net.Listen("tcp", addr)
		return &server.ListenError{Addr: addr, Err: err}
	}

	ours := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "name": "mcp-coder", "version": "1.2.3"})
	})
	cfg := takenBy(t, ours)
	var out strings.Builder
	reportStartError(startOn(cfg), cfg, &out)
	got := out.String()
	for _, want := range []string{"mcp-coder 1.2.3 is already running", "/chat", fmt.Sprintf("mcp-coder config set port %d", cfg.Port+1)} {
		if !strings.Contains(got, want) {
			t.Errorf("taken by mcp-coder: no %q in:\n%s", want, got)
		}
	}

	cfg = takenBy(t, nil)
	out.Reset()
	reportStartError(startOn(cfg), cfg, &out)
	if got := out.String(); !strings.Contains(got, fmt.Sprintf("Port %d is taken", cfg.Port)) || !strings.Contains(got, "config set port") || strings.Contains(got, "server error") {
		t.Errorf("taken by another program:\n%s", got)
	}

	out.Reset()
	reportStartError(errors.New("boom"), config.DefaultConfig(), &out)
	if got := out.String(); !strings.Contains(got, "The server stopped: boom") {
		t.Errorf("another error:\n%s", got)
	}
}
