package tools

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestAstGrepApplyJournalsEachChangedFile: recent_changes must name the files
// an applied rewrite changed, not the scope it ran over, or the git cross-check
// reports those files as written by something else.
func TestAstGrepApplyJournalsEachChangedFile(t *testing.T) {
	if !Engine(EngineAstGrep).Available {
		t.Skip("ast-grep is not installed here")
	}
	writeJournal.reset()
	root := t.TempDir()
	files := map[string]string{
		"pkg/a.go":     "package pkg\n\nfunc f() { foo(1) }\n",
		"pkg/sub/b.go": "package sub\n\nfunc g() { foo(2); foo(3) }\n",
		"pkg/c.go":     "package pkg\n\nfunc h() {}\n",
	}
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	result, _, err := AstGrepRun(context.Background(), nil, AstGrepInput{
		Pattern: "foo($A)", Rewrite: "bar($A)", Apply: true, Language: "go", Path: "pkg",
	}, root)
	if err != nil || result.IsError {
		t.Fatalf("apply failed: %v %s", err, improvementText(result))
	}
	text := improvementText(result)

	out := recentChangesIn(t, root, RecentChangesInput{})
	var paths []string
	for _, change := range out.Changes {
		paths = append(paths, change.Path)
	}
	slices.Sort(paths)
	if want := []string{"pkg/a.go", "pkg/sub/b.go"}; !slices.Equal(paths, want) {
		t.Errorf("journal holds %v, want %v", paths, want)
	}
	for _, name := range []string{"pkg/a.go", "pkg/sub/b.go"} {
		if !strings.Contains(text, name) {
			t.Errorf("the reply does not name %s:\n%s", name, text)
		}
	}
}
