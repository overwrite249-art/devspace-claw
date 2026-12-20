package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp_coder/internal/workspace"
)

// protectedRoot is a root that holds the server's own config folder, as when a
// root is a parent of the install. Every walker must leave that folder out.
func protectedRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	conf := filepath.Join(root, "conf")
	for name, content := range map[string]string{
		"conf/config.json": "{\"token\": \"needle-secret\"}\n",
		"conf/hook.go":     "package conf\n\nfunc f() { foo(1) }\n",
		"main.go":          "package main\n\n// needle\nfunc main() { foo(2) }\n",
		"creds.json":       "{\"secret\": \"needle\"}\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(workspace.SetProtected([]workspace.Protected{
		{Path: conf, What: "configuration folder"},
		{Path: filepath.Join(root, "creds.json"), What: "tunnel credentials"},
	}))
	t.Cleanup(ResetEngines)
	return root
}

// eachEngineSetting runs check with the engines off and, when they are
// installed, on.
func eachEngineSetting(t *testing.T, check func(engines string)) {
	t.Helper()
	for _, engines := range []string{"off", ""} {
		t.Setenv("MCP_CODER_ENGINES", engines)
		ResetEngines()
		check(engines)
	}
}

func TestGrepLeavesOutTheServersOwnFiles(t *testing.T) {
	root := protectedRoot(t)
	eachEngineSetting(t, func(engines string) {
		_, out, err := GrepFiles(context.Background(), nil, GrepInput{Pattern: "needle"}, root)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.Result, "conf/") || strings.Contains(out.Result, "creds") || out.Matches != 1 || out.FilesSearched != 1 {
			t.Errorf("engines=%q: grep reached the config folder (%d matches, %d searched):\n%s", engines, out.Matches, out.FilesSearched, out.Result)
		}
	})
}

func TestGlobLeavesOutTheServersOwnFiles(t *testing.T) {
	root := protectedRoot(t)
	eachEngineSetting(t, func(engines string) {
		_, out, err := FindFiles(context.Background(), nil, GlobInput{Pattern: "**"}, root)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.Result, "conf/") || strings.Contains(out.Result, "creds") || !strings.Contains(out.Result, "main.go") {
			t.Errorf("engines=%q: glob listed the config folder:\n%s", engines, out.Result)
		}
	})
}

func TestCodeStatsLeavesOutTheServersOwnFiles(t *testing.T) {
	root := protectedRoot(t)
	eachEngineSetting(t, func(engines string) {
		_, out, err := CodeStats(context.Background(), nil, CodeStatsInput{IncludeIgnored: true}, root)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.Result, "JSON") || !strings.Contains(out.Result, "Go") {
			t.Errorf("engines=%q: code_stats counted the config folder:\n%s", engines, out.Result)
		}
		for _, line := range strings.Split(out.Result, "\n") {
			if fields := strings.Fields(line); len(fields) > 1 && fields[0] == "Go" && fields[1] != "1" {
				t.Errorf("engines=%q: Go files counted: %s", engines, line)
			}
		}
	})
}

func TestAstGrepLeavesOutTheServersOwnFiles(t *testing.T) {
	root := protectedRoot(t)
	if !Engine(EngineAstGrep).Available {
		t.Skip("ast-grep is not installed here")
	}
	result, _, err := AstGrepRun(context.Background(), nil, AstGrepInput{Pattern: "foo($A)", Language: "go"}, root)
	if err != nil || result.IsError {
		t.Fatalf("ast_grep failed: %v %s", err, improvementText(result))
	}
	if text := improvementText(result); strings.Contains(text, "conf/") || !strings.Contains(text, "main.go") {
		t.Errorf("ast_grep reached the config folder:\n%s", text)
	}
}

func TestRemoveRefusesAFolderHoldingTheServersOwnFiles(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	conf := filepath.Join(root, "tree", "conf")
	if err := os.MkdirAll(conf, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(conf, "config.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(workspace.SetProtected([]workspace.Protected{{Path: conf, What: "configuration folder"}}))

	for _, dryRun := range []bool{true, false} {
		result, _, err := RemovePath(context.Background(), nil, RemoveInput{Path: "tree", Recursive: true, DryRun: dryRun}, root)
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError {
			t.Errorf("dryRun=%v: removing a folder that holds the config folder was accepted", dryRun)
		}
	}
	if _, err := os.Stat(filepath.Join(conf, "config.json")); err != nil {
		t.Fatalf("the config file is gone: %v", err)
	}
}
