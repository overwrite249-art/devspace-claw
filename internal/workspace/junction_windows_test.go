//go:build windows

package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// junction makes link a directory junction to target (mklink /J needs no
// admin rights, so anything that writes in a root can plant one).
func junction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Skipf("mklink /J: %v %s", err, out)
	}
	// rmdir removes the link alone, never what it points to.
	t.Cleanup(func() { _ = exec.Command("cmd", "/c", "rmdir", link).Run() })
}

// TestAJunctionDoesNotLeaveTheRoot: since Go 1.23 EvalSymlinks does not
// resolve a junction (a mount point) and Lstat calls it irregular, not a
// link, so root\j\hosts read the file j points to, outside the root
// (TODO #65). A junction to a folder inside the root still works.
func TestAJunctionDoesNotLeaveTheRoot(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(t.TempDir(), "gone")
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	junction(t, filepath.Join(root, "out"), outside)
	junction(t, filepath.Join(root, "in"), filepath.Join(root, "sub"))
	junction(t, filepath.Join(root, "dangling"), gone)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	roots := []string{root}
	for _, tc := range []struct {
		path string
		ok   bool
	}{
		{"out/secret.txt", false}, // an existing file outside
		{"out/new.txt", false},    // a write to a missing file outside
		{"out", false},            // the junction itself, listed with ls
		{"dangling/new.txt", false},
		{"in/new.txt", true},
		{"sub/new.txt", true},
	} {
		_, err := ResolvePath(tc.path, root, roots)
		if (err == nil) != tc.ok {
			t.Errorf("ResolvePath(%q) error = %v, want allowed %v", tc.path, err, tc.ok)
		}
	}
	// A walk (grep, glob, code_stats) does not go through a junction either.
	_ = WalkWorkspace(root, func(path string, _ os.FileInfo) error {
		if filepath.Base(path) == "secret.txt" {
			t.Errorf("the walk went through the junction to %s", path)
		}
		return nil
	})
}
