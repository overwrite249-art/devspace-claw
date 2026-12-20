package main

import (
	"path/filepath"
	"strings"
	"testing"

	"mcp_coder/internal/config"
)

func TestRootsCommandAddsAndRemoves(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MCP_CODER_CONFIG_DIR", dir)
	one, two := filepath.ToSlash(t.TempDir()), filepath.ToSlash(t.TempDir())

	var out strings.Builder
	if code := runRoots([]string{"add", one}, &out, &out); code != 0 {
		t.Fatalf("add: %d\n%s", code, out.String())
	}
	if code := runRoots([]string{"add", two}, &out, &out); code != 0 {
		t.Fatalf("add: %d\n%s", code, out.String())
	}
	if code := runRoots([]string{"add", filepath.Join(two, "missing")}, &out, &out); code == 0 {
		t.Error("a missing folder was added")
	}
	stored, _ := config.StoredRoots(dir)
	if strings.Join(stored, ",") != one+","+two {
		t.Fatalf("stored = %v", stored)
	}
	if code := runRoots([]string{"remove", one}, &out, &out); code != 0 {
		t.Fatalf("remove: %d\n%s", code, out.String())
	}
	if code := runRoots([]string{"remove", "/not/there"}, &out, &out); code != 1 {
		t.Errorf("removing an unknown root gave %d", code)
	}
	if code := runRoots([]string{"remove", two}, &out, &out); code == 0 {
		t.Error("the last root was removed")
	}
	out.Reset()
	if code := runRoots(nil, &out, &out); code != 0 || !strings.Contains(out.String(), two) || strings.Contains(out.String(), one) {
		t.Errorf("list: %d\n%s", code, out.String())
	}
}

// TestRootsCommandWorksBesideAMissingRoot pins D#1255 for the CLI: with one
// saved root gone, roots add and roots remove of the others failed.
func TestRootsCommandWorksBesideAMissingRoot(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MCP_CODER_CONFIG_DIR", dir)
	gone := filepath.ToSlash(filepath.Join(t.TempDir(), "unplugged"))
	one, two := filepath.ToSlash(t.TempDir()), filepath.ToSlash(t.TempDir())
	if err := config.SaveRoots(dir, []string{gone, one}); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	if code := runRoots([]string{"add", two}, &out, &out); code != 0 {
		t.Fatalf("add beside a missing root: %d\n%s", code, out.String())
	}
	if code := runRoots([]string{"remove", one}, &out, &out); code != 0 {
		t.Fatalf("remove beside a missing root: %d\n%s", code, out.String())
	}
	if stored, _ := config.StoredRoots(dir); strings.Join(stored, ",") != gone+","+two {
		t.Errorf("stored = %v, want the missing root kept and %s", stored, two)
	}
}
