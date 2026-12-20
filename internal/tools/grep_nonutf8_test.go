package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// TestGrepRipgrepMatchesNativeOnNonUTF8: ripgrep's JSON sends a line or a path
// that is not valid UTF-8 as base64 "bytes" instead of "text". The fast path
// must decode it, so its answer is the native walk's, not an empty line and a
// lost file.
func TestGrepRipgrepMatchesNativeOnNonUTF8(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "latin1.txt"), []byte("caf\xe9 needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "linux" {
		if err := os.WriteFile(filepath.Join(root, "n\xffme.txt"), []byte("needle\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	results := map[string]GrepOutput{}
	for _, engines := range []string{"off", ""} {
		t.Setenv("MCP_CODER_ENGINES", engines)
		ResetEngines()
		if engines == "" && !Engine(EngineRipgrep).Available {
			t.Skip("ripgrep is not installed")
		}
		_, out, err := GrepFiles(context.Background(), nil, GrepInput{Pattern: "needle"}, root)
		if err != nil {
			t.Fatalf("grep: %v", err)
		}
		results[engines] = out
	}
	t.Cleanup(ResetEngines)

	native, rg := results["off"], results[""]
	if !strings.Contains(native.Result, "latin1.txt:1:caf\xe9 needle") {
		t.Fatalf("native result lacks the Latin-1 line:\n%q", native.Result)
	}
	// ripgrep searches files in parallel, so only the set of lines is compared.
	if sortedLines(rg.Result) != sortedLines(native.Result) || rg.Matches != native.Matches {
		t.Errorf("ripgrep differs from the native walk:\nrg:     %q (%d)\nnative: %q (%d)", rg.Result, rg.Matches, native.Result, native.Matches)
	}
}

func sortedLines(s string) string {
	lines := strings.Split(s, "\n")
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}
