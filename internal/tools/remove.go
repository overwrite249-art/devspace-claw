package tools

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// RemoveInput represents the input for the remove tool.
type RemoveInput struct {
	WorkspaceID string `json:"workspaceId"`
	Path        string `json:"path" jsonschema:"File or directory to delete, relative to the workspace root."`
	Recursive   bool   `json:"recursive,omitempty" jsonschema:"Delete a directory with everything in it (needed when it is not empty)."`
	DryRun      bool   `json:"dryRun,omitempty" jsonschema:"List what would be deleted, deleting nothing."`
}

// RemoveOutput represents the output for the remove tool.
type RemoveOutput struct {
	Path        string `json:"path" jsonschema:"Path that was deleted, relative to the workspace root."`
	Status      string `json:"status" jsonschema:"removed when the delete happened, dry_run when it was only reported."`
	Files       int    `json:"files" jsonschema:"Number of files deleted."`
	Directories int    `json:"directories" jsonschema:"Number of directories deleted."`
	Bytes       int64  `json:"bytes" jsonschema:"Total size of the deleted files in bytes."`
	Cleared     int    `json:"cleared,omitempty" jsonschema:"How many entries were read-only and had to be made writable before they could be deleted."`
	Attempts    int    `json:"attempts,omitempty" jsonschema:"How many delete attempts it took."`
	Result      string `json:"-"`
}

// removalTally counts what a delete would touch, so the caller learns the size
// of the change before or after it happens.
type removalTally struct {
	files       int
	directories int
	bytes       int64
	gitRepo     string
}

// samePath reports whether two paths name the same location.
func samePath(a, b string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// tallyRemoval measures a target without following symlinks. A link is counted
// as the single entry it is, never as the tree it points at.
func tallyRemoval(absPath string, info fs.FileInfo) removalTally {
	if !info.IsDir() {
		return removalTally{files: 1, bytes: info.Size()}
	}

	tally := removalTally{}
	_ = filepath.WalkDir(absPath, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil // an unreadable entry still gets deleted; do not fail the count
		}
		if entry.IsDir() {
			tally.directories++
			if entry.Name() == ".git" && tally.gitRepo == "" {
				tally.gitRepo = path
			}
			return nil
		}
		tally.files++
		if fileInfo, statErr := entry.Info(); statErr == nil {
			tally.bytes += fileInfo.Size()
		}
		return nil
	})
	return tally
}

const (
	// removalAttempts bounds the retries inside a single call. Waiting longer
	// than this belongs to the caller, which is told to wait and try again
	// rather than being made to hold a request open.
	removalAttempts = 3

	removalRetryPause = 200 * time.Millisecond
)

// removalOutcome records how much work a delete needed, so the result can say
// what actually happened instead of just claiming success.
type removalOutcome struct {
	cleared  int
	attempts int
	err      error
}

// forceRemove deletes a target, handling the two reasons that deleting an
// ordinary directory fails.
//
// The first is read-only files. git writes its object and pack files read-only,
// so os.RemoveAll over any checkout stops partway with "Access is denied" on
// Windows; build caches and node_modules do the same. Clearing the attribute
// and trying again is all that is needed, and there is no good reason to make
// every caller discover that on its own and fall back to the shell.
//
// The second is a handle another process still holds: an editor, a virus
// scanner, or one of this server's own background jobs whose working directory
// sits inside the tree. That either clears in milliseconds or does not clear at
// all, so it gets a few short retries here and honest retry guidance after.
func forceRemove(absPath string, recursive bool) removalOutcome {
	remove := os.Remove
	if recursive {
		remove = os.RemoveAll
	}

	outcome := removalOutcome{attempts: 1}
	if outcome.err = remove(absPath); outcome.err == nil {
		return outcome
	}

	outcome.cleared = clearReadOnlyTree(absPath)
	for outcome.attempts < removalAttempts {
		outcome.attempts++
		if outcome.err = remove(absPath); outcome.err == nil {
			return outcome
		}
		if _, statErr := os.Lstat(absPath); os.IsNotExist(statErr) {
			// Gone is gone, whoever managed it.
			outcome.err = nil
			return outcome
		}
		time.Sleep(removalRetryPause * time.Duration(outcome.attempts))
	}
	return outcome
}

