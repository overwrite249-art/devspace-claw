package tools

// Tests for the behaviour added for shared endpoints: the single retry policy,
// caller attribution, path locks, whole-file transfers, stubborn deletes and the
// user hint inbox. Each one pins a promise made in a tool description, because
// those promises are what an agent plans against.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// improvementText flattens a tool result to the text an agent would actually
// read, which is where these behaviours are visible.
func improvementText(result *mcp.CallToolResult) string {
	if result == nil {
		return ""
	}
	var b strings.Builder
	for _, item := range result.Content {
		if text, ok := item.(*mcp.TextContent); ok {
			b.WriteString(text.Text)
			b.WriteString("\n")
		}
	}
	return b.String()
}

func TestRetryGuidanceAsksForOneWaitAndSetsNoAttemptCap(t *testing.T) {
	guidance := RetryGuidance()
	for _, want := range []string{"wait 60", "no retry limit"} {
		if !strings.Contains(guidance, want) {
			t.Fatalf("retry guidance is missing %q: %s", want, guidance)
		}
	}

	// The original error has to survive, because the reason is what tells the
	// caller whether waiting is even the right move.
	wrapped := withRetryGuidance(errors.New("7z did not finish within 10m0s"))
	if !strings.Contains(wrapped.Error(), "7z did not finish") {
		t.Fatalf("wrapping lost the reason: %v", wrapped)
	}
	if !strings.Contains(wrapped.Error(), guidance) {
		t.Fatalf("wrapping lost the guidance: %v", wrapped)
	}
}

func TestPathLockMakesTheSecondWriterWaitAndThenSucceed(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "busy.go")
	if err := os.WriteFile(target, []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	release, err := lockPath(context.Background(), target, "agent one", time.Second)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	if held := LockedPaths(); len(held) == 0 {
		t.Fatal("LockedPaths reported nothing while a path was held")
	}

	_, busy := lockPath(context.Background(), target, "agent two", 20*time.Millisecond)
	if busy == nil {
		t.Fatal("second caller took a lock that was already held")
	}
	if !strings.Contains(busy.Error(), "agent one") {
		t.Fatalf("contention error does not name the holder: %v", busy)
	}
	if !strings.Contains(busy.Error(), RetryGuidance()) {
		t.Fatalf("contention error does not tell the caller to wait and repeat: %v", busy)
	}

	release()

	again, err := lockPath(context.Background(), target, "agent two", time.Second)
	if err != nil {
		t.Fatalf("lock was not released: %v", err)
	}
	again()

	if held := LockedPaths(); len(held) != 0 {
		t.Fatalf("paths still reported as locked after release: %v", held)
	}
}

func TestRemoveDeletesATreeThatRefusesTheFirstAttempt(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "locked", "sub")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("seed tree: %v", err)
	}
	pinned := filepath.Join(nested, "pinned.txt")
	if err := os.WriteFile(pinned, []byte("data"), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	// Read-only file: this is what blocks a delete on Windows. Read-only
	// directory: this is what blocks it on Unix. Setting both means the retry
	// and attribute clearing is exercised wherever the test runs.
	if err := os.Chmod(pinned, 0o444); err != nil {
		t.Fatalf("chmod file: %v", err)
	}
	if err := os.Chmod(nested, 0o500); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(nested, 0o755)
		_ = os.Chmod(pinned, 0o644)
	})

	result, out, err := RemovePath(context.Background(), nil, RemoveInput{Path: "locked", Recursive: true}, root)
	if err != nil {
		t.Fatalf("RemovePath: %v", err)
	}
	if result.IsError {
		t.Fatalf("remove gave up on a read-only tree: %s", improvementText(result))
	}
	if _, statErr := os.Stat(filepath.Join(root, "locked")); !os.IsNotExist(statErr) {
		t.Fatalf("directory survived the delete: %v", statErr)
	}
	if out.Status != "removed" {
		t.Fatalf("status = %q, want removed", out.Status)
	}
	if out.Attempts < 1 {
		t.Fatalf("report does not say how many attempts it took: %+v", out)
	}
}

