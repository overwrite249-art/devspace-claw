//go:build !windows

package tools

import (
	"syscall"
	"time"
)

// The process calls of a freeze off Windows (TODO #973): the job is its
// process group, stopped and continued as one; no trim, no CPU reading (the
// stall check skips it), no shared servers to spare.

type unixProcs struct{}

func platformProcs() procOps { return unixProcs{} }

func (unixProcs) members(*job) []int { return nil }
func (unixProcs) image(int) string   { return "" }

func (unixProcs) suspend(j *job, _ int) error {
	if j.cmd == nil || j.cmd.Process == nil {
		return syscall.ESRCH
	}
	return syscall.Kill(-j.cmd.Process.Pid, syscall.SIGSTOP)
}

func (unixProcs) resume(j *job, _ int) error {
	if j.cmd == nil || j.cmd.Process == nil {
		return syscall.ESRCH
	}
	return syscall.Kill(-j.cmd.Process.Pid, syscall.SIGCONT)
}

func (unixProcs) trim(int)                              {}
func (unixProcs) cpu(*job) (time.Duration, bool)        { return 0, false }
func (unixProcs) killSparing(*job, func(int) bool) bool { return false }
