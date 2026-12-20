package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBatchReadRejectsTraversalForEveryPath(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "project")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "inside.txt"), []byte("inside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside.txt")
	if err := os.WriteFile(outside, []byte("do not disclose\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, out, err := ReadFile(context.Background(), nil, ReadInput{
		Paths: []string{"inside.txt", filepath.Join("..", "outside.txt")},
	}, root)
	if err != nil {
		t.Fatalf("ReadFile returned a transport error: %v", err)
	}
	if result == nil || result.IsError {
		t.Fatalf("a batch should report its per-file refusal without losing safe entries: %s", resultError(result))
	}
	if len(out.Files) != 2 || out.Files[1].Error == "" {
		t.Fatalf("outside batch path was not refused: %+v", out.Files)
	}
	if strings.Contains(out.Result, "do not disclose") {
		t.Fatal("batch read disclosed content from outside the workspace")
	}
}

func TestSearchListingAndShellWorkingDirectoryRejectTraversal(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "project")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}

	grepResult, _, err := GrepFiles(context.Background(), nil, GrepInput{Pattern: ".", Path: ".."}, root)
	if err != nil || grepResult == nil || !grepResult.IsError {
		t.Fatalf("grep path traversal was not refused: result=%+v err=%v", grepResult, err)
	}
	globResult, _, err := FindFiles(context.Background(), nil, GlobInput{Pattern: "**/*", Path: ".."}, root)
	if err != nil || globResult == nil || !globResult.IsError {
		t.Fatalf("glob path traversal was not refused: result=%+v err=%v", globResult, err)
	}
	lsResult, _, err := ListDirectory(context.Background(), nil, LsInput{Path: ".."}, root)
	if err != nil || lsResult == nil || !lsResult.IsError {
		t.Fatalf("ls path traversal was not refused: result=%+v err=%v", lsResult, err)
	}
	bashResult, _, err := RunBash(context.Background(), nil, BashInput{Command: "pwd", WorkingDirectory: ".."}, root)
	if err != nil || bashResult == nil || !bashResult.IsError {
		t.Fatalf("shell working-directory traversal was not refused: result=%+v err=%v", bashResult, err)
	}
}

func TestNativeMutationsRejectOutsideSymlink(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "project")
	outside := filepath.Join(parent, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "source.txt"), []byte("source"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Skipf("directory symlinks are unavailable on this platform: %v", err)
	}

	readResult, _, err := ReadFile(context.Background(), nil, ReadInput{Path: "escape/secret.txt"}, root)
	if err != nil || readResult == nil || !readResult.IsError {
		t.Fatalf("read followed an outside symlink: result=%+v err=%v", readResult, err)
	}
	writeResult, _, err := WriteFile(context.Background(), nil, WriteInput{Path: "escape/new.txt", Content: "bad"}, root)
	if err != nil || writeResult == nil || !writeResult.IsError {
		t.Fatalf("write followed an outside symlink: result=%+v err=%v", writeResult, err)
	}
	mkdirResult, _, err := MakeDirectory(context.Background(), nil, MkdirInput{Path: "escape/new-dir"}, root)
	if err != nil || mkdirResult == nil || !mkdirResult.IsError {
		t.Fatalf("mkdir followed an outside symlink: result=%+v err=%v", mkdirResult, err)
	}
	editResult, _, err := EditFile(context.Background(), nil, EditInput{
		Path:  "escape/secret.txt",
		Edits: []EditBlock{{OldText: "keep", NewText: "lose"}},
	}, root)
	if err != nil || editResult == nil || !editResult.IsError {
		t.Fatalf("edit followed an outside symlink: result=%+v err=%v", editResult, err)
	}
	moveResult, _, err := MovePath(context.Background(), nil, MoveInput{SourcePath: "source.txt", TargetPath: "escape/moved.txt"}, root)
	if err != nil || moveResult == nil || !moveResult.IsError {
		t.Fatalf("move followed an outside symlink: result=%+v err=%v", moveResult, err)
	}
	removeResult, _, err := RemovePath(context.Background(), nil, RemoveInput{Path: "escape/secret.txt"}, root)
	if err != nil || removeResult == nil || !removeResult.IsError {
		t.Fatalf("remove followed an outside symlink: result=%+v err=%v", removeResult, err)
	}

	content, err := os.ReadFile(secret)
	if err != nil || string(content) != "keep me" {
		t.Fatalf("outside file changed despite refused mutations: content=%q err=%v", content, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("refused write created an outside file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "new-dir")); !os.IsNotExist(err) {
		t.Fatalf("refused mkdir created an outside directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "source.txt")); err != nil {
		t.Fatalf("refused move removed its source: %v", err)
	}
}
