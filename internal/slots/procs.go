package slots

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Proc is one process on the machine.
type Proc struct {
	PID, PPID int
	Name      string // the executable's file name, lower case, without .exe
	Start     time.Time
	Command   string // its command line, when it could be read
}

// Unclaimed is a build running outside the server's jobs (TODO #75): a
// cargo started by hand or by a tool, which the queue cannot see.
type Unclaimed struct {
	PID      int
	Start    time.Time
	Command  string
	Worktree string // the repository its compilers work in, when found
}

// SlotJob is a running slot job as FindUnclaimed sees it: its shell's pid,
// when it started, its command and its folder, and on Windows the pids its
// job object holds.
type SlotJob struct {
	Root    int
	Start   time.Time
	Command string
	Folder  string
	// Members are the processes in the job's job object, whatever their
	// parent links say: MSYS bash runs a script's commands through a fork
	// and exec whose middle process ends, so the parent walk stops short of
	// the shell, but the job object holds them all (TODO #229). Empty
	// without a job object.
	Members []int
}

// builders are the programs whose runs count as builds.
var builders = map[string]bool{"cargo": true}

// insideCargo reports whether p runs inside another cargo's run: its parent
// is a cargo, or a cargo is reached through what cargo runs between itself
// and a cargo of its own (a cargo-<tool> subcommand such as cargo-clippy or
// cargo-nextest, and rustup's cargo proxy). cargo clippy runs cargo-clippy,
// which runs cargo check through the proxy: one build, told once (TODO #229).
func insideCargo(p Proc, byPID map[int]Proc) bool {
	for hops := 0; hops < 8; hops++ {
		parent, ok := byPID[p.PPID]
		if !ok || parent.PID == p.PID || (!parent.Start.IsZero() && !p.Start.IsZero() && parent.Start.After(p.Start)) {
			return false
		}
		if builders[parent.Name] {
			return true
		}
		if parent.Name != "rustup" && !strings.HasPrefix(parent.Name, "cargo-") {
			return false
		}
		p = parent
	}
	return false
}

