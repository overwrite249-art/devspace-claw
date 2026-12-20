package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func gitTree(t *testing.T) string {
	t.Helper()
	root := moveTree(t, ".git/config", ".git/objects/ab/cd", "src/x.txt")
	return root
}

// TestRemoveAndMoveKeepOutOfGitMetadata: the guard looked only at a final
// ".git", so a path inside it, a move of it or onto it got through.
func TestRemoveAndMoveKeepOutOfGitMetadata(t *testing.T) {
	removals := []RemoveInput{
		{Path: ".git", Recursive: true},
		{Path: ".git/objects", Recursive: true},
		{Path: ".git/config"},
		{Path: "src/../.git/objects/ab", Recursive: true},
	}
	for _, input := range removals {
		root := gitTree(t)
		result, _, err := RemovePath(context.Background(), nil, input, root)
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError {
			t.Errorf("remove %s was accepted", input.Path)
		}
		mustExist(t, root, ".git/config", ".git/objects/ab/cd")
	}

	moves := []MoveInput{
		{SourcePath: ".git", TargetPath: "elsewhere"},
		{SourcePath: ".git/objects", TargetPath: "objects"},
		{SourcePath: "src", TargetPath: ".git", Overwrite: true},
		{SourcePath: "src/x.txt", TargetPath: ".git/hooks/pre-commit"},
		{SourcePath: "src/x.txt", TargetPath: ".git/config", Overwrite: true},
	}
	for _, input := range moves {
		root := gitTree(t)
		moveFails(t, root, input)
		mustExist(t, root, ".git/config", ".git/objects/ab/cd", "src/x.txt")
	}
}

// TestRemoveKeepsOutOfGitMetadataThroughASymlink: a link to .git reaches it
// under another name.
func TestRemoveKeepsOutOfGitMetadataThroughASymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	root := gitTree(t)
	if err := os.Symlink(filepath.Join(root, ".git"), filepath.Join(root, "g")); err != nil {
		t.Fatal(err)
	}
	result, _, err := RemovePath(context.Background(), nil, RemoveInput{Path: "g/objects", Recursive: true}, root)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Error("remove g/objects (g -> .git) was accepted")
	}
	mustExist(t, root, ".git/objects/ab/cd")
}

func TestInGitMetadataFoldsCaseWhereTheFilesystemDoes(t *testing.T) {
	root := t.TempDir()
	got := inGitMetadata(filepath.Join(root, ".GIT", "config"))
	if want := runtime.GOOS == "windows" || runtime.GOOS == "darwin"; got != want {
		t.Errorf("inGitMetadata(.GIT/config) = %v, want %v on %s", got, want, runtime.GOOS)
	}
	if inGitMetadata(filepath.Join(root, ".github", "workflows")) {
		t.Error(".github was taken for git metadata")
	}
}
