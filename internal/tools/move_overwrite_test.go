package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"mcp_coder/internal/workspace"
)

func moveTree(t *testing.T, files ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, name := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func moveFails(t *testing.T, root string, input MoveInput) {
	t.Helper()
	result, _, err := MovePath(context.Background(), nil, input, root)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Errorf("move %s -> %s (overwrite %v) was accepted", input.SourcePath, input.TargetPath, input.Overwrite)
	}
}

func mustExist(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name))); err != nil {
			t.Errorf("%s is gone: %v", name, err)
		}
	}
}

// TestMoveOverwriteNeverDeletesTheSource: overwrite removes the target first,
// so a target that is the source, holds it, or lies inside it destroyed the
// very thing being moved.
func TestMoveOverwriteNeverDeletesTheSource(t *testing.T) {
	t.Run("onto itself", func(t *testing.T) {
		root := moveTree(t, "a.txt")
		moveFails(t, root, MoveInput{SourcePath: "a.txt", TargetPath: "a.txt", Overwrite: true})
		mustExist(t, root, "a.txt")
	})
	t.Run("onto its ancestor", func(t *testing.T) {
		root := moveTree(t, "dir/sub/f.txt")
		moveFails(t, root, MoveInput{SourcePath: "dir/sub/f.txt", TargetPath: "dir", Overwrite: true})
		mustExist(t, root, "dir/sub/f.txt")
	})
	t.Run("into itself", func(t *testing.T) {
		root := moveTree(t, "dir/f.txt", "dir/sub/inner/g.txt")
		moveFails(t, root, MoveInput{SourcePath: "dir", TargetPath: "dir/sub/inner", Overwrite: true})
		mustExist(t, root, "dir/f.txt", "dir/sub/inner/g.txt")
	})
	t.Run("onto its ancestor through a symlink", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks need privileges on Windows")
		}
		root := moveTree(t, "a/b/x.txt")
		if err := os.Symlink(filepath.Join(root, "a"), filepath.Join(root, "l")); err != nil {
			t.Fatal(err)
		}
		moveFails(t, root, MoveInput{SourcePath: "a/b/x.txt", TargetPath: "l/b", Overwrite: true})
		mustExist(t, root, "a/b/x.txt")
	})
}

// TestMoveRefusesAFolderHoldingTheServersOwnFiles: moving such a folder, or
// overwriting one, would carry off or delete the server's config.
func TestMoveRefusesAFolderHoldingTheServersOwnFiles(t *testing.T) {
	root := moveTree(t, "tree/conf/config.json", "other/x.txt", "dest/conf2/config.json")
	t.Cleanup(workspace.SetProtected([]workspace.Protected{
		{Path: filepath.Join(root, "tree", "conf"), What: "configuration folder"},
		{Path: filepath.Join(root, "dest", "conf2"), What: "state folder"},
	}))
	moveFails(t, root, MoveInput{SourcePath: "tree", TargetPath: "moved"})
	moveFails(t, root, MoveInput{SourcePath: "other", TargetPath: "dest", Overwrite: true})
	mustExist(t, root, "tree/conf/config.json", "dest/conf2/config.json", "other/x.txt")
}
