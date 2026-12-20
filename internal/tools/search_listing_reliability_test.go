package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSearchesReportTimeoutInsteadOfClaimingCompleteness(t *testing.T) {
	root := newSearchFixture(t)
	previous := searchWalkTimeout
	searchWalkTimeout = -time.Nanosecond
	t.Cleanup(func() { searchWalkTimeout = previous })

	_, grepOut, err := GrepFiles(context.Background(), nil, GrepInput{Pattern: "fixture"}, root)
	if err != nil {
		t.Fatal(err)
	}
	if !grepOut.TimedOut || grepOut.Complete || !strings.Contains(grepOut.StopReason, "timeout") {
		t.Fatalf("grep hid its timeout: %+v", grepOut)
	}
	if !strings.Contains(grepOut.Result, "results are incomplete") {
		t.Fatalf("grep text hid its timeout: %s", grepOut.Result)
	}

	_, globOut, err := FindFiles(context.Background(), nil, GlobInput{Pattern: "**/*"}, root)
	if err != nil {
		t.Fatal(err)
	}
	if !globOut.TimedOut || globOut.Complete || !strings.Contains(globOut.StopReason, "timeout") {
		t.Fatalf("glob hid its timeout: %+v", globOut)
	}
}

func TestSearchesReportCancellation(t *testing.T) {
	root := newSearchFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, grepOut, err := GrepFiles(ctx, nil, GrepInput{Pattern: "fixture"}, root)
	if err != nil {
		t.Fatal(err)
	}
	if !grepOut.Cancelled || grepOut.Complete || !strings.Contains(grepOut.StopReason, "cancelled") {
		t.Fatalf("grep hid cancellation: %+v", grepOut)
	}

	_, globOut, err := FindFiles(ctx, nil, GlobInput{Pattern: "**/*"}, root)
	if err != nil {
		t.Fatal(err)
	}
	if !globOut.Cancelled || globOut.Complete || !strings.Contains(globOut.StopReason, "cancelled") {
		t.Fatalf("glob hid cancellation: %+v", globOut)
	}
}

func TestGlobReturnsStructuredBoundedPaths(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.go", "b.go", "c.go", "d.go"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("package p\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	_, out, err := FindFiles(context.Background(), nil, GlobInput{Pattern: "*.go", MaxResults: 2}, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Paths) != 2 || out.Matches != 2 {
		t.Fatalf("glob returned the wrong structured page: %+v", out)
	}
	if !out.Truncated || out.Complete || out.StopReason != "max_results" {
		t.Fatalf("glob cap was not reported: %+v", out)
	}
}

func TestGrepRejectsInvalidIncludeGlob(t *testing.T) {
	root := newSearchFixture(t)
	result, _, err := GrepFiles(context.Background(), nil, GrepInput{Pattern: ".", Include: "["}, root)
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || !result.IsError {
		t.Fatal("invalid include glob was silently treated as matching no files")
	}
}

func TestSearchesTraverseAWorkspaceRootSymlink(t *testing.T) {
	parent := t.TempDir()
	realRoot := filepath.Join(parent, "real")
	filePath := filepath.Join(realRoot, "nested", "file.txt")
	if err := os.MkdirAll(filepath.Dir(filePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filePath, []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkedRoot := filepath.Join(parent, "linked")
	if err := os.Symlink(realRoot, linkedRoot); err != nil {
		t.Skipf("directory symlinks are unavailable on this platform: %v", err)
	}

	_, grepOut, err := GrepFiles(context.Background(), nil, GrepInput{Pattern: "needle"}, linkedRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !grepOut.Complete || grepOut.Matches != 1 || !strings.Contains(grepOut.Result, "nested/file.txt:1:needle") {
		t.Fatalf("grep could not walk a symlinked workspace root: %+v", grepOut)
	}

	_, globOut, err := FindFiles(context.Background(), nil, GlobInput{Pattern: "**/*.txt"}, linkedRoot)
	if err != nil {
		t.Fatal(err)
	}
	if !globOut.Complete || len(globOut.Paths) != 1 || globOut.Paths[0] != "nested/file.txt" {
		t.Fatalf("glob could not walk a symlinked workspace root: %+v", globOut)
	}
}

func TestLsPaginatesLargeDirectories(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt", "c.txt", "d.txt", "e.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	first := lsIn(t, root, LsInput{Path: ".", Limit: 2})
	if first.TotalEntries != 5 || first.Returned != 2 || first.NextOffset != 2 || !first.Truncated {
		t.Fatalf("first listing page has bad pagination: %+v", first)
	}
	if first.Files != 5 || first.Directories != 0 {
		t.Fatalf("listing totals describe only the page: %+v", first)
	}
	if first.Entries[0].Name != "a.txt" || first.Entries[1].Name != "b.txt" {
		t.Fatalf("first page is not stable name order: %+v", first.Entries)
	}

	second := lsIn(t, root, LsInput{Path: ".", Offset: first.NextOffset, Limit: 2})
	if second.Entries[0].Name != "c.txt" || second.NextOffset != 4 || !second.Truncated {
		t.Fatalf("second listing page does not continue correctly: %+v", second)
	}
	last := lsIn(t, root, LsInput{Path: ".", Offset: second.NextOffset, Limit: 2})
	if last.Returned != 1 || last.Entries[0].Name != "e.txt" || last.NextOffset != 0 || last.Truncated {
		t.Fatalf("last listing page is wrong: %+v", last)
	}
}
