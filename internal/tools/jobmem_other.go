//go:build !linux && !windows

package tools

import "os/exec"

// jobMemory is not measured here: the listing leaves the size out.
func jobMemory(*exec.Cmd) (uint64, bool) { return 0, false }

// jobCommit: no commit charge per job here; the working set stands in.
func jobCommit(*exec.Cmd) (uint64, uint64, bool) { return 0, 0, false }

// jobCommitPeak: none here.
func jobCommitPeak(*exec.Cmd) (uint64, bool) { return 0, false }

// readProcessInfo reads no process here.
func readProcessInfo(int) (int64, uint64, bool) { return 0, 0, false }
