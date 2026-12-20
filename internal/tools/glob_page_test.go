package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestGlobPageIsTheSameWithAndWithoutFd: fd lists in parallel, so a
// collection it stopped early is an arbitrary subset; the page must still be
// the native walk's first page.
func TestGlobPageIsTheSameWithAndWithoutFd(t *testing.T) {
	root := t.TempDir()
	for d := range 300 {
		dir := filepath.Join(root, fmt.Sprintf("d%03d", d))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for f := range 3 {
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%02d.txt", f)), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Cleanup(ResetEngines)

	results := map[string]string{}
	for _, engines := range []string{"off", ""} {
		t.Setenv("MCP_CODER_ENGINES", engines)
		ResetEngines()
		if engines == "" && !Engine(EngineFd).Available {
			t.Skip("fd is not installed")
		}
		_, out, err := FindFiles(context.Background(), nil, GlobInput{Pattern: "**/*.txt", MaxResults: 1}, root)
		if err != nil {
			t.Fatal(err)
		}
		results[engines] = out.Result
	}
	if results[""] != results["off"] {
		t.Errorf("fd's page differs from the native walk's:\nfd:     %q\nnative: %q", results[""], results["off"])
	}

	// The page above matches only when fd happens to list in walk order, so
	// pin the rule itself: a collection fd was stopped short of does not
	// answer, and the native walk does.
	t.Setenv("MCP_CODER_ENGINES", "")
	ResetEngines()
	if _, ok := fdGlob(context.Background(), GlobInput{Pattern: "**/*.txt"}, "**/*.txt", ".", root, 1); ok {
		t.Error("fdGlob answered from a collection it stopped early")
	}
}
