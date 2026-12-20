package tools

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func perOS(windows, unix string) string {
	if runtime.GOOS == "windows" {
		return windows
	}
	return unix
}

func runBash(t *testing.T, command string, timeout int) (*mcp.CallToolResult, BashOutput) {
	t.Helper()

	result, out, err := RunBash(context.Background(), nil, BashInput{
		Command: command,
		Timeout: timeout,
	}, t.TempDir())
	if err != nil {
		t.Fatalf("RunBash returned a transport error: %v", err)
	}
	return result, out
}

func resultText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()

	if result == nil || len(result.Content) == 0 {
		t.Fatal("expected the result to carry content")
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected text content, got %T", result.Content[0])
	}
	return text.Text
}

// TestRunBashReportsTheRealExitCode covers PowerShell flattening every native
// failure to 1, which hid what the command actually returned.
func TestRunBashReportsTheRealExitCode(t *testing.T) {
	_, out := runBash(t, perOS("cmd /c exit 3", "exit 3"), 30)

	if !strings.Contains(out.Result, "[exit code: 3]") {
		t.Fatalf("expected the real exit code 3, got:\n%s", out.Result)
	}
}

// TestRunBashKeepsASuccessfulPipelineSuccessful covers a pipeline whose reader
// closes the pipe early, which was reported as a failure even though the
// command had done its job.
func TestRunBashKeepsASuccessfulPipelineSuccessful(t *testing.T) {
	result, out := runBash(t, perOS(
		"cmd /c echo hello | Select-Object -First 1",
		"printf 'hello\\nworld\\n' | head -1",
	), 30)

	if !strings.Contains(out.Result, "hello") {
		t.Fatalf("expected the pipeline output, got:\n%s", out.Result)
	}
	if strings.Contains(out.Result, "[exit code:") {
		t.Fatalf("a successful pipeline should not report a failure, got:\n%s", out.Result)
	}
	if result.IsError {
		t.Fatal("a successful pipeline should not be an error result")
	}
}

// TestRunBashTimesOutInsteadOfHanging covers a command that keeps running.
// The call used to block until the process was killed by hand, because the
// shell was killed but its children kept the output pipe open.
//
// The timeout is generous because the shell has to start, print, and still be
// running when the timer fires; a tight budget makes the test measure shell
// startup rather than the timeout.
func TestRunBashTimesOutInsteadOfHanging(t *testing.T) {
	started := time.Now()
	result, out := runBash(t, perOS(
		"[Console]::Out.WriteLine('started'); [Console]::Out.Flush(); Start-Sleep -Seconds 60",
		"echo started; sleep 60",
	), 5)
	elapsed := time.Since(started)

	if elapsed > 30*time.Second {
		t.Fatalf("the call should return shortly after the timeout, took %s", elapsed)
	}
	if !result.IsError {
		t.Fatal("a timeout should be reported as an error")
	}
	if !strings.Contains(out.Result, "timed out after 5s") {
		t.Fatalf("expected a timeout message, got:\n%s", out.Result)
	}
	if !strings.Contains(out.Result, "started") {
		t.Fatalf("expected the output printed before the timeout, got:\n%s", out.Result)
	}
	if resultText(t, result) != out.Result {
		t.Fatal("the text content and the structured output should agree")
	}
}

