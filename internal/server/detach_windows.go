//go:build windows

package server

import (
	"os/exec"
	"syscall"
)

// detachProvider starts the tunnel provider in a new process group, which
// Windows does not send the console's Ctrl+C to: the provider stops when the
// server stops it. See detach_unix.go.
func detachProvider(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= syscall.CREATE_NEW_PROCESS_GROUP
}
