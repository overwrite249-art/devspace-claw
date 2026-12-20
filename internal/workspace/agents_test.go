package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"mcp_coder/internal/config"
)

func newAgentsRegistry(t *testing.T, root string) *Registry {
	t.Helper()

	return NewRegistry(&config.Config{
		AllowedRoots: []string{root},
	})
}

func writeAgentsFile(t *testing.T, dir, name, content string) string {
	t.Helper()

	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func agentsFilePaths(files []AgentsFile) []string {
	var out []string
	for _, f := range files {
		out = append(out, f.Path)
	}
	return out
}

func agentsEntryPaths(entries []AgentsFileEntry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e.Path)
	}
	return out
}

// TestLoadInitialAgentsFilesLoadsOneFileOnce covers a case insensitive
// filesystem answering to both AGENTS.md and AGENTS.MD, which read and listed
// the same file twice.
func TestLoadInitialAgentsFilesLoadsOneFileOnce(t *testing.T) {
	root := t.TempDir()
	writeAgentsFile(t, root, "AGENTS.md", "instructions")

	files := newAgentsRegistry(t, root).loadInitialAgentsFiles(root)

	if len(files) != 1 {
		t.Fatalf("expected one instruction file, got %d: %v", len(files), agentsFilePaths(files))
	}
	if files[0].Content != "instructions" {
		t.Fatalf("unexpected content: %q", files[0].Content)
	}
}

func TestLoadInitialAgentsFilesKeepsGenuinelyDifferentFiles(t *testing.T) {
	root := t.TempDir()
	writeAgentsFile(t, root, "AGENTS.md", "agents")
	writeAgentsFile(t, root, "CLAUDE.md", "claude")

	files := newAgentsRegistry(t, root).loadInitialAgentsFiles(root)

	if len(files) != 2 {
		t.Fatalf("expected both instruction files, got %d: %v", len(files), agentsFilePaths(files))
	}
}

func TestFindAvailableAgentsFilesSkipsAlreadyLoadedFiles(t *testing.T) {
	root := t.TempDir()
	loadedPath := writeAgentsFile(t, root, "AGENTS.md", "root")
	writeAgentsFile(t, filepath.Join(root, "docs"), "AGENTS.md", "docs")

	discovered, _ := newAgentsRegistry(t, root).findAvailableAgentsFiles(root, []AgentsFile{
		{Path: loadedPath, Content: "root"},
	})

	if len(discovered) != 1 {
		t.Fatalf("expected only the file that was not loaded, got %d: %v", len(discovered), agentsEntryPaths(discovered))
	}
	if filepath.Base(filepath.Dir(discovered[0].Path)) != "docs" {
		t.Fatalf("expected the copy under docs, got %s", discovered[0].Path)
	}
}

// TestFindAvailableAgentsFilesRecognisesOtherSpellings covers an uppercase
// name being compared against a lowercase table, so it was never discovered.
func TestFindAvailableAgentsFilesRecognisesOtherSpellings(t *testing.T) {
	root := t.TempDir()
	writeAgentsFile(t, filepath.Join(root, "docs"), "AGENTS.MD", "shouty")

	discovered, _ := newAgentsRegistry(t, root).findAvailableAgentsFiles(root, nil)

	if len(discovered) != 1 {
		t.Fatalf("expected AGENTS.MD to be discovered, got %d: %v", len(discovered), agentsEntryPaths(discovered))
	}
}

// TestOpenWorkspaceListsEachInstructionFileOnce is the reported symptom: one
// file on disk showing up as two instruction files.
func TestOpenWorkspaceListsEachInstructionFileOnce(t *testing.T) {
	root := t.TempDir()
	writeAgentsFile(t, root, "AGENTS.md", "instructions")

	ctx, err := newAgentsRegistry(t, root).OpenWorkspace(root)
	if err != nil {
		t.Fatal(err)
	}

	if len(ctx.AgentsFiles) != 1 {
		t.Fatalf("expected one instruction file, got %d: %v", len(ctx.AgentsFiles), agentsFilePaths(ctx.AgentsFiles))
	}
	if len(ctx.AvailableAgentsFiles) != 0 {
		t.Fatalf("a loaded file should not be offered again, got %v", agentsEntryPaths(ctx.AvailableAgentsFiles))
	}
}

