package server

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"

	"mcp_coder/internal/config"
	"mcp_coder/internal/ui"
	"mcp_coder/internal/workspace"
)

// A port that cannot be bound comes back as a ListenError naming the
// address, so the command line can say what to do; it read "Server error:
// server error: listen tcp …: bind: address already in use" (T14).
func TestStartOnATakenPortSaysWhichAddress(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	cfg := config.DefaultConfig()
	cfg.Host = "127.0.0.1"
	cfg.Port = held.Addr().(*net.TCPAddr).Port
	cfg.StateDir, cfg.ConfigDir = t.TempDir(), t.TempDir()
	cfg.Logging.Format = config.LogJSON
	srv := &Server{cfg: cfg, registry: workspace.NewRegistry(cfg), publish: func() string { return "" }}
	err = srv.Start()
	var listen *ListenError
	addr := fmt.Sprintf("127.0.0.1:%d", cfg.Port)
	if !errors.As(err, &listen) || listen.Addr != addr || !strings.HasPrefix(err.Error(), "cannot listen on "+addr) || strings.Contains(err.Error(), "server error") {
		t.Errorf("Start on a taken port: %v", err)
	}
}

// The startup screen says where to point a client: "Listening
// http://127.0.0.1:7676" left out the /mcp a client needs, and only the
// tunnel's banner had it, worded for one client (T7).
func TestStartupSummarySaysWhereToPointAClient(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Host, cfg.AllowedRoots = "0.0.0.0", []string{"/a"}
	summary := summaryText(&Server{cfg: cfg})
	if !strings.Contains(summary, "MCP http://127.0.0.1:7676/mcp") {
		t.Errorf("no MCP address for a local client:\n%s", summary)
	}
	summary = summaryText(&Server{cfg: cfg, tunnelURL: "https://x.trycloudflare.com"})
	if !strings.Contains(summary, "Public https://x.trycloudflare.com/mcp") {
		t.Errorf("no MCP address through the tunnel:\n%s", summary)
	}
}

// The startup screen and the terminal's /help fit 80 columns: rows ran to
// 91, and the terminal folded them back to column 0 (T6).
func TestStartupScreenAndTerminalHelpFitEightyColumns(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{"/a"}
	var b strings.Builder
	(&Server{cfg: cfg, tunnelURL: "https://some-long-random-words.trycloudflare.com"}).printStartupSummaryTo(ui.New(&b))
	srv, _ := chatServer(t)
	term := &chatTerminal{hub: srv.chat, url: "http://127.0.0.1:7676/chat"}
	for name, text := range map[string]string{"startup": b.String(), "/help": term.handle("/help")} {
		for _, line := range strings.Split(text, "\n") {
			if n := len([]rune(line)); n > 80 {
				t.Errorf("%s: %d columns: %q", name, n, line)
			}
		}
	}
}

// A tunnel refused for want of a token says so where the public URL would
// be, with the one command that fixes it: the screen showed no public line at
// all, and why was a warning above it (Hermes's 523ba17).
func TestStartupSummarySaysWhyNoTunnelOpened(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{"/a"}
	cfg.Tunnel.Provider = config.TunnelCloudflared
	summary := summaryText(&Server{cfg: cfg})
	if !strings.Contains(summary, "Public not opened: no token is set") || !strings.Contains(summary, "mcp-coder config token new, then restart") {
		t.Errorf("no word on the refused tunnel:\n%s", summary)
	}
	cfg.Tunnel.Provider = config.TunnelOff
	if summary := summaryText(&Server{cfg: cfg}); strings.Contains(summary, "Public") {
		t.Errorf("a public line with the tunnel off:\n%s", summary)
	}
}

// An open tunnel is closed with one command that needs nothing else: the
// screen told people to set a token they had no way to make.
func TestStartupSummaryClosesAnOpenTunnelInOneCommand(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{"/a"}
	summary := summaryText(&Server{cfg: cfg, tunnelURL: "https://x.trycloudflare.com"})
	if !strings.Contains(summary, "OPEN") || !strings.Contains(summary, "mcp-coder config token new") || strings.Contains(summary, "config set authToken") {
		t.Errorf("the screen of an open tunnel:\n%s", summary)
	}
}
