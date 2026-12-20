//go:build !windows

package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestCodeStatsRunsNothingTheRepositoryNames: git ls-files in a copied tree
// must not run its core.fsmonitor command or its hooks, the same guard the
// workspace's own git runs have (4e9d3c9).
func TestCodeStatsRunsNothingTheRepositoryNames(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", "a.go")
	git("commit", "-q", "-m", "first")
	marker := filepath.Join(t.TempDir(), "ran")
	git("config", "core.fsmonitor", "touch "+marker+"-fsmonitor")
	if err := os.WriteFile(filepath.Join(root, ".git", "hooks", "post-index-change"), []byte("#!/bin/sh\ntouch "+marker+"-hook\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := builtinCodeStats(context.Background(), root, ".", nil, false); err != nil {
		t.Fatal(err)
	}
	for _, ran := range []string{marker + "-fsmonitor", marker + "-hook"} {
		if _, err := os.Stat(ran); err == nil {
			t.Errorf("git ran what the repository names: %s", filepath.Base(ran))
		}
	}
}
