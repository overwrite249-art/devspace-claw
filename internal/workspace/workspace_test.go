package workspace

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"mcp_coder/internal/config"
)

func newTestRegistry(roots ...string) *Registry {
	return NewRegistry(&config.Config{AllowedRoots: roots})
}

// TestGetWorkspaceRecoversFromAStaleID covers a client reconnecting with an
// identifier this process never issued. The call should keep working instead
// of telling the caller to reopen the workspace by hand.
func TestGetWorkspaceRecoversFromAStaleID(t *testing.T) {
	root := t.TempDir()
	registry := newTestRegistry(root)

	ws, err := registry.GetWorkspace("ws_00000000-0000-0000-0000-000000000000")
	if err != nil {
		t.Fatalf("a stale workspaceId should recover, got: %v", err)
	}
	if ws.Root != filepath.Clean(root) {
		t.Fatalf("recovered root is %s, want %s", ws.Root, filepath.Clean(root))
	}
	if ws.Notice == "" {
		t.Fatal("recovery should tell the caller that the root changed")
	}
	if !strings.Contains(ws.Notice, ws.Root) {
		t.Fatalf("the notice should name the new root:\n%s", ws.Notice)
	}
}

func TestGetWorkspaceKeepsAKnownID(t *testing.T) {
	root := t.TempDir()
	registry := newTestRegistry(root)

	opened, err := registry.OpenWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}

	ws, err := registry.GetWorkspace(opened.Workspace.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ws.ID != opened.Workspace.ID {
		t.Fatalf("got workspace %s, want %s", ws.ID, opened.Workspace.ID)
	}
	if ws.Notice != "" {
		t.Fatalf("a healthy workspace should not carry a notice: %s", ws.Notice)
	}
}

