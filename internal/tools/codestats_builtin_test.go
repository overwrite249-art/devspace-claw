package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuiltinCodeStatsCountsPerLanguage(t *testing.T) {
	root := t.TempDir()
	write := func(rel, text string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("main.go", "package main\n\nfunc main() {}\n")
	write("lib/util.go", "package lib\n")
	write("web/app.ts", "let x = 1\n\n\nexport {}\n")
	write("vendor/dep.go", "package dep\n")
	write("node_modules/x/index.js", "skip()\n")
	write(".hidden/secret.go", "package secret\n")
	write("notes.unknown", "not counted\n")

	report, err := builtinCodeStats(context.Background(), root, ".", []string{"vendor/*"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Go                       2         4         3         1",
		"TypeScript               1         4         2         2",
		"Total                    3         8         5         3",
		"tokei is not installed",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}
	if strings.Contains(report, "JavaScript") {
		t.Errorf("node_modules was counted:\n%s", report)
	}

	everything, err := builtinCodeStats(context.Background(), root, ".", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(everything, "Go                       4") {
		t.Errorf("includeIgnored should count the hidden folder and vendor:\n%s", everything)
	}
	// In a repository git says what counts: an ignored folder does not.
	if err := exec.Command("git", "-C", root, "init", "-q").Run(); err != nil {
		t.Skipf("git is not available: %v", err)
	}
	write(".gitignore", "gen/\n")
	write("gen/out.go", "package gen\n")
	tracked, err := builtinCodeStats(context.Background(), root, ".", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tracked, "Go                       4") {
		t.Errorf("git should list main, util, vendor and .hidden but not gen:\n%s", tracked)
	}
	if empty, _ := builtinCodeStats(context.Background(), filepath.Join(root, "lib"), "lib", []string{"*.go"}, false); !strings.Contains(empty, "No countable source files under lib") {
		t.Errorf("everything excluded: %s", empty)
	}
}
