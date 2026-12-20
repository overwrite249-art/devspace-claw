//go:build !windows

package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGrepDoesNotFollowSymlinkedFiles: ripgrep does not follow symlinks, and
// the native walk must not either; following one read a file outside the
// workspace roots.
func TestGrepDoesNotFollowSymlinkedFiles(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("needle outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("needle inside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ResetEngines)

	for _, engines := range []string{"off", ""} {
		t.Setenv("MCP_CODER_ENGINES", engines)
		ResetEngines()
		if engines == "" && !Engine(EngineRipgrep).Available {
			continue
		}
		_, out, err := GrepFiles(context.Background(), nil, GrepInput{Pattern: "needle"}, root)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.Result, "outside") || out.Matches != 1 {
			t.Errorf("engines=%q read through the symlink (%d matches):\n%s", engines, out.Matches, out.Result)
		}
	}
}
