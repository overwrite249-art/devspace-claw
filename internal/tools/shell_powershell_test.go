package tools

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestPowerShellPrintsFormattedObjects runs the wrapper in a real Windows
// PowerShell: a command whose answer is an object formatted as a table (pwd's
// PathInfo) printed nothing, because the exit after the script block came
// before the table was written; the exit code of a native command still
// comes through (TODO #51).
func TestPowerShellPrintsFormattedObjects(t *testing.T) {
	ps, err := exec.LookPath("powershell.exe")
	if err != nil {
		t.Skip("no powershell.exe here")
	}
	dir := t.TempDir()
	run := func(command string) (string, int) {
		t.Helper()
		cmd := exec.Command(ps, powerShellArgs(command)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return string(out), exit.ExitCode()
		}
		if err != nil {
			t.Fatalf("run %q: %v", command, err)
		}
		return string(out), 0
	}
	if out, code := run("pwd"); code != 0 || !strings.Contains(out, filepath.Base(dir)) {
		t.Errorf("pwd printed %q (exit %d), want the folder", out, code)
	}
	if out, code := run("cmd /c exit 3"); code != 3 {
		t.Errorf("cmd /c exit 3 exited %d (%q), want 3", code, out)
	}
	if out, _ := run("'one'; Get-Item ."); !strings.Contains(out, "one") || !strings.Contains(out, filepath.Base(dir)) {
		t.Errorf("a string then an object printed %q", out)
	}
}
