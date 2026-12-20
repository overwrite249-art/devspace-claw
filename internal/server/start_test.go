package server

import (
	"net"
	"strings"
	"testing"

	"mcp_coder/internal/config"
	"mcp_coder/internal/workspace"
)

// The server binds its port before it publishes it. Started the other way
// round, a taken port ended the server with the tunnel still up: an orphan
// connector publishing whatever held the port (Iris, #1125).
func TestATakenPortPublishesNothing(t *testing.T) {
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
	published := false
	srv := &Server{cfg: cfg, registry: workspace.NewRegistry(cfg), publish: func() string {
		published = true
		return "https://taken.trycloudflare.com"
	}}
	if err := srv.Start(); err == nil || published {
		t.Fatalf("Start on a taken port: error %v, published %v", err, published)
	}
}

// TestStartRefusesTheNetworkWithoutAToken: a host other than this machine
// (0.0.0.0, a LAN address, "") puts a shell on the network; with no token,
// anyone who reaches the port can run commands. The server stays down and
// says what to do, as it does for a tunnel without a token.
func TestStartRefusesTheNetworkWithoutAToken(t *testing.T) {
	for _, host := range []string{"0.0.0.0", "", "192.168.1.20", "::"} {
		cfg := config.DefaultConfig()
		cfg.Host = host
		cfg.Port = 0
		cfg.AuthToken = ""
		cfg.StateDir, cfg.ConfigDir = t.TempDir(), t.TempDir()
		cfg.Logging.Format = config.LogJSON
		published := false
		srv := &Server{cfg: cfg, registry: workspace.NewRegistry(cfg), publish: func() string { published = true; return "" }}
		err := srv.Start()
		if err == nil || !strings.Contains(err.Error(), "mcp-coder config token new") || published {
			t.Errorf("Start on host %q with no token: %v (published %v), want a refusal naming the fix", host, err, published)
		}
	}
}
