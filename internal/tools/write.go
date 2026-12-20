package tools

import (
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// matchExistingLineEnding rewrites content to use the line ending the file on
// disk already uses, so rewriting one file in a CRLF worktree does not leave it
// as the only LF file in the tree. A file that does not exist yet, or one that
// already mixes both endings, is written exactly as the caller sent it.
func matchExistingLineEnding(path, content string) (string, bool) {
	existing, err := os.ReadFile(path)
	if err != nil {
		return content, false
	}
	current := string(existing)
	if hasMixedLineEndings(current) || detectLineEnding(current) != lineEndingCRLF {
		return content, false
	}
	return restoreLineEndings(normalizeNewlines(content), lineEndingCRLF), true
}

// writeFileAtomic writes data through a temporary file in the same directory
// and renames it into place, so a call that dies part way through leaves the
// previous file untouched instead of a half written one. It returns the size
// of the file as the filesystem reports it after the rename.
//
// The rename makes a new inode, so a file that already exists hands its mode,
// owner and group (as far as this process may set them) and its POSIX ACL to
// the replacement. A new file is created like any other this process creates:
// 0666 less the umask, or what the directory's default ACL gives.
func writeFileAtomic(path string, data []byte) (int64, error) {
	existing, statErr := os.Stat(path)
	prefix := "." + filepath.Base(path) + ".tmp-"
	var (
		temp *os.File
		err  error
	)
	if statErr == nil {
		// Private until it carries the old file's attributes.
		temp, err = os.CreateTemp(filepath.Dir(path), prefix+"*")
	} else {
		temp, err = createTempWithMode(filepath.Dir(path), prefix, 0o666)
	}
	if err != nil {
		return 0, fmt.Errorf("failed to create a temporary file next to %s: %w", filepath.Base(path), err)
	}
	tempName := temp.Name()

	written, err := writeAndSync(temp, data)
	if err != nil {
		_ = temp.Close()
		_ = os.Remove(tempName)
		return 0, err
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(tempName)
		return 0, fmt.Errorf("failed to close the temporary file: %w", err)
	}
	if written != int64(len(data)) {
		_ = os.Remove(tempName)
		return 0, fmt.Errorf("short write: %d of %d bytes reached disk", written, len(data))
	}

	if statErr == nil {
		if err := copyFileAttributes(path, tempName, existing); err != nil {
			_ = os.Remove(tempName)
			return 0, err
		}
	}
	if err := renameWithRetry(tempName, path); err != nil {
		_ = os.Remove(tempName)
		return 0, fmt.Errorf("failed to replace %s: %w", filepath.Base(path), err)
	}

	info, err := os.Stat(path)
	if err != nil {
		return 0, fmt.Errorf("wrote %s but could not verify it: %w", filepath.Base(path), err)
	}
	if info.Size() != int64(len(data)) {
		return info.Size(), fmt.Errorf(
			"verification failed: %s holds %d bytes but %d were written",
			filepath.Base(path), info.Size(), len(data))
	}
	return info.Size(), nil
}

// renameAttempts and renamePause bound how long a replace waits for another
// process to let go of the target.
const (
	renameAttempts = 12
	renamePause    = 15 * time.Millisecond
)

// renameWithRetry moves a finished temporary file over its target. On Windows
// a rename fails while anything else holds the target open without delete
// sharing: a concurrent read, a virus scanner, the search indexer. Those
// holds last milliseconds, so a short bounded retry turns a spurious failure
// into a success without ever blocking a call for long.
func renameWithRetry(from, to string) error {
	var err error
	for attempt := 0; attempt < renameAttempts; attempt++ {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		if errors.Is(err, os.ErrNotExist) {
			return err
		}
		time.Sleep(renamePause * time.Duration(attempt+1))
	}
	return err
}

// writeAndSync writes every byte and flushes them to disk, so the byte count
// that gets reported is one the filesystem has actually accepted.
func writeAndSync(file *os.File, data []byte) (int64, error) {
	written, err := file.Write(data)
	if err != nil {
		return int64(written), fmt.Errorf("failed to write the file: %w", err)
	}
	if err := file.Sync(); err != nil {
		return int64(written), fmt.Errorf("failed to flush the file to disk: %w", err)
	}
	return int64(written), nil
}

// maxLinkHops bounds a symlink chain, as the system bounds one.
const maxLinkHops = 40

// linkTarget follows the symlinks at path's last element and returns the file
// they name, which need not exist yet, checked like any requested path. A
// write or an edit lands there: renaming over the link would replace it with
// a plain file and leave the file it points at as it was. A path that is not
// a link comes back unchanged.
func linkTarget(wsRoot, path string) (string, error) {
	current := path
	for hops := 0; ; hops++ {
		info, err := os.Lstat(current)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			break
		}
		if hops == maxLinkHops {
			return "", fmt.Errorf("%s: too many levels of symlinks", path)
		}
		dest, err := os.Readlink(current)
		if err != nil {
			return "", fmt.Errorf("cannot read the symlink %s: %w", current, err)
		}
		if !filepath.IsAbs(dest) {
			// Relative to the link's physical folder, as the kernel reads
			// it: behind a symlinked folder the folder as written is
			// somewhere else.
			dir, err := filepath.EvalSymlinks(filepath.Dir(current))
			if err != nil {
				return "", fmt.Errorf("cannot resolve the folder of the symlink %s: %w", current, err)
			}
			dest = filepath.Join(dir, dest)
		}
		current = filepath.Clean(dest)
	}
	if current == path {
		return path, nil
	}
	return resolveWorkspacePath(wsRoot, underRootAsWritten(wsRoot, current))
}

// underRootAsWritten spells a physical path inside the workspace root through
// the root as configured, which may itself be reached through a symlink, so
// the containment check that compares spellings accepts it.
func underRootAsWritten(wsRoot, path string) string {
	physicalRoot, err := filepath.EvalSymlinks(wsRoot)
	if err != nil || physicalRoot == wsRoot {
		return path
	}
	rel, err := filepath.Rel(physicalRoot, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	return filepath.Join(wsRoot, rel)
}

// createTempWithMode is os.CreateTemp with a chosen mode, which the umask and
// a default ACL then narrow as they do for any new file.
func createTempWithMode(dir, prefix string, perm os.FileMode) (*os.File, error) {
	for range 100 {
		name := filepath.Join(dir, prefix+strconv.FormatUint(rand.Uint64(), 36))
		file, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, perm)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return file, err
	}
	return nil, fmt.Errorf("could not find an unused temporary name in %s", dir)
}

// copyFileAttributes gives the replacement the file's owner, group, ACL and
// mode. Owner and group are best effort, since only root may give a file away;
// the mode comes last because a chown clears the setuid and setgid bits.
func copyFileAttributes(from, to string, info os.FileInfo) error {
	copyOwnership(to, info)
	if err := copyACL(from, to); err != nil {
		return fmt.Errorf("failed to keep the file's ACL, nothing was written: %w", err)
	}
	mode := info.Mode() & (os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky)
	if err := os.Chmod(to, mode); err != nil {
		return fmt.Errorf("failed to set the file mode: %w", err)
	}
	return nil
}