// TestLoadInitialAgentsFilesStaysInTheRootAndIsBounded pins D#1320: the root's
// AGENTS.md was read with os.ReadFile, so a link to a file outside the root (or
// to the server's own config) was printed into the reply, a huge file was sent
// whole, and a FIFO hung open_workspace for good.
func TestLoadInitialAgentsFilesStaysInTheRootAndIsBounded(t *testing.T) {
	t.Run("a link outside the root", func(t *testing.T) {
		root, outside := t.TempDir(), t.TempDir()
		secret := writeAgentsFile(t, outside, "secret.txt", "TOKEN=hunter2")
		if err := os.Symlink(secret, filepath.Join(root, "AGENTS.md")); err != nil {
			t.Skipf("no symlinks: %v", err)
		}
		files := newAgentsRegistry(t, root).loadInitialAgentsFiles(root)
		for _, f := range files {
			if strings.Contains(f.Content, "hunter2") {
				t.Fatalf("the file outside the root was read through the link: %+v", f)
			}
		}
		if len(files) != 1 || !strings.Contains(files[0].Note, "outside") {
			t.Errorf("files = %+v, want one entry whose note says it leads outside the root", files)
		}
	})

	t.Run("a huge file", func(t *testing.T) {
		root := t.TempDir()
		line := strings.Repeat("x", 99) + "\n"
		writeAgentsFile(t, root, "AGENTS.md", strings.Repeat(line, 3*maxAgentsFileBytes/len(line)))
		files := newAgentsRegistry(t, root).loadInitialAgentsFiles(root)
		if len(files) != 1 {
			t.Fatalf("files = %d, want 1", len(files))
		}
		if n := len(files[0].Content); n > maxAgentsFileBytes || n == 0 {
			t.Errorf("content is %d bytes, want at most %d", n, maxAgentsFileBytes)
		}
		if !strings.HasSuffix(files[0].Content, "\n") {
			t.Error("the cut should fall between lines")
		}
		if !strings.Contains(files[0].Note, "read") {
			t.Errorf("note %q should say how to read the rest", files[0].Note)
		}
	})

	t.Run("a FIFO", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("no FIFOs")
		}
		root := t.TempDir()
		if err := mkfifo(filepath.Join(root, "AGENTS.md")); err != nil {
			t.Skipf("mkfifo: %v", err)
		}
		done := make(chan []AgentsFile, 1)
		go func() { done <- newAgentsRegistry(t, root).loadInitialAgentsFiles(root) }()
		select {
		case files := <-done:
			if len(files) == 1 && files[0].Content != "" {
				t.Errorf("a FIFO was read: %+v", files)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("loadInitialAgentsFiles hung on a FIFO")
		}
	})
}

func TestFindAvailableAgentsFilesStopsInAHugeTree(t *testing.T) {
	root := t.TempDir()
	previous := maxAgentsWalkFiles
	maxAgentsWalkFiles = 20
	t.Cleanup(func() { maxAgentsWalkFiles = previous })
	for i := range 50 {
		writeAgentsFile(t, filepath.Join(root, "a"), fmt.Sprintf("f%02d.txt", i), "x")
	}
	writeAgentsFile(t, filepath.Join(root, "z"), "AGENTS.md", "deep")

	found, cut := newAgentsRegistry(t, root).findAvailableAgentsFiles(root, nil)
	if cut == "" {
		t.Errorf("the walk went through all 51 files (found %v), want it to stop after %d and say so", agentsEntryPaths(found), maxAgentsWalkFiles)
	}
}
