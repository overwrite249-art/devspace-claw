package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsPathSyntax(t *testing.T) {
	bad := []string{
		"con", "CON.txt", "src/nul", "aux.tar.gz", "LPT1", "com9.log",
		"file.txt:stream", "a|b", "q?.txt", "star*", "<x>", "quote\".txt",
		"trail.", "trail ", "dir./file", "ctl\x01char",
	}
	for _, p := range bad {
		if err := checkWindowsPath(p); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
	good := []string{
		"src/main.go", "C:\\Users\\me\\proj\\a.txt", "c:/x/y", "../up", "./a//b", "~/notes.md",
		"console.log", "nullable.go", "communicate.txt", "café/日本語.txt", ".gitignore", "a b/c d.txt", "COM10", "file..name",
	}
	for _, p := range good {
		if err := checkWindowsPath(p); err != nil {
			t.Errorf("%q rejected: %v", p, err)
		}
	}
}

func TestEntryPathNeedsAName(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"", "  ", ".", "./", "sub/.."} {
		if _, err := resolveEntryPath(root, p); err == nil {
			t.Errorf("%q accepted as an entry path", p)
		}
	}
	got, err := resolveEntryPath(root, "a/b.txt")
	if err != nil || !strings.HasSuffix(filepath.ToSlash(got), "a/b.txt") {
		t.Errorf("resolveEntryPath = %q, %v", got, err)
	}
	if err := checkPathSyntax("a\x00b"); err == nil {
		t.Error("NUL byte accepted")
	}
}

func TestWriteRefusesTheWorkspaceRoot(t *testing.T) {
	root := t.TempDir()
	res, _, _ := WriteFile(t.Context(), nil, WriteInput{Path: "", Content: "x"}, root)
	if !res.IsError {
		t.Fatal("write with an empty path succeeded")
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("stray files left behind: %v", entries)
	}
}