// After a restart an identifier reopens its own folder, a configured root or
// not, and an agent's identifier never moves to another folder: with several
// agents on one server, the latest folder may be someone else's worktree.
func TestIdentifiersSurviveARestart(t *testing.T) {
	root := t.TempDir()
	mineDir, theirsDir := filepath.Join(root, "wt", "mine"), filepath.Join(root, "wt", "theirs")
	for _, dir := range []string{mineDir, theirsDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{AllowedRoots: []string{root}, StateDir: t.TempDir()}
	first := NewRegistry(cfg)
	mine, err := first.OpenWorkspace(mineDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.OpenWorkspace(theirsDir); err != nil {
		t.Fatal(err)
	}

	restarted := NewRegistry(cfg)
	if _, err := restarted.OpenWorkspace(theirsDir); err != nil { // the latest again
		t.Fatal(err)
	}
	ws, err := restarted.GetWorkspace(WithAgentTag(mine.Workspace.ID, "1a2b3c4d"))
	if err != nil || ws.Root != mine.Workspace.Root || ws.Notice != "" {
		t.Fatalf("after the restart: %+v, %v; want %s", ws, err, mine.Workspace.Root)
	}
	if _, err := restarted.GetWorkspace(WithAgentTag("ws_00000000-0000-0000-0000-000000000000", "1a2b3c4d")); err == nil || !strings.Contains(err.Error(), "nothing was done") {
		t.Errorf("an agent's unknown id was not refused: %v", err)
	}
	if ws, err := restarted.GetWorkspace("ws_stale"); err != nil || ws.Notice == "" {
		t.Errorf("a plain unknown id should still recover with a notice: %+v, %v", ws, err)
	}
}

// An agent's tag on a workspace id names the agent, not another workspace.
func TestAnAgentTagLeavesTheWorkspaceAlone(t *testing.T) {
	root := t.TempDir()
	registry := newTestRegistry(root)
	opened, err := registry.OpenWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}
	tagged := WithAgentTag(opened.Workspace.ID, "1a2b3c4d")
	if base, tag := SplitAgentTag(tagged); base != opened.Workspace.ID || tag != "1a2b3c4d" {
		t.Fatalf("SplitAgentTag(%q) = %q, %q", tagged, base, tag)
	}
	ws, err := registry.GetWorkspace(tagged)
	if err != nil || ws.ID != opened.Workspace.ID || ws.Notice != "" {
		t.Fatalf("GetWorkspace(%q) = %+v, %v", tagged, ws, err)
	}
	for _, id := range []string{"latest", "ws_x", "trailing.", ".leading"} {
		if base, tag := SplitAgentTag(id); base != id || tag != "" {
			t.Errorf("SplitAgentTag(%q) = %q, %q: there is no tag", id, base, tag)
		}
	}
	if WithAgentTag("ws_x", "") != "ws_x" {
		t.Error("an empty tag changed the id")
	}
}

// TestRecoveryLeavesTheCachedWorkspaceClean checks that the one-off notice is
// not stored, so it cannot repeat on every later call.
func TestRecoveryLeavesTheCachedWorkspaceClean(t *testing.T) {
	root := t.TempDir()
	registry := newTestRegistry(root)

	recovered, err := registry.GetWorkspace("ws_stale")
	if err != nil {
		t.Fatal(err)
	}

	again, err := registry.GetWorkspace(recovered.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again.Notice != "" {
		t.Fatalf("the notice should be delivered once, got it again: %s", again.Notice)
	}
}

// TestStaleIDFallsBackToTheLatestOpenWorkspace covers the in-memory registry:
// an unknown id lands on the workspace used most recently, not on a new one.
func TestStaleIDFallsBackToTheLatestOpenWorkspace(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	registry := newTestRegistry(first, second)

	a, err := registry.OpenWorkspace(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := registry.OpenWorkspace(second)
	if err != nil {
		t.Fatal(err)
	}

	// Using the first workspace again makes it the latest.
	if _, err := registry.GetWorkspace(a.Workspace.ID); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"latest", "ws_stale"} {
		ws, err := registry.GetWorkspace(id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if ws.ID != a.Workspace.ID {
			t.Errorf("%s resolved to %s, want the most recently used %s (not %s)", id, ws.ID, a.Workspace.ID, b.Workspace.ID)
		}
	}
}

func TestIsPathInsideRootAcceptsTheRootItself(t *testing.T) {
	root := filepath.Join("srv", "app")

	if !IsPathInsideRoot(root, root) {
		t.Fatal("the root should count as inside itself")
	}
}

func TestIsPathInsideRootRejectsASiblingSharingAPrefix(t *testing.T) {
	root := filepath.Join("srv", "app")
	sibling := filepath.Join("srv", "application", "main.go")

	if IsPathInsideRoot(sibling, root) {
		t.Fatalf("%s is not inside %s", sibling, root)
	}
}

// TestIsPathInsideRootFollowsTheFilesystemCaseRules covers case folding that
// used to be applied everywhere, which made two distinct directories on a
// case sensitive filesystem look like one.
func TestIsPathInsideRootFollowsTheFilesystemCaseRules(t *testing.T) {
	root := filepath.Join("srv", "Docs")
	other := filepath.Join("srv", "docs", "file.txt")

	if got := IsPathInsideRoot(other, root); got != caseInsensitiveFS {
		t.Fatalf("IsPathInsideRoot(%q, %q) = %v on %s, want %v",
			other, root, got, runtime.GOOS, caseInsensitiveFS)
	}
}

// TestOpenWorkspaceDoesNotCreateAMissingFolder pins D#1252: a typo in
// open_workspace used to create the folder (and its parents) inside a root,
// and a remembered id reopened after a restart did the same for a folder that
// had since been deleted.
func TestOpenWorkspaceDoesNotCreateAMissingFolder(t *testing.T) {
	root := t.TempDir()
	registry := newTestRegistry(root)
	missing := filepath.Join(root, "typo", "deeper")

	if ctx, err := registry.OpenWorkspace(missing); err == nil {
		t.Errorf("OpenWorkspace(%s) opened %s, want an error", missing, ctx.Workspace.Root)
	} else if !strings.Contains(err.Error(), missing) {
		t.Errorf("the error should name the folder: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "typo")); !os.IsNotExist(err) {
		t.Errorf("OpenWorkspace created %s (stat: %v)", filepath.Join(root, "typo"), err)
	}
}

func TestAWorkspaceWhoseFolderWasDeletedIsNotRecreated(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	registry := NewRegistry(&config.Config{AllowedRoots: []string{root}, StateDir: state})
	opened, err := registry.OpenWorkspace(sub)
	if err != nil {
		t.Fatal(err)
	}
	id := opened.Workspace.ID
	if err := os.Remove(sub); err != nil {
		t.Fatal(err)
	}

	// The cached workspace, an agent's id, and the id after a restart.
	if ws, err := registry.GetWorkspace(WithAgentTag(id, "a1b2c3d4")); err == nil {
		t.Errorf("an agent's id for a deleted folder gave %s, want a refusal", ws.Root)
	} else if !strings.Contains(err.Error(), "no longer exists") {
		t.Errorf("the refusal should say the folder is gone: %v", err)
	}
	if ws, err := registry.GetWorkspace(id); err != nil || ws.Root == sub || ws.Notice == "" {
		t.Errorf("a plain id for a deleted folder = %+v, %v; want another workspace with a notice", ws, err)
	}
	restarted := NewRegistry(&config.Config{AllowedRoots: []string{root}, StateDir: state})
	if ws, err := restarted.GetWorkspace(id); err != nil || ws.Root == sub || !strings.Contains(ws.Notice, "no longer exists") {
		t.Errorf("after a restart = %+v, %v; want another workspace with a notice that the folder is gone", ws, err)
	}
	if _, err := restarted.GetWorkspace(WithAgentTag(id, "a1b2c3d4")); err == nil || !strings.Contains(err.Error(), "no longer exists") {
		t.Errorf("after a restart an agent's id = %v; want a refusal saying the folder is gone", err)
	}
	if _, err := os.Stat(sub); !os.IsNotExist(err) {
		t.Errorf("the deleted folder was created again (stat: %v)", err)
	}
}

// TestLatestIsPerCaller pins D#1364: "latest" was one id for the whole
// server, so with agents in a room an anonymous caller's "latest" (and the
// recovery of its stale ids) landed in whichever folder an agent touched last.
// Each caller now has its own: bare "latest" for callers without a key,
// "latest.<tag>" for an agent.
func TestLatestIsPerCaller(t *testing.T) {
	mine, theirs := t.TempDir(), t.TempDir()
	r := newTestRegistry(mine, theirs)
	openedTheirs, err := r.OpenWorkspace(theirs)
	if err != nil {
		t.Fatal(err)
	}
	openedMine, err := r.OpenWorkspace(mine)
	if err != nil {
		t.Fatal(err)
	}

	// An agent works in the other folder with its own id.
	agentID := WithAgentTag(openedTheirs.Workspace.ID, "a1b2c3d4")
	if _, err := r.GetWorkspace(agentID); err != nil {
		t.Fatal(err)
	}

	if ws, err := r.GetWorkspace("latest"); err != nil || ws.Root != openedMine.Workspace.Root {
		t.Errorf("bare latest = %v, %v; want the anonymous caller's own %s", ws, err, mine)
	}
	if ws, err := r.GetWorkspace("latest.a1b2c3d4"); err != nil || ws.Root != openedTheirs.Workspace.Root {
		t.Errorf("the agent's latest = %v, %v; want %s", ws, err, theirs)
	}
	// A stale anonymous id recovers into the anonymous caller's folder.
	if ws, err := r.GetWorkspace("ws_00000000-0000-0000-0000-000000000000"); err != nil || ws.Root != openedMine.Workspace.Root {
		t.Errorf("a stale id recovered into %v, %v; want %s", ws, err, mine)
	}
}

// TestAnAgentsLatestNeverFallsBackToTheDefaultRoot (Dionysus on D#1364): after
// a restart no agent has a latest, and "latest.<tag>" opened the first root
// without a word, so a write landed in a folder the agent never chose.
func TestAnAgentsLatestNeverFallsBackToTheDefaultRoot(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	r := newTestRegistry(first, second)

	if ws, err := r.GetWorkspace("latest.a1b2c3d4"); err == nil {
		t.Fatalf("latest.<tag> with nothing opened gave %s, want a refusal", ws.Root)
	} else if !strings.Contains(err.Error(), "open_workspace") {
		t.Errorf("the refusal should say to call open_workspace: %v", err)
	}
	// An agent may still ask for the default root by name.
	if ws, err := r.GetWorkspace("default.a1b2c3d4"); err != nil || ws.Root != filepath.Clean(first) {
		t.Errorf("default.<tag> = %v, %v; want the first root", ws, err)
	}
	// A caller without a key keeps the fallback, told where it landed.
	ws, err := newTestRegistry(first, second).GetWorkspace("latest")
	if err != nil || ws.Root != filepath.Clean(first) || !strings.Contains(ws.Notice, "default") {
		t.Errorf("bare latest with nothing open = %+v, %v; want the first root with a notice", ws, err)
	}
}
