package tools

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"mcp_coder/internal/shells"
)

const (
	// defaultCommandTimeout is applied when the caller does not ask for one.
	defaultCommandTimeout = 30
	// maxCommandTimeout caps what a caller may ask for.
	maxCommandTimeout = 300
	// defaultCommandOutputBytes keeps an ordinary foreground result small enough
	// for clients that expose both text and structured MCP content.
	defaultCommandOutputBytes = 32 * 1024
	// maxCommandOutputBytes leaves room below the general tool-output ceiling
	// for truncation metadata, timeout notices, and exit status.
	maxCommandOutputBytes = 128 * 1024
	// exitGrace bounds the wait for a killed process tree to be reaped, so an
	// unkillable grandchild cannot hold the call open.
	exitGrace = 3 * time.Second
)

// commandResult describes a finished command, including any output captured
// before a timeout cut it short.
type commandResult struct {
	output          string
	outputBytes     int64
	omittedBytes    int64
	outputTruncated bool
	exitCode        int
	timedOut        bool
	startFailed     bool
	err             error
}

// capturedOutput is an atomic snapshot of a safeBuffer.
type capturedOutput struct {
	text         string
	totalBytes   int64
	omittedBytes int64
	truncated    bool
}

// safeBuffer bounds foreground output while it is being produced, rather than
// growing an unbounded bytes.Buffer and trimming only after the command exits.
// It keeps one third from the beginning and two thirds from the end because
// startup context matters, but final diagnostics usually matter more.
type safeBuffer struct {
	mu         sync.Mutex
	limit      int
	headLimit  int
	tailLimit  int
	head       []byte
	tail       []byte
	totalBytes int64
}

func newSafeBuffer(limit int) *safeBuffer {
	headLimit := limit / 3
	if limit > 0 && headLimit == 0 {
		headLimit = 1
	}
	tailLimit := limit - headLimit
	return &safeBuffer{
		limit:     limit,
		headLimit: headLimit,
		tailLimit: tailLimit,
		head:      make([]byte, 0, headLimit),
		tail:      make([]byte, 0, tailLimit),
	}
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	written := len(p)
	b.mu.Lock()
	defer b.mu.Unlock()

	b.totalBytes += int64(written)
	if remaining := b.headLimit - len(b.head); remaining > 0 {
		take := min(remaining, len(p))
		b.head = append(b.head, p[:take]...)
		p = p[take:]
	}
	b.appendTail(p)
	return written, nil
}

func (b *safeBuffer) appendTail(p []byte) {
	if len(p) == 0 || b.tailLimit == 0 {
		return
	}
	if len(p) >= b.tailLimit {
		b.tail = append(b.tail[:0], p[len(p)-b.tailLimit:]...)
		return
	}
	if overflow := len(b.tail) + len(p) - b.tailLimit; overflow > 0 {
		copy(b.tail, b.tail[overflow:])
		b.tail = b.tail[:len(b.tail)-overflow]
	}
	b.tail = append(b.tail, p...)
}

func (b *safeBuffer) snapshot() capturedOutput {
	b.mu.Lock()
	defer b.mu.Unlock()

	kept := make([]byte, 0, len(b.head)+len(b.tail))
	kept = append(kept, b.head...)
	kept = append(kept, b.tail...)
	if b.totalBytes <= int64(b.limit) {
		return capturedOutput{text: string(kept), totalBytes: b.totalBytes}
	}

	omitted := b.totalBytes - int64(len(kept))
	marker := fmt.Sprintf(
		"\n\n[... %d command-output bytes omitted from the middle; showing the first %d and last %d of %d bytes. Use filters, or run verbose commands with background set to true and stream them with job_status.]\n\n",
		omitted, len(b.head), len(b.tail), b.totalBytes,
	)
	return capturedOutput{
		text:         string(b.head) + marker + string(b.tail),
		totalBytes:   b.totalBytes,
		omittedBytes: omitted,
		truncated:    true,
	}
}

