package tools

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// This file is the Windows process-tree logic, kept free of Windows calls so
// it runs (and is tested) everywhere; process_windows.go plugs the real job
// object API into it.
//
// taskkill /T walks parent links, and those break once the shell exits: a
// backgrounded grandchild of a timed-out or killed command was never found.
// A job object holds every process started inside it whatever its parent, so
// the shell is started suspended, put in a job, then resumed, and a kill ends
// the job. Closing a job's handle ends nothing, so what an agent left running
// on purpose outlives a server restart, as a process group does on Unix.

// jobAPI is the part of the job object API the tree needs.
type jobAPI interface {
	create() (uintptr, error)               // a job; closing it ends nothing
	assign(job uintptr, pid int) error      // put a process in it
	resume(pid int) error                   // resume a process started suspended
	terminate(job uintptr) error            // end every process in it
	active(job uintptr) (int, error)        // how many of its processes still run
	pids(job uintptr) ([]int, error)        // the processes in it now
	cpu(job uintptr) (time.Duration, error) // its processes' CPU time so far
	peakCommit(job uintptr) (uint64, error) // the most its processes committed at once, ended ones included
	close(job uintptr) error
}

// jobObjectsWanted reads MCP_CODER_JOBOBJECTS's value: off, 0, false or
// no turns job objects off; they are on otherwise. They were opt-in until
// they had run on a real Windows machine (TODO #77); there they hold what
// MSYS bash starts past a fork and exec whose middle process ended, which
// parent links lose (TODO #229), and a failed resume still turns them off
// for the rest of the run.
func jobObjectsWanted(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "off", "0", "false", "no":
		return false
	}
	return true
}

// jobTree remembers the job of every command started through it.
type jobTree struct {
	api jobAPI
	// on is whether new commands are put in jobs; a failed resume turns it
	// off for the rest of the process.
	on   atomic.Bool
	mu   sync.Mutex
	jobs map[*exec.Cmd]uintptr
	// kept are the commands waited for whose job still had processes in it
	// (a backgrounded child); each is closed once it has none.
	kept map[*exec.Cmd]bool
}

func newJobTree(api jobAPI, on bool) *jobTree {
	tree := &jobTree{api: api, jobs: make(map[*exec.Cmd]uintptr), kept: make(map[*exec.Cmd]bool)}
	tree.on.Store(on)
	return tree
}

// enabled reports whether new commands are started in a job.
func (t *jobTree) enabled() bool { return t.on.Load() }

// attach puts a command started suspended into a job of its own and resumes
// it. The command is resumed whatever happens before that, or it would hang
// suspended for good; without a job, kill falls back to taskkill. An error
// means the command could not be resumed and was ended.
func (t *jobTree) attach(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return errors.New("attach: the command has not started")
	}
	pid := cmd.Process.Pid
	job, err := t.api.create()
	if err == nil {
		if assignErr := t.api.assign(job, pid); assignErr != nil {
			_ = t.api.close(job)
			err = assignErr
		}
	}
	if resumeErr := t.api.resume(pid); resumeErr != nil {
		if err == nil {
			_ = t.api.terminate(job)
			_ = t.api.close(job)
		}
		_ = cmd.Process.Kill()
		// Whatever made it fail would fail the next command too.
		t.on.Store(false)
		return fmt.Errorf("resume the started command: %w", resumeErr)
	}
	if err != nil {
		return nil // runs without a job; kill uses taskkill
	}
	t.mu.Lock()
	t.jobs[cmd] = job
	t.sweepLocked()
	t.mu.Unlock()
	return nil
}

// sweepLocked closes the kept jobs whose last process has ended. It runs as
// commands start and end, so a kept job lasts no longer than its processes
// plus the next command. The caller holds t.mu.
func (t *jobTree) sweepLocked() {
	for cmd := range t.kept {
		if n, err := t.api.active(t.jobs[cmd]); err == nil && n > 0 {
			continue
		}
		_ = t.api.close(t.jobs[cmd])
		delete(t.jobs, cmd)
		delete(t.kept, cmd)
	}
}

// plainCopy is a fresh, unstarted copy of a command whose start was abandoned
// before it ran a single instruction (a failed resume), so that same call can
// still run the plain way. Only a command that reads no input and writes to
// writers can be: one whose output is a pipe the caller already holds
// (StdoutPipe) would write where nobody reads.
func plainCopy(cmd *exec.Cmd) (*exec.Cmd, bool) {
	if cmd.Stdin != nil || len(cmd.ExtraFiles) > 0 {
		return nil, false
	}
	for _, w := range []io.Writer{cmd.Stdout, cmd.Stderr} {
		if _, isFile := w.(*os.File); isFile {
			return nil, false
		}
	}
	fresh := &exec.Cmd{Path: cmd.Path, Args: cmd.Args, Env: cmd.Env, Dir: cmd.Dir, Stdout: cmd.Stdout, Stderr: cmd.Stderr}
	if cmd.SysProcAttr != nil {
		attr := *cmd.SysProcAttr
		fresh.SysProcAttr = &attr
	}
	return fresh, true
}

// pids are the processes in the command's job now; false when it has no
// job or the job cannot be read. The job is read under t.mu: a kill or a
// sweep closes its handle under it, and a handle closed in between could
// already name another object (Apollo, TODO #244).
func (t *jobTree) pids(cmd *exec.Cmd) ([]int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	job, ok := t.jobs[cmd]
	if !ok {
		return nil, false
	}
	pids, err := t.api.pids(job)
	if err != nil {
		return nil, false
	}
	return pids, true
}

// cpu is the CPU time of the command's job so far; false without one.
func (t *jobTree) cpu(cmd *exec.Cmd) (time.Duration, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	job, ok := t.jobs[cmd]
	if !ok {
		return 0, false
	}
	d, err := t.api.cpu(job)
	return d, err == nil
}

// peakCommit is the most the command's job committed at once (exited
// processes included: a linker's short spike that sampling misses, Iris q1
// on TODO #1378); false without a job.
func (t *jobTree) peakCommit(cmd *exec.Cmd) (uint64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	job, ok := t.jobs[cmd]
	if !ok {
		return 0, false
	}
	peak, err := t.api.peakCommit(job)
	return peak, err == nil
}

// kill ends every process in the command's job and reports whether it had
// one. The handle is closed and forgotten.
func (t *jobTree) kill(cmd *exec.Cmd) bool {
	t.mu.Lock()
	job, ok := t.jobs[cmd]
	delete(t.jobs, cmd)
	delete(t.kept, cmd)
	t.mu.Unlock()
	if !ok {
		return false
	}
	_ = t.api.terminate(job)
	_ = t.api.close(job)
	return true
}

// release is called once the command was waited for. A job with nothing left
// in it is closed; one whose processes still run (a backgrounded child) is
// kept, so a later kill still reaches them and the server's exit ends them.
func (t *jobTree) release(cmd *exec.Cmd) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.jobs[cmd]; ok {
		t.kept[cmd] = true
	}
	t.sweepLocked()
}
