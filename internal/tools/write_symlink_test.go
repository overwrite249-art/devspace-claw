//go:build !windows

package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// symlinkFixture makes root/real.txt and root/link.txt -> real.txt.
func symlinkFixture(t *testing.T) (root string) {
	t.Helper()
	root = t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "real.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.txt", filepath.Join(root, "link.txt")); err != nil {
		t.Fatal(err)
	}
	return root
}

func assertStillALink(t *testing.T, path, wantTarget string) {
	t.Helper()
	target, err := os.Readlink(path)
	if err != nil {
		t.Fatalf("%s is no longer a symlink: %v", filepath.Base(path), err)
	}
	if target != wantTarget {
		t.Errorf("%s points at %q, want %q", filepath.Base(path), target, wantTarget)
	}
}

// TestWriteAndEditGoThroughASymlink: the atomic rename replaced the link with
// a plain file, leaving the file it pointed at unchanged.
func TestWriteAndEditGoThroughASymlink(t *testing.T) {
	t.Run("write", func(t *testing.T) {
		root := symlinkFixture(t)
		runWrite(t, root, WriteInput{Path: "link.txt", Content: "two\n"})
		assertStillALink(t, filepath.Join(root, "link.txt"), "real.txt")
		if got := readFixture(t, filepath.Join(root, "real.txt")); got != "two\n" {
			t.Errorf("real.txt holds %q, want the write", got)
		}
	})
	t.Run("edit", func(t *testing.T) {
		root := symlinkFixture(t)
		runEdit(t, root, EditInput{Path: "link.txt", Edits: []EditBlock{{OldText: "one", NewText: "uno"}}})
		assertStillALink(t, filepath.Join(root, "link.txt"), "real.txt")
		if got := readFixture(t, filepath.Join(root, "real.txt")); got != "uno\n" {
			t.Errorf("real.txt holds %q, want the edit", got)
		}
	})
	t.Run("write through a dangling link", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Symlink("sub/new.txt", filepath.Join(root, "dl")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
			t.Fatal(err)
		}
		runWrite(t, root, WriteInput{Path: "dl", Content: "fresh\n"})
		assertStillALink(t, filepath.Join(root, "dl"), "sub/new.txt")
		if got := readFixture(t, filepath.Join(root, "sub", "new.txt")); got != "fresh\n" {
			t.Errorf("sub/new.txt holds %q", got)
		}
	})
	t.Run("a link out of the root is refused", func(t *testing.T) {
		outside := filepath.Join(t.TempDir(), "outside.txt")
		if err := os.WriteFile(outside, []byte("keep\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		root := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, "out")); err != nil {
			t.Fatal(err)
		}
		result, _, err := WriteFile(context.Background(), nil, WriteInput{Path: "out", Content: "x"}, root)
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError {
			t.Error("a write through a link out of the root was accepted")
		}
		assertStillALink(t, filepath.Join(root, "out"), outside)
		if got := readFixture(t, outside); got != "keep\n" {
			t.Errorf("the outside file changed: %q", got)
		}
	})
}

// TestEditThroughALinkBehindALinkedFolder: a relative link target is resolved
// from the link's physical folder, as the kernel does, not from the folder as
// written (pnpm/yarn workspaces: node_modules/@acme/pkg -> ../../packages/pkg).
func TestEditThroughALinkBehindALinkedFolder(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"packages/pkg", "node_modules/@acme"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(dir)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("../../packages/pkg", filepath.Join(root, "node_modules", "@acme", "pkg")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../README.md", filepath.Join(root, "packages", "pkg", "README.md")); err != nil {
		t.Fatal(err)
	}

	runEdit(t, root, EditInput{Path: "node_modules/@acme/pkg/README.md", Edits: []EditBlock{{OldText: "a", NewText: "b"}}})

	if got := readFixture(t, filepath.Join(root, "README.md")); got != "b\n" {
		t.Errorf("README.md holds %q, want the edit", got)
	}
	if _, err := os.Lstat(filepath.Join(root, "node_modules", "README.md")); err == nil {
		t.Error("the edit made a stray node_modules/README.md")
	}
	assertStillALink(t, filepath.Join(root, "packages", "pkg", "README.md"), "../../README.md")
}

// TestWriteThroughALinkInARootReachedByASymlink: resolving a link's folder
// gives the physical path, which must still count as inside a root that is
// itself configured through a symlink.
func TestWriteThroughALinkInARootReachedByASymlink(t *testing.T) {
	real := symlinkFixture(t)
	root := filepath.Join(t.TempDir(), "root")
	if err := os.Symlink(real, root); err != nil {
		t.Fatal(err)
	}
	runWrite(t, root, WriteInput{Path: "link.txt", Content: "two\n"})
	assertStillALink(t, filepath.Join(real, "link.txt"), "real.txt")
	if got := readFixture(t, filepath.Join(real, "real.txt")); got != "two\n" {
		t.Errorf("real.txt holds %q, want the write", got)
	}
}
