package server

import (
	"strings"
	"testing"
	"time"

	"mcp_coder/internal/config"
)

// The server serves while its tunnel opens: cloudflared can take 11 s where
// the network's DNS leaves a TXT lookup unanswered, and the whole start waited
// for it (Mike #2042, TODO #90). The URL is there once the tunnel is.
func TestTheTunnelOpensBesideTheServer(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AuthToken = "t"
	s := &Server{cfg: cfg}
	release := make(chan struct{})
	started := time.Now()
	done := s.publishInBackground(func() string {
		<-release
		return "https://slow.trycloudflare.com"
	})
	if time.Since(started) > time.Second {
		t.Fatal("publishing held the start up")
	}
	if got := s.publicURL(); got != "" {
		t.Fatalf("a URL before the tunnel was up: %q", got)
	}
	if !rowsSay(s.startupGroups(), "Public", "opening") {
		t.Error("the start screen does not say the tunnel is still opening")
	}
	close(release)
	<-done
	if got := s.publicURL(); got != "https://slow.trycloudflare.com" {
		t.Fatalf("publicURL = %q once the tunnel is up", got)
	}
}

// A stop while cloudflared is still starting ends it: adopted after the stop,
// the child outlived the server, an orphan connector (TODO #90).
func TestAStopWhileTheTunnelStartsLeavesNoChild(t *testing.T) {
	s := &Server{cfg: config.DefaultConfig()}
	result := make(chan tunnelResult, 1)
	go func() { result <- s.runTunnel(quickSpec("url-never-registers", 30*time.Second)) }()
	time.Sleep(300 * time.Millisecond)
	s.stopTunnel()
	select {
	case res := <-result:
		if res.child != nil || res.url != "" {
			t.Errorf("a stopped start still gave a tunnel: %+v", res)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the start went on waiting after the stop")
	}
	s.tunnel.mu.Lock()
	child := s.tunnel.child
	s.tunnel.mu.Unlock()
	if child != nil {
		t.Error("a child was adopted after the stop")
	}
}

// rowsSay reports whether a group has a row labelled label whose value holds
// want.
func rowsSay(groups []summaryGroup, label, want string) bool {
	for _, g := range groups {
		for _, r := range g.rows {
			if r.Label == label && strings.Contains(r.Value, want) {
				return true
			}
		}
	}
	return false
}
