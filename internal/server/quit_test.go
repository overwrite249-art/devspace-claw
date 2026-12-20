package server

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp_coder/internal/config"
	"mcp_coder/internal/tools"
	"mcp_coder/internal/workspace"
)

// Quitting at once (a second Ctrl+C, a Serve error) stops the background
// jobs and closes the chat as the shutdown does, not only the tunnel.
func TestQuitNowStopsJobsAndTheChat(t *testing.T) {
	srv, session := chatServer(t)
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
	begun := time.Now()
	srv.quitNow()
	if took := time.Since(begun); took > 5*time.Second {
		t.Errorf("quitting at once took %s", took)
	}
	if n := len(tools.RunningJobs()); n != 0 {
		t.Errorf("%d background job(s) still run", n)
	}
	if !srv.chat.store.Closed() {
		t.Error("the chat log is still open")
	}
	srv.quitNow() // twice, as beside a shutdown under way: nothing breaks
}

// A start sweeps what the last run's ledger left, and says so on the
// startup screen and in server_status.
func TestStartSweepsJobsTheLastRunLeft(t *testing.T) {
	srv, _ := chatServer(t)
	path := filepath.Join(srv.cfg.StateDir, jobLedgerFile)
	if err := os.WriteFile(path, []byte(`{"server":{"pid":2147483001},"jobs":[{"group":2147483000,"command":"cargo test"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tools.SetJobLedger("") })
	srv.sweepJobs()
	if len(srv.sweptJobs) != 0 {
		t.Errorf("a group that is gone was stopped: %v", srv.sweptJobs)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("this run's ledger was not started: %v", err)
	}
	srv.sweptJobs = []string{"cargo test --release"}
	var b strings.Builder
	for _, g := range srv.startupGroups() {
		for _, row := range g.rows {
			b.WriteString(row.Label + " " + row.Value + "\n")
		}
	}
	if !strings.Contains(b.String(), "Jobs stopped 1 background job(s) the last run left running: cargo test --release") {
		t.Errorf("the startup screen does not say it:\n%s", b.String())
	}
	status := srv.serverStatus(0)
	if len(status.SweptJobs) != 1 || !strings.Contains(status.Result, "Stopped at start: 1 background job(s)") {
		t.Errorf("server_status: %+v", status)
	}
}

// A start whose port is taken (mostly another mcp-coder serving) leaves the
// jobs' ledger as it was: that server's jobs go on (TODO #354).
func TestAStartWithThePortTakenLeavesTheLedger(t *testing.T) {
	// A server of its own, not chatServer's: Start opens the chat again.
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{t.TempDir()}
	cfg.StateDir = t.TempDir()
	t.Setenv("MCP_CODER_HINT_DIR", filepath.Join(t.TempDir(), "no-hints"))
	srv := &Server{cfg: cfg, registry: workspace.NewRegistry(cfg)}
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = taken.Close() })
	srv.cfg.Host = "127.0.0.1"
	srv.cfg.Port = taken.Addr().(*net.TCPAddr).Port
	srv.publish = func() string { return "" }
	path := filepath.Join(srv.cfg.StateDir, jobLedgerFile)
	ledger := []byte(`{"server":{"pid":2147483001},"jobs":[{"group":2147483000,"command":"cargo test"}]}`)
	if err := os.WriteFile(path, ledger, 0o644); err != nil {
		t.Fatal(err)
	}
	var listenErr *ListenError
	if err := srv.Start(); !errors.As(err, &listenErr) {
		t.Fatalf("Start = %v, want the port taken", err)
	}
	if got, _ := os.ReadFile(path); string(got) != string(ledger) {
		t.Errorf("the ledger changed: %s", got)
	}
}
