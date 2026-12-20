package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

func makeDirectorySymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("directory symlinks are unavailable on this platform: %v", err)
	}
}

func TestResolvePathRejectsLexicalTraversal(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "project")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := ResolvePath(filepath.Join("..", "outside.txt"), root, []string{root}); err == nil {
		t.Fatal("a path containing .. escaped the allowed root")
	}
}

func TestResolvePathRejectsExistingAndMissingTargetsThroughOutsideSymlink(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "project")
	outside := filepath.Join(parent, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	makeDirectorySymlink(t, outside, filepath.Join(root, "escape"))

	for _, requested := range []string{
		filepath.Join("escape", "secret.txt"),
		filepath.Join("escape", "new", "future.txt"),
	} {
		if _, err := ResolvePath(requested, root, []string{root}); err == nil {
			t.Errorf("ResolvePath(%q) followed an outside-pointing symlink", requested)
		}
		if _, err := AssertAllowedPath(filepath.Join(root, requested), []string{root}); err == nil {
			t.Errorf("AssertAllowedPath(%q) followed an outside-pointing symlink", requested)
		}
	}
}

// A link whose target is missing is followed as well. Read as a missing file
// inside the root, it let a write create its target outside: a cloned
// repository's dangling link aimed at ~/.ssh/authorized_keys, say.
func TestResolvePathRejectsADanglingSymlinkThatPointsOutside(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "project")
	outside := filepath.Join(parent, "outside")
	for _, dir := range []string{root, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	makeDirectorySymlink(t, filepath.Join(outside, "planted.txt"), filepath.Join(root, "dangling"))
	makeDirectorySymlink(t, filepath.Join(outside, "new"), filepath.Join(root, "dangling-dir"))
	makeDirectorySymlink(t, filepath.Join("..", "outside", "rel.txt"), filepath.Join(root, "relative"))
	makeDirectorySymlink(t, filepath.Join(root, "dangling"), filepath.Join(root, "chain"))
	for _, requested := range []string{
		"dangling",
		filepath.Join("dangling-dir", "x.txt"),
		"relative",
		"chain",
	} {
		if _, err := ResolvePath(requested, root, []string{root}); err == nil {
			t.Errorf("ResolvePath(%q) followed a dangling link out of the root", requested)
		}
		if _, err := AssertAllowedPath(filepath.Join(root, requested), []string{root}); err == nil {
			t.Errorf("AssertAllowedPath(%q) followed a dangling link out of the root", requested)
		}
	}
	// A relative target is read from the link's folder on disk: here root/v,
	// reached through the linked root/s/t/u, so "../../evil.txt" is outside,
	// though root/s/t/u/../../evil.txt as written is not (Dionysus).
	if err := os.MkdirAll(filepath.Join(root, "v"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "s", "t"), 0o755); err != nil {
		t.Fatal(err)
	}
	makeDirectorySymlink(t, filepath.Join("..", "..", "v"), filepath.Join(root, "s", "t", "u"))
	makeDirectorySymlink(t, filepath.Join("..", "..", "evil.txt"), filepath.Join(root, "v", "dlink"))
	through := filepath.Join("s", "t", "u", "dlink")
	if _, err := ResolvePath(through, root, []string{root}); err == nil {
		t.Errorf("ResolvePath(%q) followed a relative link out through a linked folder", through)
	}
	// One whose missing target is inside still resolves.
	makeDirectorySymlink(t, filepath.Join(root, "later.txt"), filepath.Join(root, "inside"))
	if _, err := ResolvePath("inside", root, []string{root}); err != nil {
		t.Errorf("a dangling link inside the root was refused: %v", err)
	}
	// A loop of links is refused, not followed forever.
	makeDirectorySymlink(t, filepath.Join(root, "loop-b"), filepath.Join(root, "loop-a"))
	makeDirectorySymlink(t, filepath.Join(root, "loop-a"), filepath.Join(root, "loop-b"))
	if _, err := ResolvePath("loop-a", root, []string{root}); err == nil {
		t.Error("a loop of links resolved")
	}
}

func TestResolveWorkingDirectoryDoesNotHideARejectedPath(t *testing.T) {
	root := t.TempDir()
	registry := newTestRegistry(root)
	ws := &Workspace{Root: root}

	resolved, err := registry.ResolveWorkingDirectory(ws, "..")
	if err == nil {
		t.Fatalf("outside working directory silently fell back to %q", resolved)
	}
	if resolved != "" {
		t.Fatalf("rejected working directory returned %q", resolved)
	}
}

func TestResolvePathAllowsSymlinkThatStaysInsideRoot(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	makeDirectorySymlink(t, realDir, filepath.Join(root, "alias"))

	requested := filepath.Join("alias", "future.txt")
	resolved, err := ResolvePath(requested, root, []string{root})
	if err != nil {
		t.Fatalf("an in-root symlink was rejected: %v", err)
	}
	if resolved != filepath.Join(root, requested) {
		t.Fatalf("resolved path = %q, want lexical path %q", resolved, filepath.Join(root, requested))
	}
}
