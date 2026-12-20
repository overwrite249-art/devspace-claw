//go:build !windows

package tools

import (
	"os/exec"
	"syscall"
)

// configureProcessGroup puts the shell in its own process group so that every
// process it starts can be signalled at once.
func configureProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

// straysMatter: a process group keeps a job's processes whatever their
// parents, so a kill reaches them all (TODO #139).
func straysMatter() bool { return false }

// jobMembers: a job's processes are its process group here, which needs no
// list (jobmem_linux.go reads it).
func jobMembers(*exec.Cmd) []int { return nil }

// killPIDTree is not needed here (straysMatter).
func killPIDTree(pid int) error { return syscall.Kill(pid, syscall.SIGKILL) }

// killProcessTree signals the whole process group.
//
// Killing only the shell left grandchildren alive holding the output pipe, so
// the read blocked long after the timeout had fired.
//
// The group is the shell's pid (configureProcessGroup), so it is signalled by
// that id even once the shell itself has exited and been reaped: asking the
// shell for its group then fails, while a backgrounded grandchild still holds
// the output. The id cannot have gone to anyone else while the group has a
// member left.
func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}

	// Only a group this server made is signalled: any other one could be the
	// server's own.
	if attr := cmd.SysProcAttr; attr != nil && attr.Setpgid && attr.Pgid == 0 {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	_ = cmd.Process.Kill()
}

// startProcessTree starts cmd. Its process group (configureProcessGroup) is
// all killProcessTree needs here.
func startProcessTree(cmd *exec.Cmd) error { return cmd.Start() }

// releaseProcessTree has nothing to let go of here: a process group is not a
// handle.
func releaseProcessTree(*exec.Cmd) {}
