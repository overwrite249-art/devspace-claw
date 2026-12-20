package tools

import "os/exec"

// KillProcessTree kills cmd and every process it started: its process group
// where it has one of its own, taskkill /T on Windows.
func KillProcessTree(cmd *exec.Cmd) { killProcessTree(cmd) }
