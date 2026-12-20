package tools

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// TestPathLocksCoverWhatIsInsideAFolder: a folder's remove or move and a write
// inside that folder must not run at once, whichever came first.
func TestPathLocksCoverWhatIsInsideAFolder(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "dir")
	file := filepath.Join(dir, "sub", "f.txt")
	sibling := filepath.Join(root, "dir2", "f.txt")
	ctx := context.Background()
	const brief = 30 * time.Millisecond

	release, err := lockPath(ctx, dir, "remover", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockPath(ctx, file, "writer", brief); err == nil {
		t.Error("a write inside a folder being removed got its lock")
	}
	other, err := lockPath(ctx, sibling, "writer", brief)
	if err != nil {
		t.Errorf("a sibling folder named alike was blocked: %v", err)
	} else {
		other()
	}
	release()

	release, err = lockPath(ctx, file, "writer", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockPath(ctx, dir, "remover", brief); err == nil {
		t.Error("a folder's remove got its lock while a write inside it was running")
	}
	release()

	// A move whose ends nest takes both at once instead of waiting on itself.
	both, err := lockPaths(ctx, "mover", brief, file, dir)
	if err != nil {
		t.Fatalf("a move whose ends nest blocked on its own lock: %v", err)
	}
	both()

	if held := LockedPaths(); len(held) != 0 {
		t.Errorf("locks left behind: %v", held)
	}
}

// TestPathLockWaitsForAFolderToBeReleased: a blocked caller gets in as soon
// as the folder lock goes, not after its whole wait.
func TestPathLockWaitsForAFolderToBeReleased(t *testing.T) {
	root := t.TempDir()
	release, err := lockPath(context.Background(), root, "remover", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		release()
	}()
	start := time.Now()
	again, err := lockPath(context.Background(), filepath.Join(root, "x"), "writer", 5*time.Second)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	again()
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("the waiter took %s to notice the release", elapsed)
	}
}
