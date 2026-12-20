package tools

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

// A seed's target is copied into a new worktree (TODO #154) by this server's
// own binary (mcp-coder copy-tree <src> <dst>), started as the caller's job
// with the paths as arguments: no shell reads them, so a $ or a backtick in
// a folder name is only a character (Apollo F21, TODO #172).

// CopyTreeSubcommand is the hidden command that copies a tree.
const CopyTreeSubcommand = "copy-tree"

// StartCopyTree starts the copy of the folder src to dst as owner's
// background job; its id.
func StartCopyTree(owner, src, dst string, timeout int) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	j, err := backgroundJobs.startWith(commandEnv(), owner, filepath.Dir(dst), CopyTreeSubcommand, exe,
		[]string{CopyTreeSubcommand, src, dst}, "copy-tree "+src+" "+dst, normalizeJobTimeout(timeout))
	if err != nil {
		return "", err
	}
	return j.id, nil
}

// CopyTreeMain is the copy-tree command: it copies args[0] to args[1] and
// says how much; the exit code is 0 when everything was copied.
func CopyTreeMain(args []string, out io.Writer) int {
	if len(args) != 2 {
		_, _ = fmt.Fprintln(out, "usage: mcp-coder copy-tree <from> <to>")
		return 2
	}
	files, bytes, err := CopyTree(args[0], args[1])
	_, _ = fmt.Fprintf(out, "copied %d files, %.1f GB\n", files, float64(bytes)/(1<<30))
	if err != nil {
		_, _ = fmt.Fprintln(out, err)
		return 1
	}
	return 0
}

// CopyTree copies the folder src to dst, which must not exist: each file's
// content and modification time (so cargo still sees a source newer than its
// output as changed), several files at once; links are left out, and hard
// links become copies. The files and bytes copied, and the first error.
func CopyTree(src, dst string) (files int, bytes int64, err error) {
	if _, err := os.Lstat(dst); err == nil {
		return 0, 0, fmt.Errorf("%s exists", dst)
	}
	type job struct{ from, to string }
	work := make(chan job, 256)
	var (
		mu    sync.Mutex
		first error
		wg    sync.WaitGroup
	)
	fail := func(err error) {
		mu.Lock()
		if first == nil {
			first = err
		}
		mu.Unlock()
	}
	for range max(2, min(8, runtime.NumCPU())) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range work {
				n, err := copyFile(j.from, j.to)
				mu.Lock()
				if err == nil {
					files++
					bytes += n
				}
				mu.Unlock()
				if err != nil {
					fail(err)
				}
			}
		}()
	}
	walkErr := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		to := filepath.Join(dst, rel)
		switch {
		case d.IsDir() && cmakeBuild(path, d):
			return filepath.SkipDir
		case d.IsDir():
			return os.MkdirAll(to, 0o755)
		case d.Type().IsRegular():
			work <- job{path, to}
		}
		return nil
	})
	close(work)
	wg.Wait()
	return files, bytes, errors.Join(walkErr, first)
}

// cmakeBuild is a build script's CMake folder (out/build holding a
// CMakeCache.txt, as opusic-sys leaves): it names the folder it was made
// in, and cmake refuses it anywhere else, so a copy leaves it out and the
// build script makes it again (Dionysus F22, TODO #175).
func cmakeBuild(path string, d fs.DirEntry) bool {
	if d.Name() != "build" || filepath.Base(filepath.Dir(path)) != "out" {
		return false
	}
	_, err := os.Stat(filepath.Join(path, "CMakeCache.txt"))
	return err == nil
}

func copyFile(from, to string) (int64, error) {
	in, err := os.Open(from)
	if err != nil {
		return 0, err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil {
		return 0, err
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm()|0o200)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(out, in)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return n, err
	}
	return n, os.Chtimes(to, info.ModTime(), info.ModTime())
}

// CommandEnv is the environment a command the server runs gets: its own,
// without the secrets (#65), for git too (Apollo F21, TODO #172).
func CommandEnv() []string { return commandEnv() }
