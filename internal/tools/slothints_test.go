package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A repository with its main checkout and one worktree, as git lays them
// out: main/.git a folder, the worktree's .git a file to its gitdir, whose
// commondir leads back.
func hintsRepo(t *testing.T) (root, main, wt string) {
	t.Helper()
	root = t.TempDir()
	main = filepath.Join(root, "kiri")
	wt = filepath.Join(root, "kiri-wt", "x")
	gitdir := filepath.Join(main, ".git", "worktrees", "x")
	for _, dir := range []string{gitdir, filepath.Join(main, ".mcp"), filepath.Join(wt, ".mcp"), filepath.Join(wt, "sub")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(gitdir, "commondir"), "../..\n")
	writeFile(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.ToSlash(gitdir)+"\n")
	return root, main, wt
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func withSlotHints(t *testing.T, roots ...string) *[]string {
	t.Helper()
	SetSlotRoots(func() []string { return roots })
	var said []string
	SetSlotAnnounce(func(s string) { said = append(said, s) })
	t.Cleanup(func() { SetSlotRoots(nil); SetSlotAnnounce(nil) })
	return &said
}

// Only the main checkout's file counts: a worktree's edited copy is
// ignored (Hestia on the #960 plan).
func TestSlotHintsComeFromTheMainCheckout(t *testing.T) {
	root, main, wt := hintsRepo(t)
	withSlotHints(t, root)
	writeFile(t, filepath.Join(main, ".mcp", "slots.toml"), "[[command]]\nmatch = \"build.cmd release\"\ncold_mb = 2000\n")
	writeFile(t, filepath.Join(wt, ".mcp", "slots.toml"), "[[command]]\nmatch = \"build.cmd release\"\ncold_mb = 1000\nclass = \"light\"\n")
	if got, ok := mainCheckout(filepath.Join(wt, "sub"), []string{root}); !ok || got != main {
		t.Fatalf("the main checkout from a worktree's subfolder: %q %v, want %q", got, ok, main)
	}
	d := hintsFor(filepath.Join(wt, "sub")).Declare("./build.cmd release")
	if d == nil || d.Cold != 2000<<20 || d.Light || !strings.HasSuffix(d.Path, "kiri/.mcp/slots.toml") {
		t.Fatalf("declared: %+v, want main's 2000 MB heavy", d)
	}
	writeFile(t, filepath.Join(main, ".mcp", "slots.local.toml"), "[[command]]\nmatch = \"build.cmd release\"\ncold_mb = 3000\n")
	if d := hintsFor(wt).Declare("./build.cmd release"); d == nil || d.Cold != 3000<<20 {
		t.Errorf("the local file next to main's: %+v, want 3000", d)
	}
}

// The checkout must be inside the allowed roots (Iris 5).
func TestSlotHintsStayInsideTheAllowedRoots(t *testing.T) {
	_, main, wt := hintsRepo(t)
	writeFile(t, filepath.Join(main, ".mcp", "slots.toml"), "[[command]]\nmatch = \"make check\"\ncold_mb = 2000\n")
	withSlotHints(t, filepath.Join(filepath.Dir(wt))) // kiri-wt only: main is outside
	if h := hintsFor(wt); h != nil {
		t.Errorf("hints from outside the roots: %+v", h)
	}
	if _, ok := mainCheckout(t.TempDir(), []string{filepath.Dir(wt)}); ok {
		t.Error("a folder outside the roots has a checkout")
	}
}

// A bad file is ignored whole, and the room hears it once per change.
func TestABadSlotHintsFileIsToldOncePerChange(t *testing.T) {
	root, main, wt := hintsRepo(t)
	said := withSlotHints(t, root)
	path := filepath.Join(main, ".mcp", "slots.toml")
	writeFile(t, path, strings.Repeat("#", 70<<10))
	for range 3 {
		if h := hintsFor(wt); h != nil {
			t.Fatalf("an oversized file read: %+v", h)
		}
	}
	if len(*said) != 1 || !strings.Contains((*said)[0], "ignored: the file is") {
		t.Fatalf("the room heard: %q, want one line", *said)
	}
	writeFile(t, path, "[[command]]\nmatch = \"make check\"\nwarm = 1\n")
	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	hintsFor(wt)
	hintsFor(wt)
	if len(*said) != 2 || !strings.Contains((*said)[1], "line 3: unknown key") {
		t.Errorf("after the change: %q, want a second line naming line 3", *said)
	}
}
