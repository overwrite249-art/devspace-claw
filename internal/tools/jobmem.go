package tools

import (
	"strconv"
	"strings"

	"mcp_coder/internal/slots"
)

// A job's memory is what all its processes hold now: the shell and whatever
// it started (a build's compilers, a test binary). Each system finds them its
// own way (jobmem_linux.go: the job's process group; jobmem_windows.go: the
// parent links from the shell); a size that cannot be read is left out
// rather than guessed.

// jobMemoryOf measures a job's processes; tests put their own sizes in, and
// their own process table and process reads for a build cache's compilers.
var (
	jobMemoryOf     = jobMemory
	jobCommitOf     = jobCommit     // TODO #1378
	jobCommitPeakOf = jobCommitPeak // its job object's peak as it ends
	listProcesses   = slots.ListProcesses
	readProcess     = readProcessInfo
)

// cacheHelp is the memory of the compilers a build cache's server (sccache)
// runs for each running job, which no job's own tree holds (Circe, TODO
// #133); nil when there are none.
func cacheHelp(jobs []*job) map[*job]uint64 {
	folders := map[int]string{}
	byShell := map[int]*job{}
	for _, j := range jobs {
		if j.running() && j.cmd != nil && j.cmd.Process != nil {
			folders[j.cmd.Process.Pid] = j.cwd
			byShell[j.cmd.Process.Pid] = j
		}
	}
	if len(folders) == 0 {
		return nil
	}
	procs, err := listProcesses()
	if err != nil {
		return nil
	}
	shares := slots.CacheCompilers(procs, folders)
	if len(shares) == 0 {
		return nil
	}
	children := map[int][]int{}
	for _, p := range procs {
		if p.PID != p.PPID {
			children[p.PPID] = append(children[p.PPID], p.PID)
		}
	}
	help := map[*job]uint64{}
	for shell, list := range shares {
		for _, s := range list {
			if bytes, ok := treeMemory(s.PID, children, readProcess); ok {
				help[byShell[shell]] += uint64(float64(bytes) * s.Part)
			}
		}
	}
	return help
}

// processQuery reads one process: when it started (in any unit that orders
// processes) and the bytes it holds; false when it is gone or closed to us.
type processQuery func(pid int) (start int64, bytes uint64, ok bool)

// treeMemory sums the bytes of root and every process descended from it
// through children (parent pid to child pids). A "child" that started before
// its parent is not one: the parent's pid was reused, and its real children
// belong to someone else. False when root cannot be read.
func treeMemory(root int, children map[int][]int, query processQuery) (uint64, bool) {
	rootStart, total, ok := query(root)
	if !ok {
		return 0, false
	}
	type node struct {
		pid   int
		start int64
	}
	queue := []node{{root, rootStart}}
	seen := map[int]bool{root: true}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, child := range children[n.pid] {
			if seen[child] {
				continue
			}
			seen[child] = true
			start, bytes, ok := query(child)
			if !ok || start < n.start {
				continue
			}
			total += bytes
			queue = append(queue, node{child, start})
		}
	}
	return total, true
}

// membersMemory sums the bytes of a job object's processes (members, which
// hold the shell, root, while it runs). False when root cannot be read.
func membersMemory(root int, members []int, query processQuery) (uint64, bool) {
	_, total, ok := query(root)
	if !ok {
		return 0, false
	}
	for _, pid := range members {
		if pid == root {
			continue
		}
		if _, bytes, ok := query(pid); ok {
			total += bytes
		}
	}
	return total, true
}

// parseProcStat reads a Linux /proc/<pid>/stat line: the process group (field
// 5) and the resident set in pages (field 24). The command name, in
// parentheses, may hold spaces and parentheses: the fields count from after
// its last ")".
func parseProcStat(text string) (group int, rssPages uint64, ok bool) {
	end := strings.LastIndexByte(text, ')')
	if end < 0 {
		return 0, 0, false
	}
	fields := strings.Fields(text[end+1:])
	// fields[0] is field 3 (the state): field 5 is fields[2], 24 is fields[21].
	if len(fields) < 22 {
		return 0, 0, false
	}
	group, err := strconv.Atoi(fields[2])
	if err != nil {
		return 0, 0, false
	}
	rss, err := strconv.ParseInt(fields[21], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return group, uint64(max(0, rss)), true
}
