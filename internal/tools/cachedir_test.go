package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp_coder/internal/workspace"
)

// cacheTree is a root with a Cargo-style target folder under a name that is
// not "target" (CARGO_TARGET_DIR=target-core), marked by CACHEDIR.TAG.
func cacheTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range map[string]string{
		"src/main.rs":                    "// needle\nfn main() {}\n",
		"target-core/CACHEDIR.TAG":       "Signature: 8a477f597d28d172789f06886806bc55\n# created by cargo\n",
		"target-core/debug/build/out.rs": "// needle in a build output\n",
		"notacache/CACHEDIR.TAG.old":     "a different name\n",
		"notacache/kept.rs":              "// needle kept\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(ResetEngines)
	return root
}

func TestWalksSkipCacheFolders(t *testing.T) {
	root := cacheTree(t)
	eachEngineSetting(t, func(engines string) {
		_, grep, err := GrepFiles(context.Background(), nil, GrepInput{Pattern: "needle"}, root)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(grep.Result, "target-core") || grep.Matches != 2 {
			t.Errorf("engines=%q: grep entered the cache folder (%d matches):\n%s", engines, grep.Matches, grep.Result)
		}
		_, glob, err := FindFiles(context.Background(), nil, GlobInput{Pattern: "**/*.rs"}, root)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(glob.Result, "target-core") || !strings.Contains(glob.Result, "notacache/kept.rs") {
			t.Errorf("engines=%q: glob entered the cache folder:\n%s", engines, glob.Result)
		}
		// Asked for by name, the folder is searched.
		_, scoped, err := GrepFiles(context.Background(), nil, GrepInput{Pattern: "needle", Path: "target-core"}, root)
		if err != nil {
			t.Fatal(err)
		}
		if scoped.Matches != 1 {
			t.Errorf("engines=%q: a search scoped to the cache folder found %d matches:\n%s", engines, scoped.Matches, scoped.Result)
		}
	})

	stats, err := builtinCodeStats(context.Background(), root, ".", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(stats, "\n") {
		if fields := strings.Fields(line); len(fields) > 1 && fields[0] == "Rust" && fields[1] != "2" {
			t.Errorf("code_stats counted the cache folder: %s", line)
		}
	}

	var walked []string
	_ = workspace.WalkWorkspace(root, func(path string, _ os.FileInfo) error {
		walked = append(walked, path)
		return nil
	})
	for _, path := range walked {
		if strings.Contains(path, "target-core"+string(filepath.Separator)) {
			t.Errorf("WalkWorkspace entered the cache folder: %s", path)
		}
	}
}