// The two tests below pin the mechanism rather than the outcome. Whether a
// read-only entry actually blocks a delete depends on the platform and the Go
// version, so the end to end test above cannot assert that clearing was needed.
func TestClearReadOnlyTreeMakesEveryEntryWritable(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "objects", "pack")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("seed tree: %v", err)
	}
	// This is exactly how git writes its pack files.
	pinned := filepath.Join(nested, "pack-1.idx")
	if err := os.WriteFile(pinned, []byte("x"), 0o444); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	if err := os.Chmod(pinned, 0o444); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(pinned, 0o644) })

	if cleared := clearReadOnlyTree(root); cleared == 0 {
		t.Fatal("a read-only file was present but nothing was reported as cleared")
	}

	info, err := os.Stat(pinned)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if info.Mode().Perm()&0o200 == 0 {
		t.Fatalf("file is still read-only: %v", info.Mode())
	}
}

func TestForceRemoveDeletesAReadOnlyTree(t *testing.T) {
	root := t.TempDir()
	tree := filepath.Join(root, "objects")
	if err := os.MkdirAll(filepath.Join(tree, "pack"), 0o755); err != nil {
		t.Fatalf("seed tree: %v", err)
	}
	pinned := filepath.Join(tree, "pack", "pack-1.idx")
	if err := os.WriteFile(pinned, []byte("x"), 0o444); err != nil {
		t.Fatalf("seed file: %v", err)
	}
	if err := os.Chmod(pinned, 0o444); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(pinned, 0o644) })

	outcome := forceRemove(tree, true)
	if outcome.err != nil {
		t.Fatalf("forceRemove: %v", outcome.err)
	}
	if _, err := os.Stat(tree); !os.IsNotExist(err) {
		t.Fatalf("tree survived: %v", err)
	}
	if outcome.attempts < 1 || outcome.attempts > removalAttempts {
		t.Fatalf("attempts = %d, want between 1 and %d", outcome.attempts, removalAttempts)
	}
}

func TestForceRemoveTreatsAnAlreadyGonePathAsDone(t *testing.T) {
	root := t.TempDir()
	if outcome := forceRemove(filepath.Join(root, "never-existed"), true); outcome.err != nil {
		t.Fatalf("deleting a missing path should be a no-op, got %v", outcome.err)
	}
}

func TestRemoveAcceptsATrailingSeparator(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "build", "cache"), 0o755); err != nil {
		t.Fatalf("seed tree: %v", err)
	}

	for _, spelling := range []string{"build/", "build\\"} {
		if err := os.MkdirAll(filepath.Join(root, "build", "cache"), 0o755); err != nil {
			t.Fatalf("reseed tree: %v", err)
		}
		result, _, err := RemovePath(context.Background(), nil, RemoveInput{Path: spelling, Recursive: true}, root)
		if err != nil {
			t.Fatalf("RemovePath(%q): %v", spelling, err)
		}
		if result.IsError {
			t.Fatalf("RemovePath(%q) was refused: %s", spelling, improvementText(result))
		}
		if _, statErr := os.Stat(filepath.Join(root, "build")); !os.IsNotExist(statErr) {
			t.Fatalf("RemovePath(%q) left the directory behind", spelling)
		}
	}
}

func TestRemoveRefusalNamesWhatIsInside(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatalf("seed tree: %v", err)
	}
	for _, name := range []string{"one.go", "two.go"} {
		if err := os.WriteFile(filepath.Join(root, "pkg", name), []byte("x"), 0o644); err != nil {
			t.Fatalf("seed file: %v", err)
		}
	}

	result, _, err := RemovePath(context.Background(), nil, RemoveInput{Path: "pkg"}, root)
	if err != nil {
		t.Fatalf("RemovePath: %v", err)
	}
	if !result.IsError {
		t.Fatal("a non-empty directory was deleted without recursive")
	}
	text := improvementText(result)
	if !strings.Contains(text, "one.go") {
		t.Fatalf("refusal does not say what is inside: %s", text)
	}
	if !strings.Contains(text, "recursive") {
		t.Fatalf("refusal does not say how to proceed: %s", text)
	}
}

