//go:build !windows

package tools

import (
	"errors"
	"os/exec"
	"syscall"
)

// processGroup is the process group a job's shell leads, or 0 for none
// (configureProcessGroup gives every job one).
func processGroup(cmd *exec.Cmd) int {
	if cmd == nil || cmd.Process == nil {
		return 0
	}
	if attr := cmd.SysProcAttr; attr != nil && attr.Setpgid && attr.Pgid == 0 {
		return cmd.Process.Pid
	}
	return 0
}

// processAlive reports whether pid names a process (of any user).
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// stopGroupLeft kills a group a ledger noted, when it is still the job's:
// its leader alive with the start time noted, or gone while the group still
// has members (a pid is not given again while a group of that id exists).
// A leader alive that cannot be told apart (no start time on this system,
// or none noted) is left alone: it could be another program's.
func stopGroupLeft(e ledgerEntry) bool {
	if e.Group <= 1 {
		return false
	}
	// Gone (ESRCH), or not this user's (EPERM): nothing to stop.
	if syscall.Kill(-e.Group, 0) != nil {
		return false
	}
	if start, ok := processStart(e.Group); ok {
		if e.Start == "" || start != e.Start {
			return false
		}
	} else if syscall.Kill(e.Group, 0) == nil {
		return false
	}
	return syscall.Kill(-e.Group, syscall.SIGKILL) == nil
}