// FindUnclaimed lists the build processes (cargo) not started inside one of
// jobs (the server's running slot jobs), one per build: a cargo whose parent
// is a cargo is part of its parent's run. The worktree is the repository,
// under one of roots, a path in the run's command lines lies in. A build the
// parent links do not tie to a job may still be its (claimedBy).
func FindUnclaimed(procs []Proc, jobs []SlotJob, roots []string) []Unclaimed {
	byPID := map[int]Proc{}
	children := map[int][]int{}
	for _, p := range procs {
		byPID[p.PID] = p
		if p.PPID != p.PID {
			children[p.PPID] = append(children[p.PPID], p.PID)
		}
	}
	inJobs := map[int]bool{}
	for _, j := range jobs {
		inJobs[j.Root] = true
		for _, pid := range j.Members {
			inJobs[pid] = true
		}
	}
	// inJob walks up the parent links; a parent that started after its
	// child is not its parent (its pid was reused), which ends the walk.
	inJob := func(p Proc) bool {
		for hops := 0; hops < 64; hops++ {
			if inJobs[p.PID] {
				return true
			}
			parent, ok := byPID[p.PPID]
			if !ok || parent.PID == p.PID || (!parent.Start.IsZero() && !p.Start.IsZero() && parent.Start.After(p.Start)) {
				return false
			}
			p = parent
		}
		return false
	}
	var out []Unclaimed
	for _, p := range procs {
		if !builders[p.Name] {
			continue
		}
		if insideCargo(p, byPID) {
			continue // a cargo inside a cargo run
		}
		if inJob(p) || quickCargo(p.Command) {
			continue
		}
		u := Unclaimed{PID: p.PID, Start: p.Start, Command: shortCommand(p.Command)}
		// The run's processes, breadth first: the first path in a command
		// line that lies in a repository names the worktree.
		queue := []int{p.PID}
		for seen := 0; len(queue) > 0 && u.Worktree == "" && seen < 256; seen++ {
			pid := queue[0]
			queue = queue[1:]
			u.Worktree = repositoryIn(byPID[pid].Command, roots)
			queue = append(queue, children[pid]...)
		}
		if claimedBy(p, u.Worktree, jobs) {
			continue
		}
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	return out
}

// compilers are the programs a build cache's server runs for a cargo.
var compilers = map[string]bool{"rustc": true, "clippy-driver": true}

// Share is a part of one process tree's memory that a job is given:
// all of it (Part 1), or an equal part when several jobs may own it.
type Share struct {
	PID  int
	Part float64
}

// CacheCompilers are the compilers a build cache's server runs for the jobs
// (Circe, TODO #133): sccache starts one server, outside every job, and runs
// each rustc a cargo asks it for as the server's child, so no job's process
// tree holds them. jobs maps each running job's shell pid to its folder. A
// compiler goes to the job whose folder (the deepest) a path in its command
// line lies in, as its --out-dir does when the build folder is the
// worktree's; one that names none is shared equally by the jobs with an
// sccache client in their tree. The result lists, per job, the compilers'
// pids: each with its descendants is the job's to count.
func CacheCompilers(procs []Proc, jobs map[int]string) map[int][]Share {
	byPID := map[int]Proc{}
	children := map[int][]int{}
	for _, p := range procs {
		byPID[p.PID] = p
		if p.PPID != p.PID {
			children[p.PPID] = append(children[p.PPID], p.PID)
		}
	}
	// jobOf walks up the parent links to a job's shell; a parent that
	// started after its child is not its parent (its pid was reused).
	jobOf := func(p Proc) (int, bool) {
		for hops := 0; hops < 64; hops++ {
			if _, ok := jobs[p.PID]; ok {
				return p.PID, true
			}
			parent, ok := byPID[p.PPID]
			if !ok || parent.PID == p.PID || (!parent.Start.IsZero() && !p.Start.IsZero() && parent.Start.After(p.Start)) {
				return 0, false
			}
			p = parent
		}
		return 0, false
	}
	clients := map[int]bool{}
	var servers []Proc
	for _, p := range procs {
		if p.Name != "sccache" {
			continue
		}
		if job, ok := jobOf(p); ok {
			clients[job] = true
			continue
		}
		servers = append(servers, p)
	}
	out := map[int][]Share{}
	for _, server := range servers {
		for _, pid := range children[server.PID] {
			c := byPID[pid]
			if !compilers[c.Name] || (!server.Start.IsZero() && !c.Start.IsZero() && c.Start.Before(server.Start)) {
				continue
			}
			if job := jobFolderIn(c.Command, jobs); job != 0 {
				out[job] = append(out[job], Share{PID: pid, Part: 1})
				continue
			}
			for job := range clients {
				out[job] = append(out[job], Share{PID: pid, Part: 1 / float64(len(clients))})
			}
		}
	}
	return out
}

// jobFolderIn is the job (its shell's pid) whose folder, the deepest, an
// absolute path in command lies in; 0 when none.
func jobFolderIn(command string, jobs map[int]string) int {
	best, bestLen := 0, -1
	for _, field := range strings.FieldsFunc(command, func(r rune) bool { return r == ' ' || r == '"' || r == '\'' || r == '=' }) {
		if !filepath.IsAbs(field) {
			continue
		}
		field = filepath.Clean(field)
		for pid, folder := range jobs {
			if folder == "" {
				continue
			}
			folder = filepath.Clean(folder)
			if underRoot(field, folder) && (len(folder) > bestLen || (len(folder) == bestLen && pid < best)) {
				best, bestLen = pid, len(folder)
			}
		}
	}
	return best
}

// claimedBy reports whether a build the parent links tie to no job is a
// slot job's all the same: a process between them ended (bash -> [ended] ->
// bash -> cargo), which breaks the links, and the job's build was counted
// twice (Circe, TODO #135). It is when it started after the job did and its
// repository lies in the job's folder (or the folder in it); with no
// repository found yet, when every word of its command is in the job's.
func claimedBy(p Proc, worktree string, jobs []SlotJob) bool {
	words := strings.Fields(shortCommand(p.Command))
	for _, j := range jobs {
		if !j.Start.IsZero() && !p.Start.IsZero() && p.Start.Before(j.Start) {
			continue
		}
		if worktree != "" {
			if j.Folder != "" && (underRoot(worktree, filepath.Clean(j.Folder)) || underRoot(filepath.Clean(j.Folder), worktree)) {
				return true
			}
			continue
		}
		if len(words) > 1 && allWordsIn(words[1:], j.Command) {
			return true
		}
	}
	return false
}

// chainPrograms are what may stand between a job's shell and its build:
// shells and build drivers. A stray's chain holds nothing else.
var chainPrograms = map[string]bool{"bash": true, "sh": true, "dash": true, "cmd": true, "powershell": true,
	"pwsh": true, "cargo": true, "rustup": true, "make": true, "just": true, "env": true, "timeout": true}

// Strays are what a stopped job left running because its parent links
// broke (Eos, TODO #139): of the builds claimedBy the job (and by no other
// running job), each walked up through shells and build drivers to the one
// whose parent is gone, so stopping that top with its tree stops the build.
// Only a build whose repository is known (its compilers' paths) and lies in
// the job's folder is taken: a command's words alone are no reason to stop
// a process. A chain that reaches any other living program (a terminal, an
// editor, explorer) is no stray and is left alone, and so is a top older
// than the job. The tops are returned once each.
func Strays(procs []Proc, job SlotJob, others []SlotJob, roots []string) []int {
	byPID := map[int]Proc{}
	for _, p := range procs {
		byPID[p.PID] = p
	}
	seen := map[int]bool{}
	var tops []int
	for _, u := range FindUnclaimed(procs, others, roots) {
		p, ok := byPID[u.PID]
		if !ok || u.Worktree == "" || !claimedBy(p, u.Worktree, []SlotJob{job}) {
			continue
		}
		top, orphan := p, false
		for hops := 0; hops < 64; hops++ {
			parent, ok := byPID[top.PPID]
			if !ok || parent.PID == top.PID || (!parent.Start.IsZero() && !top.Start.IsZero() && parent.Start.After(top.Start)) {
				orphan = true // its parent is gone, or the pid is another's now
				break
			}
			if !chainPrograms[parent.Name] {
				break // a living program above it: not the job's leftover
			}
			top = parent
		}
		if !orphan || (!job.Start.IsZero() && !top.Start.IsZero() && top.Start.Before(job.Start)) || seen[top.PID] {
			continue
		}
		seen[top.PID] = true
		tops = append(tops, top.PID)
	}
	return tops
}

// allWordsIn reports whether each of words is a word of command.
func allWordsIn(words []string, command string) bool {
	have := map[string]bool{}
	for _, w := range strings.Fields(command) {
		have[strings.Trim(w, "\"'")] = true
	}
	for _, w := range words {
		if !have[strings.Trim(w, "\"'")] {
			return false
		}
	}
	return true
}

// quickCargo is a cargo run that builds nothing: an editor's rust-analyzer
// asks cargo metadata on every save, which is no build to count.
func quickCargo(command string) bool {
	fields := strings.Fields(shortCommand(command))
	for _, f := range fields[min(1, len(fields)):] {
		if strings.HasPrefix(f, "-") || strings.HasPrefix(f, "+") {
			continue
		}
		return f == "metadata" || f == "locate-project" || f == "version" || f == "--version"
	}
	return false
}

// shortCommand names the program by its file name: "C:\...\bin\cargo.exe"
// build -j 4 reads as cargo build -j 4.
func shortCommand(command string) string {
	command = strings.TrimSpace(command)
	var program, rest string
	if strings.HasPrefix(command, "\"") {
		end := strings.IndexByte(command[1:], '"')
		if end < 0 {
			return command
		}
		program, rest = command[1:end+1], command[end+2:]
	} else {
		program, rest, _ = strings.Cut(command, " ")
		rest = " " + rest
	}
	name := program[strings.LastIndexAny(program, "/\\")+1:]
	name = strings.TrimSuffix(strings.TrimSuffix(name, ".exe"), ".EXE")
	return strings.TrimSpace(name + rest)
}

// lstat is os.Lstat; tests count what is looked at.
var lstat = os.Lstat

// repositoryIn is the repository (the folder holding .git) of the first
// absolute path in a command line that lies under one of roots, looked for
// no higher than that root; empty when there is none. Nothing else is
// touched: a path on a share (\\host\x) made the server open an SMB
// connection to that host with this user's credentials (TODO #87).
func repositoryIn(command string, roots []string) string {
	for _, field := range strings.FieldsFunc(command, func(r rune) bool { return r == ' ' || r == '"' || r == '\'' || r == '=' }) {
		if !filepath.IsAbs(field) || strings.HasPrefix(filepath.VolumeName(field), `\\`) || strings.HasPrefix(field, `\\`) {
			continue
		}
		field = filepath.Clean(field)
		for _, root := range roots {
			root = filepath.Clean(root)
			if !underRoot(field, root) {
				continue
			}
			for dir := field; underRoot(dir, root); dir = filepath.Dir(dir) {
				if _, err := lstat(filepath.Join(dir, ".git")); err == nil {
					return dir
				}
				if dir == root {
					break
				}
			}
		}
	}
	return ""
}

// underRoot reports whether path is root or inside it (ignoring case on
// Windows, whose paths do).
func underRoot(path, root string) bool {
	if filepath.Separator == '\\' {
		path, root = strings.ToLower(path), strings.ToLower(root)
	}
	if path == root {
		return true
	}
	return strings.HasPrefix(path, strings.TrimSuffix(root, string(filepath.Separator))+string(filepath.Separator))
}
