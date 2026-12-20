package tools

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The seed's target is copied by the server's own copy-tree, no shell: a
// folder name with $ or $(...) is only characters, and each file keeps its
// content and modification time (Apollo F21, TODO #172).
func TestCopyTreeCopiesWithoutAShell(t *testing.T) {
	src := filepath.Join(t.TempDir(), "seed $HOME", "target")
	deep := filepath.Join(src, "debug", "deps $(echo x)")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	built := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	for _, name := range []string{filepath.Join(src, "CACHEDIR.TAG"), filepath.Join(deep, "libx.rlib")} {
		if err := os.WriteFile(name, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(name, built, built); err != nil {
			t.Fatal(err)
		}
	}
	dst := filepath.Join(t.TempDir(), "new $PWD", "target")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := CopyTreeMain([]string{src, dst}, &out); code != 0 {
		t.Fatalf("copy-tree: exit %d: %s", code, out.String())
	}
	copied := filepath.Join(dst, "debug", "deps $(echo x)", "libx.rlib")
	data, err := os.ReadFile(copied)
	info, statErr := os.Stat(copied)
	if err != nil || statErr != nil || string(data) != filepath.Join(deep, "libx.rlib") || !info.ModTime().Equal(built) {
		t.Errorf("the copy: %q %v %v %v", data, err, statErr, info)
	}
	if code := CopyTreeMain([]string{src, dst}, &out); code != 1 {
		t.Errorf("a copy onto an existing folder: exit %d", code)
	}
}

// A build script's CMake folder names where it was made, and cmake refuses
// it elsewhere: the copy leaves every out/build with a CMakeCache.txt out
// (Dionysus F22, TODO #175).
func TestCopyTreeLeavesCMakeCachesOut(t *testing.T) {
	src := filepath.Join(t.TempDir(), "target")
	files := []string{
		filepath.Join(src, "debug", "build", "opusic-sys", "5ecf", "out", "build", "CMakeCache.txt"),
		filepath.Join(src, "debug", "build", "opusic-sys", "5ecf", "out", "build", "lib.o"),
		filepath.Join(src, "release", "build", "foo", "out", "build", "CMakeCache.txt"),
		filepath.Join(src, "debug", "build", "opusic-sys", "5ecf", "out", "libopus.a"),
		filepath.Join(src, "debug", "build", "bar", "out", "build", "kept.txt"), // no cache: kept
	}
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dst := filepath.Join(t.TempDir(), "target")
	if _, _, err := CopyTree(src, dst); err != nil {
		t.Fatal(err)
	}
	for i, f := range files {
		rel, _ := filepath.Rel(src, f)
		_, err := os.Stat(filepath.Join(dst, rel))
		if want := i >= 3; (err == nil) != want {
			t.Errorf("%s: copied %v, want %v", rel, err == nil, want)
		}
	}
}
