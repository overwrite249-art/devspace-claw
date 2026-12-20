//go:build linux

package tools

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// readProcessInfo reads one process's start (clock ticks since boot) and
// resident memory, for a build cache's compilers (TODO #133).
func readProcessInfo(pid int) (int64, uint64, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, 0, false
	}
	text := string(data)
	_, rss, ok := parseProcStat(text)
	if !ok {
		return 0, 0, false
	}
	fields := strings.Fields(text[strings.LastIndexByte(text, ')')+1:])
	start, err := strconv.ParseInt(fields[19], 10, 64) // field 22
	if err != nil {
		return 0, 0, false
	}
	return start, rss * uint64(os.Getpagesize()), true
}

// jobMemory sums the resident memory of every process in the job's process
// group (configureProcessGroup makes the shell lead one): a grandchild whose
// shell has exited is still counted. False when the job has no group of its
// own or no member is left.
func jobMemory(cmd *exec.Cmd) (uint64, bool) {
	group := processGroup(cmd)
	if group <= 0 {
		return 0, false
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0, false
	}
	page := uint64(os.Getpagesize())
	var total uint64
	found := false
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		data, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue // ended while we looked
		}
		if g, rss, ok := parseProcStat(string(data)); ok && g == group {
			total += rss * page
			found = true
		}
	}
	return total, found
}

// jobCommit: Linux has no per-process commit charge that adds up to the
// system's Committed_AS, so the working set stands in, as before (Iris q4 on
// TODO #1378).
func jobCommit(*exec.Cmd) (uint64, uint64, bool) { return 0, 0, false }

// jobCommitPeak: none on Linux (jobCommit).
func jobCommitPeak(*exec.Cmd) (uint64, bool) { return 0, false }
