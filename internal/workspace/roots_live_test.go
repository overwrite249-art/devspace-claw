package workspace

import (
	"path/filepath"
	"strings"
	"testing"

	"mcp_coder/internal/config"
)

func TestSetRootsChangesWhatCanBeOpened(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{a}
	r := NewRegistry(cfg)
	opened, err := r.OpenWorkspace(a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.OpenWorkspace(b); err == nil {
		t.Fatal("a folder outside the roots was opened")
	}

	kept, err := r.SetRoots([]string{b, b + "/", " ", a})
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 2 || filepath.ToSlash(kept[0]) != filepath.ToSlash(b) {
		t.Fatalf("kept %v, want b then a once each", kept)
	}
	if _, err := r.OpenWorkspace(b); err != nil {
		t.Fatalf("a new root could not be opened: %v", err)
	}

	if _, err := r.SetRoots([]string{b}); err != nil {
		t.Fatal(err)
	}
	ws, err := r.GetWorkspace(opened.Workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.ToSlash(ws.Root) == filepath.ToSlash(a) || !strings.Contains(ws.Notice, "removed from the allowed roots") {
		t.Errorf("a workspace under a removed root still answered: %+v", ws)
	}
	if roots := r.AllowedRoots(); len(roots) != 1 || filepath.ToSlash(roots[0]) != filepath.ToSlash(b) {
		t.Errorf("AllowedRoots = %v", roots)
	}

	for _, bad := range [][]string{nil, {"  "}, {filepath.Join(a, "missing")}} {
		if _, err := r.SetRoots(bad); err == nil {
			t.Errorf("SetRoots(%q) was accepted", bad)
		}
	}
	if roots := r.AllowedRoots(); len(roots) != 1 {
		t.Errorf("a refused change still changed the roots: %v", roots)
	}
}

// TestSetRootsKeepsAMissingRootItAlreadyHad pins D#1255: one configured root
// that went missing (an unplugged drive, a deleted clone) made every later
// roots change fail, adding and removing alike, and the config watcher refused
// the file with only a log line. Only a root being added must exist.
func TestSetRootsKeepsAMissingRootItAlreadyHad(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	gone := filepath.Join(t.TempDir(), "unplugged")
	r := newTestRegistry(a, gone)

	kept, err := r.SetRoots([]string{a, gone, b})
	if err != nil {
		t.Fatalf("adding %s beside a missing root: %v", b, err)
	}
	if len(kept) != 3 {
		t.Errorf("kept %v, want all three", kept)
	}
	if _, err := r.SetRoots([]string{gone, b}); err != nil {
		t.Errorf("removing %s beside a missing root: %v", a, err)
	}
	if _, err := r.SetRoots([]string{gone, b, filepath.Join(t.TempDir(), "typo")}); err == nil {
		t.Error("a new root that does not exist was accepted")
	}
	if _, err := r.SetRoots([]string{gone}); err == nil {
		t.Error("only a missing root was accepted: no workspace could be opened")
	}
}