// runCommand runs a command and always returns, even when the command leaves
// a child process holding the output pipe.
//
// CombinedOutput could not do that. It waits for the pipe to close, and
// exec.CommandContext kills only the shell it started, so a dev server or any
// other grandchild kept the pipe open and the call hung until that process
// was killed by hand.
func runCommand(ctx context.Context, cwd, name string, args []string, timeoutSec, outputLimit int) commandResult {
	cmd := exec.Command(name, args...)
	cmd.Dir = cwd
	cmd.Env = commandEnv()
	configureProcessGroup(cmd)

	buf := newSafeBuffer(outputLimit)
	cmd.Stdout = buf
	cmd.Stderr = buf

	if err := startProcessTree(cmd); err != nil {
		return commandResult{exitCode: -1, startFailed: true, err: err}
	}

	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		releaseProcessTree(cmd)
		done <- err
	}()

	timer := time.NewTimer(time.Duration(timeoutSec) * time.Second)
	defer timer.Stop()

	select {
	case err := <-done:
		output := buf.snapshot()
		return commandResult{
			output: output.text, outputBytes: output.totalBytes,
			omittedBytes: output.omittedBytes, outputTruncated: output.truncated,
			exitCode: exitCodeOf(err), err: err,
		}
	case <-timer.C:
		killProcessTree(cmd)
		reap(done)
		output := buf.snapshot()
		return commandResult{
			output: output.text, outputBytes: output.totalBytes,
			omittedBytes: output.omittedBytes, outputTruncated: output.truncated,
			exitCode: -1, timedOut: true,
		}
	case <-ctx.Done():
		killProcessTree(cmd)
		reap(done)
		output := buf.snapshot()
		return commandResult{
			output: output.text, outputBytes: output.totalBytes,
			omittedBytes: output.omittedBytes, outputTruncated: output.truncated,
			exitCode: -1, err: ctx.Err(),
		}
	}
}

// reap waits briefly for a killed process to be collected.
func reap(done <-chan error) {
	select {
	case err := <-done:
		// The process was killed; how it died is no news.
		_ = err
	case <-time.After(exitGrace):
	}
}

// exitCodeOf reports the code the command actually exited with.
func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

// normalizeTimeout applies the documented default and cap.
func normalizeTimeout(requested int) int {
	if requested <= 0 {
		return defaultCommandTimeout
	}
	if requested > maxCommandTimeout {
		return maxCommandTimeout
	}
	return requested
}

// normalizeCommandOutputLimit applies the documented foreground-output budget.
func normalizeCommandOutputLimit(requested int) int {
	if requested <= 0 {
		return defaultCommandOutputBytes
	}
	if requested > maxCommandOutputBytes {
		return maxCommandOutputBytes
	}
	return requested
}

// timeoutReport explains the timeout and keeps whatever the command printed
// before it was stopped, which is usually the interesting part.
func timeoutReport(output string, timeoutSec int) string {
	report := fmt.Sprintf("Command timed out after %ds; its process tree was terminated.", timeoutSec)
	report += "\nIf it needs longer, run it again with background set to true and read it with job_status."
	if strings.TrimSpace(output) == "" {
		return report + "\n(no output before the timeout)"
	}
	return report + "\n\n" + truncateOutput(output)
}

// shellSelection is the shell the bash tool runs, resolved once from the
// configured preference.
//
// Resolution is deliberately forgiving: a preference naming a shell that is
// not installed falls back to the best detected shell rather than disabling
// the bash tool, and the reason is kept so startup output, the doctor command
// and the tool description can all report it.
type shellSelection struct {
	shell    shells.Shell
	fallback string
	err      error
}

var (
	selectionMu sync.Mutex
	selection   *shellSelection
)

// currentShell returns the resolved selection, resolving on first use so that
// a caller which never calls SetShell still gets a working shell.
func currentShell() shellSelection {
	selectionMu.Lock()
	defer selectionMu.Unlock()
	if selection == nil {
		resolved := computeSelection(configuredShell)
		selection = &resolved
	}
	return *selection
}

func setSelection(sel shellSelection) {
	selectionMu.Lock()
	defer selectionMu.Unlock()
	selection = &sel
}

