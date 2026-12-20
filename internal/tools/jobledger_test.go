//go:build !windows

package tools

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// readLedger is the ledger file's entries.
func readLedger(t *testing.T, path string) []ledgerEntry {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the ledger: %v", err)
	}
	var file ledgerFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("the ledger is not JSON: %v\n%s", err, data)
	}
	if file.Server.PID != os.Getpid() {
		t.Errorf("the ledger names server %d, want this process %d", file.Server.PID, os.Getpid())
	}
	return file.Jobs
}

// A job that starts is noted with its process group (and, on Linux, when
// its leader started), and forgotten when it ends.
func TestJobLedgerNotesRunningJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "jobs-running.json")
	SetJobLedger(path)
	t.Cleanup(func() { SetJobLedger("") })
	if got := readLedger(t, path); len(got) != 0 {
		t.Fatalf("a fresh ledger holds %v", got)
	}
	j, err := backgroundJobs.start("", t.TempDir(), "sh", "sleep", []string{"60"}, "sleep 60", 120)
	if err != nil {
		t.Fatal(err)
	}
	entries := readLedger(t, path)
	if len(entries) != 1 || entries[0].Group != j.cmd.Process.Pid || entries[0].Command != "sleep 60" {
		t.Fatalf("ledger %+v, want the job's group %d", entries, j.cmd.Process.Pid)
	}
	if runtime.GOOS == "linux" && entries[0].Start == "" {
		t.Error("no start time noted on Linux")
	}
	j.kill()
	<-j.done
	if got := readLedger(t, path); len(got) != 0 {
		t.Errorf("an ended job stays in the ledger: %v", got)
	}
}

// startGroup starts command in a process group of its own, as jobs are.
func startGroup(t *testing.T, name string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(name, args...)
	configureProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	})
	return cmd
}

// The sweep stops the groups a run left: a leader alive that started when
// noted, or a group whose leader is gone; it leaves a pid reused since
// (another start time) and drops what is gone. The ledger goes.
func TestSweepLeftJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs-running.json")
	ours := startGroup(t, "sleep", "60")
	reused := startGroup(t, "sleep", "60")
	gone := exec.Command("true")
	configureProcessGroup(gone)
	if err := gone.Run(); err != nil {
		t.Fatal(err)
	}
	// A shell that left its child running in its group and ended.
	orphaned := startGroup(t, "sh", "-c", "sleep 60 & exit 0")
	_ = orphaned.Wait()

	start := func(pid int) string { s, _ := processStart(pid); return s }
	entries := []ledgerEntry{
		{Group: ours.Process.Pid, Start: start(ours.Process.Pid), Command: "ours"},
		{Group: reused.Process.Pid, Start: "1", Command: "reused"},
		{Group: gone.Process.Pid, Start: "1", Command: "gone"},
		{Group: orphaned.Process.Pid, Start: "1", Command: "orphaned"},
		{Group: 1, Command: "init"},
	}
	writeLedger(t, path, ledgerServer{PID: gone.Process.Pid}, entries)

	stopped, owner := SweepLeftJobs(path)
	if owner != 0 {
		t.Errorf("a gone server owns the ledger: %d", owner)
	}
	want := map[string]bool{"ours": true, "orphaned": true}
	if runtime.GOOS != "linux" {
		// No start times here: a leader alive is never taken for ours.
		want = map[string]bool{"orphaned": true}
	}
	got := map[string]bool{}
	for _, c := range stopped {
		got[c] = true
	}
	for c := range want {
		if !got[c] {
			t.Errorf("%s was not stopped (stopped %v)", c, stopped)
		}
	}
	for c := range got {
		if !want[c] {
			t.Errorf("%s was stopped", c)
		}
	}
	if want["ours"] {
		waited := make(chan error, 1)
		go func() { waited <- ours.Wait() }()
		select {
		case err := <-waited:
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Errorf("ours ended with %v, want killed", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("ours still runs")
		}
	}
	if err := syscall.Kill(reused.Process.Pid, 0); err != nil {
		t.Errorf("a reused pid's process was stopped: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the ledger is still there: %v", err)
	}
	if got, _ := SweepLeftJobs(path); got != nil {
		t.Errorf("no ledger, stopped %v", got)
	}
}

// writeLedger writes a ledger as a server would.
func writeLedger(t *testing.T, path string, server ledgerServer, jobs []ledgerEntry) {
	t.Helper()
	data, _ := json.Marshal(ledgerFile{Server: server, Jobs: jobs})
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// A ledger whose server still runs is that server's: a second server
// started beside it stops none of its jobs and leaves the file (TODO #354).
func TestSweepLeavesALiveServersJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jobs-running.json")
	live := startGroup(t, "sleep", "60")
	server := startGroup(t, "sleep", "60")
	start := func(pid int) string { s, _ := processStart(pid); return s }
	jobs := []ledgerEntry{{Group: live.Process.Pid, Start: start(live.Process.Pid), Command: "cargo build"}}
	writeLedger(t, path, ledgerServer{PID: server.Process.Pid, Start: start(server.Process.Pid)}, jobs)
	before, _ := os.ReadFile(path)
	stopped, owner := SweepLeftJobs(path)
	if len(stopped) != 0 || owner != server.Process.Pid {
		t.Errorf("stopped %v, owner %d: want nothing, owner %d", stopped, owner, server.Process.Pid)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("the live server's ledger changed: %s", after)
	}
	if err := syscall.Kill(live.Process.Pid, 0); err != nil {
		t.Errorf("the live server's job was stopped: %v", err)
	}
	if runtime.GOOS == "linux" {
		// The same pid with another start time is no longer that server.
		writeLedger(t, path, ledgerServer{PID: server.Process.Pid, Start: "1"}, jobs)
		if stopped, owner := SweepLeftJobs(path); owner != 0 || len(stopped) != 1 {
			t.Errorf("a reused server pid: stopped %v, owner %d", stopped, owner)
		}
	}
}
