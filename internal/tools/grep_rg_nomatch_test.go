package tools

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestRipgrepAnswersASearchWithNoMatches: ripgrep exits 1 to say "no
// matches", and the fast path took that for a failure, so every search that
// found nothing ran again as the native walk (20 s on a large tree).
func TestRipgrepAnswersASearchWithNoMatches(t *testing.T) {
	t.Setenv("MCP_CODER_ENGINES", "")
	ResetEngines()
	t.Cleanup(ResetEngines)
	if !Engine(EngineRipgrep).Available {
		t.Skip("ripgrep is not installed")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("hay\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, ok := ripgrepGrep(context.Background(), GrepInput{Pattern: "needle"}, ".", root, protectedWalk{}, 0, 100)
	if !ok {
		t.Fatal("ripgrep did not answer a search with no matches; the native walk ran it again")
	}
	if out.Matches != 0 || !out.Complete {
		t.Errorf("matches = %d, complete = %v; want a complete answer with none", out.Matches, out.Complete)
	}
}