func TestEnginesReportExplainsEveryEngine(t *testing.T) {
	result, out, err := EnginesReport(context.Background(), nil, EnginesInput{Refresh: true})
	if err != nil {
		t.Fatalf("EnginesReport: %v", err)
	}
	if result.IsError {
		t.Fatalf("engines report failed: %s", improvementText(result))
	}
	if len(out.Engines) < 5 {
		t.Fatalf("expected an entry per engine, got %d", len(out.Engines))
	}

	available := 0
	for _, engine := range out.Engines {
		if strings.TrimSpace(engine.Name) == "" {
			t.Fatalf("engine entry without a name: %+v", engine)
		}
		if engine.Available {
			available++
			continue
		}
		// An absent engine is normal. An absent engine with no reason is a
		// dead end for whoever has to fix it.
		if strings.TrimSpace(engine.Reason) == "" {
			t.Fatalf("engine %s is unavailable without saying why", engine.Name)
		}
	}
	if out.Available != available {
		t.Fatalf("report counts %d available engines, entries say %d", out.Available, available)
	}
	if strings.TrimSpace(out.Summary) == "" {
		t.Fatal("engines report has no one line summary")
	}
}

// ast-grep exits 1 when a pattern matches nothing, and 2 when the request
// itself was wrong. Treating every non-zero exit as a failure turned the first
// case into "ast-grep exited 1 without printing a reason", which is both
// useless and alarming: the caller cannot tell a working search from a broken
// tool, so it stops trusting the tool. These two tests pin the distinction.
func TestAstGrepReportsNoMatchesAsAnAnswer(t *testing.T) {
	if !Engine(EngineAstGrep).Available {
		t.Skip("ast-grep is not installed here")
	}
	root := t.TempDir()
	source := "package main\n\nfunc main() {\n\tprintln(\"hello\")\n}\n"
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(source), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	result, out, err := AstGrepRun(context.Background(), nil, AstGrepInput{
		Pattern:  "func zzzNotInThisTree() { $$$BODY }",
		Language: "go",
		Path:     "main.go",
	}, root)
	if err != nil {
		t.Fatalf("AstGrepRun: %v", err)
	}
	if result.IsError {
		t.Fatalf("a search that found nothing was reported as a failure: %s", improvementText(result))
	}
	if text := improvementText(result); !strings.Contains(text, "No matches") {
		t.Fatalf("the answer does not say there were no matches: %s", text)
	}
	if out.Mode != "search" {
		t.Fatalf("mode = %q, want search", out.Mode)
	}
	if out.Path != "main.go" {
		t.Fatalf("path = %q, want main.go", out.Path)
	}
}

func TestAstGrepStillFailsWhenTheRequestIsWrong(t *testing.T) {
	if !Engine(EngineAstGrep).Available {
		t.Skip("ast-grep is not installed here")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	result, _, err := AstGrepRun(context.Background(), nil, AstGrepInput{
		Pattern:  "$X",
		Language: "nosuchlanguage",
		Path:     "main.go",
	}, root)
	if err != nil {
		t.Fatalf("AstGrepRun: %v", err)
	}
	if !result.IsError {
		t.Fatal("an unsupported language was accepted as a successful search")
	}
	if text := improvementText(result); !strings.Contains(text, "nosuchlanguage") {
		t.Fatalf("the failure does not say what was wrong: %s", text)
	}
}

// Matches are only useful if the paths they cite can be handed straight back to
// read or edit, which is why grep and glob both answer in workspace-relative
// paths. ast-grep used to print the machine's absolute path instead.
func TestAstGrepCitesWorkspaceRelativePaths(t *testing.T) {
	if !Engine(EngineAstGrep).Available {
		t.Skip("ast-grep is not installed here")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "internal"), 0o755); err != nil {
		t.Fatalf("seed tree: %v", err)
	}
	source := "package internal\n\nfunc Ping(err error) error {\n\tif err != nil {\n\t\treturn err\n\t}\n\treturn nil\n}\n"
	if err := os.WriteFile(filepath.Join(root, "internal", "ping.go"), []byte(source), 0o644); err != nil {
		t.Fatalf("seed file: %v", err)
	}

	result, _, err := AstGrepRun(context.Background(), nil, AstGrepInput{
		Pattern:  "if err != nil { return $$$BODY }",
		Language: "go",
	}, root)
	if err != nil {
		t.Fatalf("AstGrepRun: %v", err)
	}
	if result.IsError {
		t.Fatalf("search failed: %s", improvementText(result))
	}
	text := improvementText(result)
	if strings.Contains(text, root) {
		t.Fatalf("output cites absolute paths: %s", text)
	}
	if !strings.Contains(text, "internal/ping.go") && !strings.Contains(text, "internal\\ping.go") {
		t.Fatalf("output does not cite the matching file at all: %s", text)
	}
}
