package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mcp_coder/internal/slots"
	"mcp_coder/internal/workspace"
)

// Declared slot hints (TODO #960): a slot run's repository may say what its
// commands take in .mcp/slots.toml (committed) and .mcp/slots.local.toml
// (git-ignored). Only the main checkout's working copies count (main, as
// the trains leave it), never a worktree's own copy: a branch cannot loosen
// the queue for its own runs (Hestia). The checkout is found from the job's
// folder through git (a worktree's .git file → its gitdir → commondir), and
// must be inside the allowed roots (Iris).

const (
	slotHintsFile      = ".mcp/slots.toml"
	slotHintsLocalFile = ".mcp/slots.local.toml"
)

var slotRoots atomic.Pointer[func() []string]

// SetSlotRoots gives the allowed roots the hints' checkout must be in; nil:
// no hints are read.
func SetSlotRoots(roots func() []string) {
	if roots == nil {
		slotRoots.Store(nil)
		return
	}
	slotRoots.Store(&roots)
}

// hintsFile is one read of a hints file: its mtime and size, and its rows or
// why it was ignored.
type hintsFile struct {
	mod  time.Time
	size int64
	rows []slots.HintRow
	err  error
}

var slotHints = struct {
	sync.Mutex
	files map[string]hintsFile
}{files: map[string]hintsFile{}}

// hintsFor are the hints of cwd's main checkout; nil with none.
func hintsFor(cwd string) *slots.Hints {
	hook := slotRoots.Load()
	if hook == nil {
		return nil
	}
	checkout, ok := mainCheckout(cwd, (*hook)())
	if !ok {
		return nil
	}
	committed := filepath.Join(checkout, filepath.FromSlash(slotHintsFile))
	rows, okC := readHints(committed)
	local, okL := readHints(filepath.Join(checkout, filepath.FromSlash(slotHintsLocalFile)))
	if !okC && !okL {
		return nil
	}
	return slots.MergeHints(filepath.ToSlash(committed), rows, local)
}

// readHints reads one hints file, again only when it changed; false when it
// is missing or ignored (the room is told once per file and change).
func readHints(path string) ([]slots.HintRow, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return nil, false
	}
	slotHints.Lock()
	defer slotHints.Unlock()
	if f, ok := slotHints.files[path]; ok && f.mod.Equal(info.ModTime()) && f.size == info.Size() {
		return f.rows, f.err == nil
	}
	f := hintsFile{mod: info.ModTime(), size: info.Size()}
	if info.Size() > 64<<10 {
		f.err = fmt.Errorf("the file is %d bytes, over 65536", info.Size())
	} else if data, err := os.ReadFile(path); err != nil {
		f.err = err
	} else {
		f.rows, f.err = slots.ParseHints(data)
	}
	slotHints.files[path] = f
	if f.err != nil {
		announceSlot("slot hints %s ignored: %v", codeSpan(filepath.ToSlash(path)), f.err)
		return nil, false
	}
	return f.rows, true
}

// mainCheckout is the main checkout of the git repository cwd is in: the
// folder whose .git is a directory, or, for a worktree, the folder of the
// common git directory its .git file leads to. False outside a repository,
// above the allowed roots, or for a bare repository.
func mainCheckout(cwd string, roots []string) (string, bool) {
	if len(roots) == 0 {
		return "", false
	}
	dir := filepath.Clean(cwd)
	for {
		if _, err := workspace.AssertAllowedPath(dir, roots); err != nil {
			return "", false
		}
		dotGit := filepath.Join(dir, ".git")
		if info, err := os.Stat(dotGit); err == nil {
			checkout := dir
			if !info.IsDir() {
				var ok bool
				if checkout, ok = checkoutOfWorktree(dir, dotGit); !ok {
					return "", false
				}
			}
			if _, err := workspace.AssertAllowedPath(checkout, roots); err != nil {
				return "", false
			}
			return checkout, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false
		}
		dir = parent
	}
}

// checkoutOfWorktree follows a worktree's .git file ("gitdir: <path>") to
// its gitdir, that one's commondir to the common .git, and returns the
// folder holding it.
func checkoutOfWorktree(dir, dotGit string) (string, bool) {
	data, err := os.ReadFile(dotGit)
	if err != nil {
		return "", false
	}
	line, _, _ := strings.Cut(string(data), "\n")
	gitdir, ok := strings.CutPrefix(strings.TrimSpace(line), "gitdir:")
	if !ok {
		return "", false
	}
	gitdir = absUnder(dir, strings.TrimSpace(gitdir))
	common := gitdir
	if data, err := os.ReadFile(filepath.Join(gitdir, "commondir")); err == nil {
		common = absUnder(gitdir, strings.TrimSpace(string(data)))
	}
	if !strings.EqualFold(filepath.Base(common), ".git") {
		return "", false // a bare repository: no checkout to read
	}
	return filepath.Dir(common), true
}

func absUnder(base, p string) string {
	p = filepath.FromSlash(p)
	if !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	return filepath.Clean(p)
}
