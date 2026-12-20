package tools

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"mcp_coder/internal/workspace"
)

// checkMoveEnds refuses a move whose two ends overlap, before overwrite gets
// to remove the target: a target that is the source, holds it or lies inside
// it would delete the very thing being moved. It also refuses to carry off or
// overwrite a folder holding the server's own files. caseOnly reports a
// rename that only changes the spelling of one entry on a case-insensitive
// filesystem, which is allowed.
func checkMoveEnds(sourceAbs, targetAbs string, input MoveInput) (caseOnly bool, err error) {
	sourceInfo, err := os.Lstat(sourceAbs)
	if err != nil {
		return false, fmt.Errorf("failed to stat source: %w", err)
	}
	source, target := entryPhysical(sourceAbs), entryPhysical(targetAbs)
	for _, end := range []struct{ abs, display string }{{sourceAbs, input.SourcePath}, {targetAbs, input.TargetPath}} {
		if inGitMetadata(end.abs) {
			return false, fmt.Errorf("refusing to move %s to %s: %s is git metadata (.git), and moving things in or out of it breaks the repository",
				input.SourcePath, input.TargetPath, end.display)
		}
	}

	targetInfo, targetErr := os.Lstat(targetAbs)
	if targetErr == nil && os.SameFile(sourceInfo, targetInfo) {
		if source != target && strings.EqualFold(source, target) {
			return true, nil
		}
		return false, fmt.Errorf("%s and %s are the same file; nothing to move", input.SourcePath, input.TargetPath)
	}
	switch {
	case workspace.IsPathInsideRoot(source, target):
		return false, fmt.Errorf("target %s holds the source %s; overwriting it would delete what is being moved",
			input.TargetPath, input.SourcePath)
	case workspace.IsPathInsideRoot(target, source):
		return false, fmt.Errorf("cannot move %s into itself (%s)", input.SourcePath, input.TargetPath)
	}

	if sourceInfo.IsDir() {
		if err := refuseHoldingProtected(sourceAbs, input.SourcePath, "move"); err != nil {
			return false, err
		}
	}
	if targetErr == nil && targetInfo.IsDir() && input.Overwrite {
		if err := refuseHoldingProtected(targetAbs, input.TargetPath, "overwrite"); err != nil {
			return false, err
		}
	}
	return false, nil
}

// inGitMetadata reports whether path is a .git entry or lies inside one,
// under its own name or, through symlinked parent folders, physically. Case
// is folded where the filesystem folds it, so .GIT is caught there.
func inGitMetadata(path string) bool {
	return hasGitElement(path) || hasGitElement(entryPhysical(path))
}

func hasGitElement(path string) bool {
	fold := runtime.GOOS == "windows" || runtime.GOOS == "darwin"
	for _, part := range strings.Split(filepath.ToSlash(filepath.Clean(path)), "/") {
		if part == ".git" || (fold && strings.EqualFold(part, ".git")) {
			return true
		}
	}
	return false
}

// refuseHoldingProtected is the error for a folder that holds the server's own
// files, or nil.
func refuseHoldingProtected(abs, display, verb string) error {
	protected, err := newProtectedWalk(abs)
	if err != nil {
		return err
	}
	if !protected.empty() {
		return fmt.Errorf("refusing to %s %s: it holds the server's own files (%s), which the file tools never change",
			verb, display, strings.Join(protected.list(), ", "))
	}
	return nil
}

// entryPhysical resolves the symlinks in a path's parent folders, not in its
// last element, which is what a rename or a remove acts on. Folders that do
// not exist yet are kept as written.
func entryPhysical(path string) string {
	path = filepath.Clean(path)
	dir, rest := filepath.Dir(path), filepath.Base(path)
	for {
		resolved, err := filepath.EvalSymlinks(dir)
		if err == nil {
			return filepath.Join(resolved, rest)
		}
		parent := filepath.Dir(dir)
		if !errors.Is(err, os.ErrNotExist) || parent == dir {
			return path
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}
