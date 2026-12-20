package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp_coder/internal/shells"
)

// The errors an agent meets most say what to do next, each saving it a
// retry: a missing file says how to find it, a missing directory is named as
// such (not "open /abs/path: no such file or directory"), a lookbehind says
// Go's regexps have none, and an unclosed [ in a glob is named instead of
// the regexp the glob was compiled to (A5).
func TestToolErrorsSayWhatToDoNext(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	check := func(name, msg string, want []string, not ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(msg, w) {
				t.Errorf("%s: %q lacks %q", name, msg, w)
			}
		}
		for _, n := range not {
			if strings.Contains(msg, n) {
				t.Errorf("%s: %q holds %q", name, msg, n)
			}
		}
	}

	result, _, _ := ReadFile(ctx, nil, ReadInput{Path: "src/missing.go"}, root)
	check("read", resultError(result), []string{"file not found: src/missing.go", "glob **/missing.go finds it by name"})
	result, _, _ = ReadFile(ctx, nil, ReadInput{Path: "src/missing.go", Outline: true}, root)
	check("outline", resultError(result), []string{"file not found: src/missing.go", "glob **/missing.go"})

	lsResult, _, _ := ListDirectory(ctx, nil, LsInput{Path: "nodir"}, root)
	check("ls", resultError(lsResult), []string{"directory not found: nodir"}, root, "no such file")
	lsResult, _, _ = ListDirectory(ctx, nil, LsInput{Path: "notes.txt"}, root)
	check("ls a file", resultError(lsResult), []string{"notes.txt is a file; read shows it"}, root)

	grepResult, _, _ := GrepFiles(ctx, nil, GrepInput{Pattern: "(?<=a)b"}, root)
	check("grep", resultError(grepResult), []string{"invalid regex pattern", "RE2", "no lookahead, lookbehind or backreferences"})
	grepResult, _, _ = GrepFiles(ctx, nil, GrepInput{Pattern: "(a"}, root)
	check("grep (a", resultError(grepResult), []string{"invalid regex pattern"}, "RE2")

	editResult, _, _ := EditFile(ctx, nil, EditInput{Path: "src/missing.go", OldText: "a", NewText: "b"}, root)
	check("edit", resultError(editResult), []string{"file not found: src/missing.go", "write creates a new file", "glob **/missing.go"})
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeResult, _, _ := WriteFile(ctx, nil, WriteInput{Path: "sub", Content: "x"}, root)
	check("write onto a directory", resultError(writeResult), []string{"sub is a directory; write takes a file path, such as sub/name"}, ".tmp", "rename")

	globResult, _, _ := FindFiles(ctx, nil, GlobInput{Pattern: "src/[ab"}, root)
	check("glob", resultError(globResult), []string{`invalid glob pattern "src/[ab"`, `a "[" has no closing "]"`}, "missing closing )", "regexp")
}

// The PowerShell hint says what works there: it said 2>&1 "is not valid
// redirection" (it is, in every PowerShell) and that && is no separator
// (it is one in PowerShell 7) (A4).
func TestPowerShellHintSaysWhatWorks(t *testing.T) {
	for _, c := range []struct{ id, want string }{
		{"powershell", "chain commands with ; (&& is an error there)"},
		{"pwsh", "&& and || chain commands"},
	} {
		got := shellHintFor(shells.Shell{ID: c.id, Kind: shells.KindPowerShell, Path: "C:/x/" + c.id + ".exe"})
		if !strings.Contains(got, c.want) || !strings.Contains(got, "2>&1 merges errors into the output") || strings.Contains(got, "not valid redirection") {
			t.Errorf("%s: %s", c.id, got)
		}
	}
}
