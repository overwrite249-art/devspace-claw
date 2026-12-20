//go:build !windows

package server

import (
	"os/exec"
	"syscall"
)

// detachProvider starts the tunnel provider in its own process group. A Ctrl+C
// typed at the server's terminal goes to the terminal's process group, and a
// provider in it would get the signal and exit on its own while the server was
// still deciding to stop, which the supervisor took for a crash and answered
// with restarts. In a group of its own the provider stops when the server
// stops it, and killProcessTree reaches its helpers through the group.
func detachProvider(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}