// clearReadOnlyTree makes a target and everything under it writable, counting
// the entries that actually needed it.
func clearReadOnlyTree(absPath string) int {
	cleared := 0
	_ = filepath.WalkDir(absPath, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if info, infoErr := entry.Info(); infoErr == nil && info.Mode().Perm()&0o200 == 0 {
			cleared++
		}
		ensureWritable(path)
		return nil
	})
	return cleared
}

// dirEntrySample lists the first few names in a directory. Refusing a delete is
// far more useful with "holding 3 entries (src/, go.mod, README.md)" than with
// a bare count, because the count alone does not say whether the caller is
// about to delete the right thing.
func dirEntrySample(absPath string, limit int) ([]string, int, error) {
	entries, err := os.ReadDir(absPath)
	if err != nil {
		return nil, 0, err
	}
	names := make([]string, 0, limit+1)
	for _, entry := range entries {
		if len(names) == limit {
			names = append(names, fmt.Sprintf("and %d more", len(entries)-limit))
			break
		}
		name := entry.Name()
		if entry.IsDir() {
			name += "/"
		}
		names = append(names, name)
	}
	return names, len(entries), nil
}

// removalBusy reports whether a failure is the kind that often clears by
// itself, which decides whether the caller is told to wait and retry.
func removalBusy(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	for _, marker := range []string{
		"being used by another process",
		"sharing violation",
		"access is denied",
		"resource busy",
		"device or resource busy",
		"text file busy",
		"directory not empty",
		"permission denied",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// removalFailure explains a delete that did not finish, including what is left
// and who is likely holding it.
func removalFailure(display, absPath string, outcome removalOutcome) error {
	var message strings.Builder
	fmt.Fprintf(&message, "cannot delete %s after %d attempt(s): %v", display, outcome.attempts, outcome.err)
	if outcome.cleared > 0 {
		fmt.Fprintf(&message, "\n%d read-only entries were made writable first, so the read-only attribute is not what is stopping this.", outcome.cleared)
	}
	if names, remaining, readErr := dirEntrySample(absPath, 4); readErr == nil && remaining > 0 {
		fmt.Fprintf(&message, "\n%d entries are still there, for example: %s", remaining, strings.Join(names, ", "))
	}
	if removalBusy(outcome.err) {
		message.WriteString("\nSomething is holding one of these paths open. A background job whose working directory is inside this tree is a common cause: job_status without a jobId shows what is running and job_kill stops one.")
		return withRetryGuidance(fmt.Errorf("%s", message.String()))
	}
	return fmt.Errorf("%s", message.String())
}

// RemovePath deletes a file or directory inside the workspace.
//
// Without this, deleting anything meant reaching for the shell, which every
// other file operation is documented to avoid.
func RemovePath(ctx context.Context, req *mcp.CallToolRequest, input RemoveInput, wsRoot string) (*mcp.CallToolResult, RemoveOutput, error) {
	fail := func(err error) (*mcp.CallToolResult, RemoveOutput, error) {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, RemoveOutput{}, nil
	}

	requested := strings.TrimSpace(input.Path)
	if requested == "" {
		return fail(fmt.Errorf("path must not be empty"))
	}
	// A directory named with a trailing separator, "build/" or "build\\", is
	// the same directory. Accepting both spellings removes one way for an
	// entirely reasonable call to come back as "path does not exist".
	if trimmed := strings.TrimRight(requested, `/\`); trimmed != "" {
		requested = trimmed
	}

	absPath, pathErr := resolveWorkspacePath(wsRoot, requested)
	if pathErr != nil {
		return fail(pathErr)
	}
	if samePath(absPath, wsRoot) {
		return fail(fmt.Errorf("refusing to delete the workspace root %s", wsRoot))
	}
	if inGitMetadata(absPath) {
		return fail(fmt.Errorf("refusing to delete %s; it is git metadata (.git), and deleting it, or anything inside it, damages the repository and its history", requested))
	}

	// A delete walks a whole tree, so the path is held for the duration. Another
	// agent writing into that tree while this one removes it leaves a half
	// deleted directory and an error neither of them can explain. A dry run
	// changes nothing, so it never queues behind anybody.
	if !input.DryRun {
		release, lockErr := lockPath(ctx, absPath, CallerName(ctx), defaultLockWait)
		if lockErr != nil {
			return fail(lockErr)
		}
		defer release()
	}

	info, err := os.Lstat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return fail(fmt.Errorf("path does not exist: %s", requested))
		}
		return fail(fmt.Errorf("cannot inspect %s: %v", requested, err))
	}

	isDir := info.IsDir()
	if isDir {
		// Deleting a folder that holds the server's own config or state would
		// take them along, so it is refused, dry run included.
		protected, protErr := newProtectedWalk(absPath)
		if protErr != nil {
			return fail(protErr)
		}
		if !protected.empty() {
			return fail(fmt.Errorf("refusing to delete %s: it holds the server's own files (%s), which the file tools never change; delete what you need inside it instead",
				requested, strings.Join(protected.list(), ", ")))
		}
		names, entries, readErr := dirEntrySample(absPath, 4)
		if readErr != nil {
			// A directory that cannot even be listed is a permission problem,
			// and saying that is more useful than falling through to a delete
			// that will fail for a reason nobody can act on.
			return fail(fmt.Errorf("cannot list %s to see what is inside it: %v", requested, readErr))
		}
		if entries > 0 && !input.Recursive {
			return fail(fmt.Errorf("%s is a directory holding %d entries (%s); pass recursive true to delete it and everything inside",
				requested, entries, strings.Join(names, ", ")))
		}
	}

	tally := tallyRemoval(absPath, info)
	display := formatRemovePath(absPath, wsRoot)

	var summary strings.Builder
	verb := "Deleted"
	status := "removed"
	if input.DryRun {
		verb = "Would delete"
		status = "dry_run"
	}

	if isDir {
		fmt.Fprintf(&summary, "%s directory %s: %d file(s), %d directory(ies), %s",
			verb, display, tally.files, tally.directories, formatSize(tally.bytes))
	} else {
		fmt.Fprintf(&summary, "%s %s (%s)", verb, display, formatSize(tally.bytes))
	}
	if tally.gitRepo != "" {
		fmt.Fprintf(&summary, "\nnote: this includes the git repository at %s",
			formatRemovePath(filepath.Dir(tally.gitRepo), wsRoot))
	}

	if input.DryRun {
		summary.WriteString("\nNothing was deleted. Call again without dryRun to delete it.")
		text := summary.String()
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: text}},
		}, RemoveOutput{
			Path:        display,
			Status:      status,
			Files:       tally.files,
			Directories: tally.directories,
			Bytes:       tally.bytes,
			Result:      text,
		}, nil
	}

	outcome := forceRemove(absPath, isDir && input.Recursive)
	if outcome.err != nil {
		return fail(removalFailure(display, absPath, outcome))
	}
	if outcome.cleared > 0 {
		fmt.Fprintf(&summary, "\nnote: %d entries were read-only and were made writable to delete them", outcome.cleared)
	}

	// Journalled so that recent_changes can account for a path that has since
	// vanished, which is otherwise the hardest kind of change to explain.
	removalDetail := "file"
	if isDir {
		removalDetail = fmt.Sprintf("directory with %d file(s), %d directory(ies)", tally.files, tally.directories)
	}
	if note := otherWriter(ctx, wsRoot, display); note != "" {
		summary.WriteString("\n" + note)
	}
	recordChange(ctx, ChangeRemove, wsRoot, display, tally.bytes, removalDetail)

	text := summary.String()
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}, RemoveOutput{
		Path:        display,
		Status:      status,
		Files:       tally.files,
		Directories: tally.directories,
		Bytes:       tally.bytes,
		Cleared:     outcome.cleared,
		Attempts:    outcome.attempts,
		Result:      text,
	}, nil
}

// formatRemovePath renders a path relative to the workspace root when it sits
// inside it, so messages stay readable.
func formatRemovePath(absPath, wsRoot string) string {
	rel, err := filepath.Rel(wsRoot, absPath)
	if err != nil || strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(absPath)
	}
	return filepath.ToSlash(rel)
}

// ensureWritable clears a read-only bit that would otherwise make a replace or
// a delete fail. On Windows this is the difference between "Access is denied"
// and the operation the caller asked for: git marks its own object files
// read-only, and so do plenty of build tools.
func ensureWritable(path string) {
	info, err := os.Lstat(path)
	if err != nil {
		return
	}
	mode := info.Mode()
	if mode&os.ModeSymlink != 0 {
		return
	}
	if mode.Perm()&0o200 == 0 {
		_ = os.Chmod(path, mode.Perm()|0o200)
	}
}
