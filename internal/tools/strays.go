package tools

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"mcp_coder/internal/slots"
)

// Stopping a job on Windows without job objects follows parent links
// (taskkill /T), which a process that ended between the shell and its build
// breaks: the job's bash and cargo ran on after 'Stopped' (Eos, TODO #139).
// What the kill could not reach is found and stopped here.

// killTreeOf stops a process and its tree; tests put their own in.
var killTreeOf = killPIDTree

// strayChecks is how many times the process table is read again, a tenth
// of a second apart, for what a stray kill left.
const strayChecks = 10

// killStrays stops the job's orphaned build chains (slots.Strays) by their
// tops and reads the process table again; it says what was stopped and what
// still runs, empty when there was nothing to stop.
func killStrays(j *job) string {
	if !straysMatter() || j.cmd == nil || j.cmd.Process == nil {
		return ""
	}
	procs, err := listProcesses()
	if err != nil {
		return ""
	}
	j.mu.Lock()
	me := slots.SlotJob{Root: j.cmd.Process.Pid, Start: j.startedAt, Command: j.command, Folder: j.cwd}
	j.mu.Unlock()
	var others []slots.SlotJob
	for _, o := range backgroundJobs.list() {
		if o == j || !o.running() || o.cmd == nil || o.cmd.Process == nil {
			continue
		}
		o.mu.Lock()
		others = append(others, slots.SlotJob{Root: o.cmd.Process.Pid, Start: o.startedAt, Command: o.command, Folder: o.cwd})
		o.mu.Unlock()
	}
	tops := slots.Strays(procs, me, others, []string{j.cwd})
	if len(tops) == 0 {
		return ""
	}
	started := map[int]time.Time{}
	for _, p := range procs {
		started[p.PID] = p.Start
	}
	for _, pid := range tops {
		_ = killTreeOf(pid)
	}
	left := tops
	for check := 0; check < strayChecks && len(left) > 0; check++ {
		if check > 0 {
			time.Sleep(100 * time.Millisecond)
		}
		now, err := listProcesses()
		if err != nil {
			break
		}
		alive := map[int]bool{}
		for _, p := range now {
			if t, ok := started[p.PID]; ok && t.Equal(p.Start) {
				alive[p.PID] = true
			}
		}
		var still []int
		for _, pid := range left {
			if alive[pid] {
				still = append(still, pid)
			}
		}
		left = still
	}
	report := fmt.Sprintf(" It had also left %s whose parent had ended (PID %s): stopped too.", plural(len(tops), "build"), pidList(tops))
	if len(left) > 0 {
		report = fmt.Sprintf(" It had also left %s whose parent had ended (PID %s); still running: PID %s.", plural(len(tops), "build"), pidList(tops), pidList(left))
	}
	return report
}

func pidList(pids []int) string {
	parts := make([]string, len(pids))
	for i, pid := range pids {
		parts[i] = strconv.Itoa(pid)
	}
	return strings.Join(parts, ", ")
}

func plural(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return strconv.Itoa(n) + " " + what + "s"
}