// Sizes in the structured answer only when the output was cut: otherwise
// they repeat the text's length on every call.
func TestRunBashReportsSizesOnlyWhenOutputWasCut(t *testing.T) {
	_, out, err := RunBash(context.Background(), nil, BashInput{Command: "echo short", Timeout: 30}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out.OutputBytes != 0 || out.OutputLimit != 0 || out.OutputTruncated {
		t.Errorf("a short answer carries sizes: %+v", out)
	}
}

func TestRunBashBoundsVerboseForegroundOutput(t *testing.T) {
	command := perOS(
		"[Console]::Out.Write('BEGIN-' + ('x' * 10000) + '-END')",
		"i=0; printf 'BEGIN-'; while [ \"$i\" -lt 10000 ]; do printf x; i=$((i + 1)); done; printf '%s' '-END'",
	)
	result, out, err := RunBash(context.Background(), nil, BashInput{
		Command:        command,
		Timeout:        30,
		MaxOutputBytes: 1024,
	}, t.TempDir())
	if err != nil {
		t.Fatalf("RunBash returned a transport error: %v", err)
	}

	if !out.OutputTruncated {
		t.Fatal("expected verbose foreground output to be truncated")
	}
	if out.OutputLimit != 1024 {
		t.Fatalf("outputLimit = %d, want 1024", out.OutputLimit)
	}
	if out.OutputBytes < 10010 {
		t.Fatalf("outputBytes = %d, want at least 10010", out.OutputBytes)
	}
	if out.OmittedBytes != out.OutputBytes-int64(out.OutputLimit) {
		t.Fatalf("omittedBytes = %d, want %d", out.OmittedBytes, out.OutputBytes-int64(out.OutputLimit))
	}
	if !strings.Contains(out.Result, "BEGIN-") || !strings.Contains(out.Result, "-END") {
		t.Fatalf("expected both ends of the command output, got:\n%s", out.Result)
	}
	if !strings.Contains(out.Result, "omitted from the middle") {
		t.Fatalf("expected an explicit truncation marker, got:\n%s", out.Result)
	}
	if len(out.Result) > 2048 {
		t.Fatalf("bounded result unexpectedly grew to %d bytes", len(out.Result))
	}
	if resultText(t, result) != out.Result {
		t.Fatal("the text content and the structured output should agree")
	}
}

func TestSafeBufferBoundsMemoryAndPreservesBothEnds(t *testing.T) {
	buf := newSafeBuffer(12)
	input := "HEAD" + strings.Repeat("m", 1000) + "TAILTAIL"
	if written, err := buf.Write([]byte(input)); err != nil || written != len(input) {
		t.Fatalf("Write() = (%d, %v), want (%d, nil)", written, err, len(input))
	}

	output := buf.snapshot()
	if !output.truncated {
		t.Fatal("expected the capture to be truncated")
	}
	if output.totalBytes != int64(len(input)) {
		t.Fatalf("totalBytes = %d, want %d", output.totalBytes, len(input))
	}
	if output.omittedBytes != int64(len(input)-12) {
		t.Fatalf("omittedBytes = %d, want %d", output.omittedBytes, len(input)-12)
	}
	if len(buf.head)+len(buf.tail) != 12 {
		t.Fatalf("buffer retained %d bytes, want exactly 12", len(buf.head)+len(buf.tail))
	}
	if !strings.HasPrefix(output.text, "HEAD") || !strings.HasSuffix(output.text, "TAILTAIL") {
		t.Fatalf("expected preserved head and tail, got %q", output.text)
	}
}

func TestNormalizeCommandOutputLimitAppliesTheDocumentedDefaultAndCap(t *testing.T) {
	cases := []struct {
		requested int
		want      int
	}{
		{requested: 0, want: 32 * 1024},
		{requested: -5, want: 32 * 1024},
		{requested: 1024, want: 1024},
		{requested: 500 * 1024, want: 128 * 1024},
	}

	for _, tc := range cases {
		if got := normalizeCommandOutputLimit(tc.requested); got != tc.want {
			t.Errorf("normalizeCommandOutputLimit(%d) = %d, want %d", tc.requested, got, tc.want)
		}
	}
}

func TestNormalizeTimeoutAppliesTheDocumentedDefaultAndCap(t *testing.T) {
	cases := []struct {
		requested int
		want      int
	}{
		{requested: 0, want: 30},
		{requested: -5, want: 30},
		{requested: 7, want: 7},
		{requested: 5000, want: 300},
	}

	for _, tc := range cases {
		if got := normalizeTimeout(tc.requested); got != tc.want {
			t.Errorf("normalizeTimeout(%d) = %d, want %d", tc.requested, got, tc.want)
		}
	}
}

func TestWrapPowerShellCommandLeavesAnEmptyCommandAlone(t *testing.T) {
	if got := wrapPowerShellCommand("   "); got != "   " {
		t.Fatalf("an empty command should be passed through, got %q", got)
	}
}

func TestWrapPowerShellCommandReturnsTheLastNativeExitCode(t *testing.T) {
	wrapped := wrapPowerShellCommand("git status")

	if !strings.Contains(wrapped, "$host.SetShouldExit($LASTEXITCODE)") {
		t.Fatalf("the wrapper should end by exiting with the real code, got:\n%s", wrapped)
	}
	if !strings.Contains(wrapped, "git status") {
		t.Fatalf("the wrapper should keep the command intact, got:\n%s", wrapped)
	}
}