func computeSelection(preference string) shellSelection {
	sh, err := shells.Resolve(preference)
	if err == nil {
		return shellSelection{shell: sh}
	}

	pref := strings.ToLower(strings.TrimSpace(preference))
	if pref == "" || pref == "auto" {
		return shellSelection{err: err}
	}

	auto, autoErr := shells.Resolve("auto")
	if autoErr != nil {
		return shellSelection{err: err}
	}
	return shellSelection{shell: auto, fallback: err.Error()}
}

// shellArgs hands the command to the chosen shell the way that shell expects.
func shellArgs(sh shells.Shell, command string) []string {
	switch sh.Kind {
	case shells.KindPowerShell:
		return powerShellArgs(command)
	case shells.KindCmd:
		return []string{"/C", command}
	default:
		return []string{"-c", command}
	}
}

// ShellStatus reports the shell the bash tool will use and, when the
// configured one could not be used, why.
func ShellStatus() (label string, fallback string, err error) {
	sel := currentShell()
	if sel.err != nil {
		return "", "", sel.err
	}
	return sel.shell.Label(), sel.fallback, nil
}

// ShellHint describes the chosen shell for the bash tool description, so the
// caller is told which syntax actually works instead of being told PowerShell
// unconditionally.
func ShellHint() string {
	sel := currentShell()
	if sel.err != nil {
		return "No supported shell was found on this machine, so this tool cannot run commands."
	}
	return shellHintFor(sel.shell)
}

// shellHintFor is ShellHint for one shell. PowerShell 7 (pwsh) chains with &&
// and ||; Windows PowerShell 5.1 does not; in both, 2>&1 is valid and merges
// the error stream into the output.
func shellHintFor(sh shells.Shell) string {
	switch sh.Kind {
	case shells.KindPowerShell:
		if sh.ID == "pwsh" {
			return fmt.Sprintf("Commands run in %s (%s), PowerShell 7: && and || chain commands, 2>&1 merges errors into the output, and $LASTEXITCODE is a program's exit code.", sh.ID, sh.Path)
		}
		return fmt.Sprintf("Commands run in %s (%s), Windows PowerShell: chain commands with ; (&& is an error there), 2>&1 merges errors into the output, and $LASTEXITCODE is a program's exit code.", sh.ID, sh.Path)
	case shells.KindCmd:
		return fmt.Sprintf("Commands run in %s (%s), where && chains commands and 2>&1 redirects.", sh.ID, sh.Path)
	default:
		// A pipeline reports its last command's status, so "check | tail && commit"
		// committed after a failed check once: say so where it bites.
		return fmt.Sprintf("Commands run in %s (%s), a POSIX shell where && and 2>&1 both work; a pipeline's status is its last command's, so start with set -o pipefail when an earlier failure matters.", sh.ID, sh.Path)
	}
}

// powerShellArgs builds the argument list for powershell.exe.
func powerShellArgs(command string) []string {
	return []string{"-NoProfile", "-NonInteractive", "-Command", wrapPowerShellCommand(command)}
}

// wrapPowerShellCommand makes PowerShell report the exit code of the last
// native command it ran.
//
// powershell.exe -Command flattens any native failure to 1, so a command that
// exited 3 was reported as 1, and the status it reports for a pipeline is the
// status of the last element, so a pipe closed early by Select-Object -First
// could turn a command that succeeded into a failure. Running the command in
// a script block and exiting with $LASTEXITCODE reports the real code in both
// cases.
//
// PowerShell errors that are not native command failures still surface as
// text rather than as an exit code, which is how -Command reports them too.
//
// The code is set with $host.SetShouldExit, not exit: exit ended the process
// while an object formatted as a table (pwd's PathInfo) was still waiting to
// be written, so pwd printed nothing (TODO #51). The script now ends on its
// own, the host writes what is left, then exits with that code. Piping the
// block to Out-Default would flush it too, but would also pass every native
// command's output through PowerShell's decoding.
func wrapPowerShellCommand(command string) string {
	if strings.TrimSpace(command) == "" {
		return command
	}
	return "$global:LASTEXITCODE = 0\n& {\n" + command + "\n}\n$host.SetShouldExit($LASTEXITCODE)"
}
