//go:build windows

package tools

import "os/exec"

// processGroup is none here: a job's tree is a job object when
// MCP_CODER_JOBOBJECTS is on, and the ledger has nothing to sweep.
func processGroup(*exec.Cmd) int { return 0 }

// processAlive is not asked here: no ledger names a job (processGroup is
// 0), and a ledger's server is told by its start time where one is read.
func processAlive(int) bool { return false }

// stopGroupLeft has no group to stop here (processGroup is 0).
func stopGroupLeft(ledgerEntry) bool { return false }
