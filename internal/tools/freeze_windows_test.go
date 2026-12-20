//go:build windows

package tools

import (
	"strings"
	"testing"
	"time"
)

// The real calls on this machine: a job's members are listed, named,
// suspended, trimmed and resumed, and its CPU time is read (TODO #973).
func TestTheWindowsFreezeCallsWorkOnARealJob(t *testing.T) {
	j := startJobAs(t, "Athena", "sleep 20")
	t.Cleanup(func() { j.kill(); <-j.done })
	p := windowsProcs{}
	var pids []int
	for range 50 {
		if pids = p.members(j); len(pids) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(pids) == 0 {
		t.Skip("no job object here (MCP_CODER_JOBOBJECTS off?)")
	}
	names := []string{}
	for _, pid := range pids {
		names = append(names, p.image(pid))
		if err := p.suspend(j, pid); err != nil {
			t.Errorf("suspend %d: %v", pid, err)
		}
		p.trim(pid)
	}
	if !strings.Contains(strings.Join(names, " "), ".exe") {
		t.Errorf("the members' names: %q", names)
	}
	for _, pid := range pids {
		if err := p.resume(j, pid); err != nil {
			t.Errorf("resume %d: %v", pid, err)
		}
	}
	if _, ok := p.cpu(j); !ok {
		t.Error("no CPU time from the job")
	}
	if !j.running() {
		t.Error("the job died of the freeze")
	}
}
