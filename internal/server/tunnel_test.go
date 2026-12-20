package server

import (
	"strings"
	"testing"

	"mcp_coder/internal/config"
)

// tokened is a default config with a token, as every tunnel needs.
func tokened() *config.Config {
	cfg := config.DefaultConfig()
	cfg.AuthToken = "s3cret-token-value"
	return cfg
}

// A named tunnel whose configuration is wrong (no routable publicUrl, its
// credentials gone) fails the same way on every try, so it is not tried
// again, and a quick tunnel is no substitute: its URL is random and the
// client is pointed at the fixed hostname.
func TestANamedTunnelIsStartedOnceAndNeverReplacedByAQuickOne(t *testing.T) {
	cfg := tokened()
	cfg.Tunnel.Cloudflared = "webcoder"
	server := &Server{cfg: cfg}

	calls := 0
	url := server.startTunnelWith(func(int) tunnelTry {
		calls++
		return tunnelTry{final: true}
	})

	if url != "" {
		t.Fatalf("got %q from a tunnel that failed", url)
	}
	if calls != 1 {
		t.Fatalf("cloudflared called %d times, want 1", calls)
	}
}

func TestANamedTunnelReturnsItsOwnHostname(t *testing.T) {
	cfg := tokened()
	cfg.Tunnel.Cloudflared = "webcoder"
	server := &Server{cfg: cfg}

	if url := server.startTunnelWith(func(int) tunnelTry { return tunnelTry{url: "https://mcp.example.com"} }); url != "https://mcp.example.com" {
		t.Fatalf("got %q, want the tunnel's own hostname", url)
	}
}

// No tunnel opens without a token: published, the server is a remote shell for
// whoever finds its URL, and a fresh config has none, its tunnel on (T8). It
// stays local, and says why.
func TestNoTunnelOpensWithoutAToken(t *testing.T) {
	for _, named := range []string{"", "webcoder"} {
		cfg := config.DefaultConfig()
		cfg.AuthToken = ""
		cfg.Tunnel.Cloudflared = named
		server := &Server{cfg: cfg}
		if url := server.startTunnelWith(func(int) tunnelTry {
			t.Errorf("cloudflared was started without a token (named %q)", named)
			return tunnelTry{url: "https://open.trycloudflare.com"}
		}); url != "" {
			t.Fatalf("got %q, want no tunnel", url)
		}
		report := server.TunnelReport(0)
		if report.State != tunnelOff || !strings.Contains(report.LastExit, "token") {
			t.Errorf("tunnel report: %+v", report)
		}
		if text := server.serverStatus(0).Result; !strings.Contains(text, "mcp-coder config token new") {
			t.Errorf("server_status does not say why or what to do:\n%s", text)
		}
	}
}

func TestTunnelOffStartsNothing(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tunnel.Provider = config.TunnelOff
	server := &Server{cfg: cfg}

	if url := server.startTunnelWith(func(int) tunnelTry {
		t.Error("cloudflared was started with the tunnel turned off")
		return tunnelTry{}
	}); url != "" {
		t.Fatalf("got %q, want no tunnel", url)
	}
}

func TestSummaryCallsANamedTunnelStable(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tunnel.Cloudflared = "webcoder"
	cfg.PublicBaseURL = "https://mcp.example.com"
	server := &Server{cfg: cfg, tunnelURL: "https://mcp.example.com"}

	summary := summaryText(server)
	if !strings.Contains(summary, "https://mcp.example.com/mcp (stable)") {
		t.Errorf("summary does not call the named tunnel stable:\n%s", summary)
	}
}

func TestSummaryWarnsThatARandomURLWillChange(t *testing.T) {
	server := &Server{
		cfg:       config.DefaultConfig(),
		tunnelURL: "https://example.trycloudflare.com",
	}

	summary := summaryText(server)
	if !strings.Contains(summary, "new URL after a restart") {
		t.Errorf("summary does not warn that the URL changes:\n%s", summary)
	}
}

func TestSummaryHasNoPublicLineWithoutATunnel(t *testing.T) {
	server := &Server{cfg: config.DefaultConfig()}

	// A refused tunnel says why on its Public line, with no URL in it.
	if summary := summaryText(server); strings.Contains(summary, "Public http") {
		t.Errorf("summary claims a public URL with no tunnel:\n%s", summary)
	}
}

// Announcing the loopback address as the public URL would leave the banner
// looking right while every client failed to connect.
func TestALoopbackPublicURLCannotFrontATunnel(t *testing.T) {
	for _, raw := range []string{
		"http://127.0.0.1:7676",
		"http://localhost:7676",
		"mcp.example.com",
		"",
	} {
		if isRoutableTunnelURL(raw) {
			t.Errorf("%q was accepted as a public URL", raw)
		}
	}

	if !isRoutableTunnelURL("https://mcp.example.com") {
		t.Error("a routed hostname was refused")
	}
}
