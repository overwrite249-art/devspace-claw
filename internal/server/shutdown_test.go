package server

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"mcp_coder/internal/tools"
)

// Shutting down stops the tunnel without a restart, the background jobs and
// the chat, and ends the HTTP server, all within the grace period.
func TestShutdownStopsEverythingQuietly(t *testing.T) {
	srv, session := chatServer(t)
	srv.restartBase, srv.restartMax = time.Millisecond, 2*time.Millisecond

	opened := callTool(t, session, "open_workspace", map[string]any{"path": srv.cfg.AllowedRoots[0]}, nil)
	var ws struct {
		WorkspaceID string `json:"workspaceId"`
	}
	raw, _ := json.Marshal(opened.StructuredContent)
	_ = json.Unmarshal(raw, &ws)
	started := callTool(t, session, "bash", map[string]any{"workspaceId": ws.WorkspaceID, "command": "sleep 30", "background": true}, nil)
	if started.IsError || len(tools.RunningJobs()) == 0 {
		t.Fatalf("no background job: %s", contentText(started))
	}

	if res := srv.runTunnel(tunnelSpec{provider: "cloudflared", detail: "lingers", timeout: 30 * time.Second,
		build: helperTunnel("linger-after-url"), match: testTunnelURL}); res.child == nil {
		t.Fatalf("no provider: err=%v reason=%q", res.err, res.reason)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv.httpServer = &http.Server{Handler: srv.routes(http.NewServeMux()), ReadHeaderTimeout: time.Second}
	served := make(chan error, 1)
	go func() { served <- srv.httpServer.Serve(listener) }()

	// A page waiting on a long poll must not hold the shutdown up.
	polled := make(chan error, 1)
	go func() {
		resp, err := http.Get("http://" + listener.Addr().String() + "/chat/api/poll?after=0&v=" + jsonInt(srv.chat.store.Version()) + "&wait=25")
		if err == nil {
			_ = resp.Body.Close()
		}
		polled <- err
	}()
	time.Sleep(100 * time.Millisecond)

	start := time.Now()
	srv.shutdown(make(chan struct{}), 3*time.Second)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("shutdown took %s", took)
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		t.Errorf("Serve returned %v", err)
	}
	select {
	case err := <-polled:
		if err != nil {
			t.Logf("the poll ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the long poll was still waiting after the shutdown")
	}
	if running := tools.RunningJobs(); len(running) != 0 {
		t.Errorf("jobs still running: %+v", running)
	}
	if !srv.chat.store.Closed() {
		t.Error("the chat is still open")
	}
	time.Sleep(200 * time.Millisecond) // time for a supervisor to restart, if it would
	if report := srv.TunnelReport(0); report.State != tunnelStopped || report.Restarts != 0 || strings.Contains(report.LastExit, "exit") {
		t.Errorf("tunnel after shutdown: %+v", report)
	}
}
