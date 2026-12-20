//go:build !windows

package server

import (
	"syscall"
	"testing"
	"time"

	"mcp_coder/internal/config"
)

// A Ctrl+C at the terminal goes to its process group; the provider must not be
// in it, or it exits by itself mid-shutdown and gets restarted.
func TestTheProviderRunsInItsOwnProcessGroup(t *testing.T) {
	s := &Server{cfg: config.DefaultConfig()}
	t.Cleanup(s.stopTunnel)
	res := s.runTunnel(tunnelSpec{
		provider: "cloudflared",
		detail:   "lingers",
		timeout:  30 * time.Second,
		build:    helperTunnel("linger-after-url"),
		match:    testTunnelURL,
	})
	if res.child == nil {
		t.Fatalf("no provider: err=%v reason=%q", res.err, res.reason)
	}
	pid := res.child.cmd.Process.Pid
	pgid, err := syscall.Getpgid(pid)
	if err != nil {
		t.Fatal(err)
	}
	if pgid != pid || pgid == syscall.Getpgrp() {
		t.Errorf("provider %d is in process group %d (ours is %d), want a group of its own", pid, pgid, syscall.Getpgrp())
	}
}
