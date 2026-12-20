//go:build !windows

package tools

import (
	"errors"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestJobKillReachesAGrandchildAfterTheShellExited: a backgrounded grandchild
// keeps the output pipe, so the job runs on after its shell exited and was
// reaped; job_kill must still stop the grandchild's process group.
func TestJobKillReachesAGrandchildAfterTheShellExited(t *testing.T) {
	out := startTestJob(t, "sleep 30 & echo $!")
	j, ok := backgroundJobs.lookup(out.JobID)
	if !ok {
		t.Fatal("job not registered")
	}

	grandchild := 0
	shellGone := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if grandchild == 0 {
			if lines, _, _, _ := j.sink.snapshot(1, 10); len(lines) > 0 {
				for _, line := range lines {
					if pid, err := strconv.Atoi(strings.TrimSpace(line)); err == nil {
						grandchild = pid
					}
				}
			}
		}
		if errors.Is(syscall.Kill(j.cmd.Process.Pid, 0), syscall.ESRCH) {
			shellGone = true
		}
		if grandchild != 0 && shellGone {
			break
		}
	}
	if grandchild == 0 || !shellGone {
		t.Fatalf("setup: grandchild pid %d, shell gone %v", grandchild, shellGone)
	}
	t.Cleanup(func() { _ = syscall.Kill(grandchild, syscall.SIGKILL) })
	if !j.running() {
		t.Fatal("setup: the job ended although the grandchild holds its output")
	}

	j.kill()
	select {
	case <-j.done:
	case <-time.After(5 * time.Second):
		t.Fatal("job_kill left the grandchild running: the job never ended")
	}
}

// TestKillRunningJobsReturnsOnceTheyHaveStopped: a shutdown that says the jobs
// are stopped must not leave them listed as running until their goroutines
// get scheduled (the loaded-machine flake in TestShutdownStopsEverythingQuietly).
func TestKillRunningJobsReturnsOnceTheyHaveStopped(t *testing.T) {
	startTestJob(t, "sleep 30")
	startTestJob(t, "sleep 30")
	if n := KillRunningJobs(); n < 2 {
		t.Fatalf("KillRunningJobs stopped %d job(s), want at least 2", n)
	}
	if running := RunningJobs(); len(running) != 0 {
		t.Errorf("still running right after KillRunningJobs: %+v", running)
	}
}
