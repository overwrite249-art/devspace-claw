package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func outlineOf(t *testing.T, name, body string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	text, _ := readText(t, root, ReadInput{Path: name, Outline: true})
	return text
}

func TestOutlineListsDeclarationsWithLineNumbers(t *testing.T) {
	cases := []struct {
		name, body string
		want       []string
		not        []string
	}{
		{
			"a.go",
			"package a\n\nimport \"os\"\n\ntype Server struct {\n\tx int\n}\n\nfunc (s *Server) Run(ctx int) error {\n\tif s.x > 0 {\n\t\treturn nil\n\t}\n\treturn nil\n}\n\nfunc helper() {}\n",
			[]string{"5: type Server struct", "9: func (s *Server) Run(ctx int) error", "16: func helper() {}"},
			[]string{"if s.x", "import"},
		},
		{
			"a.py",
			"import os\n\nclass A:\n    def run(self):\n        return 1\n\nasync def go():\n    pass\n",
			[]string{"3: class A:", "4:     def run(self):", "7: async def go():"},
			nil,
		},
		{
			"a.ts",
			"export interface Opts { a: number }\nexport async function load(x: string): Promise<void> {\n  if (x) {\n    return;\n  }\n}\nexport const add = (a: number, b: number) => a + b;\nclass K {\n  run(a: number) {\n    for (const i of a) {\n    }\n  }\n}\n",
			[]string{"1: export interface Opts", "2: export async function load", "7: export const add", "8: class K", "9:   run(a: number)"},
			[]string{"if (x)", "for (const"},
		},
		{
			"a.rs",
			"use std::io;\n\npub struct S;\n\nimpl S {\n    pub async fn go(&self) {}\n}\n\nconst MAX: usize = 3;\n",
			[]string{"3: pub struct S", "5: impl S", "6:     pub async fn go", "9: const MAX"},
			nil,
		},
		{
			"a.java",
			"package p;\npublic class A {\n    private static int count(String s) {\n        if (s == null) { return 0; }\n        return 1;\n    }\n}\n",
			[]string{"2: public class A", "3:     private static int count(String s)"},
			[]string{"if (s"},
		},
		{
			"a.c",
			"#include <stdio.h>\n#define MAX 3\nstatic int add(int a, int b)\n{\n    if (a) {\n        return b;\n    }\n    return a + b;\n}\nstruct point {\n int x;\n};\n",
			[]string{"2: #define MAX", "3: static int add(int a, int b)", "10: struct point"},
			[]string{"if (a)", "return"},
		},
		{
			"a.md",
			"# Title\n\ntext\n\n```sh\n# not a heading\n```\n\n## Part two\n",
			[]string{"1: # Title", "9: ## Part two"},
			[]string{"not a heading"},
		},
		{
			"a.toml",
			"name = 1\n[server]\nport = 1\n[server.tls]\n",
			[]string{"2: [server]", "4: [server.tls]"},
			nil,
		},
	}
	for _, tc := range cases {
		text := outlineOf(t, tc.name, tc.body)
		for _, want := range tc.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s: outline lacks %q:\n%s", tc.name, want, text)
			}
		}
		for _, bad := range tc.not {
			if strings.Contains(text, bad) {
				t.Errorf("%s: outline wrongly contains %q:\n%s", tc.name, bad, text)
			}
		}
		if !strings.Contains(text, "[outline:") {
			t.Errorf("%s: no outline footer:\n%s", tc.name, text)
		}
	}
}

func TestOutlineCapsEntriesAndClipsSignatures(t *testing.T) {
	var b strings.Builder
	for i := 0; i < maxOutlineEntries+50; i++ {
		fmt.Fprintf(&b, "func f%d() {}\n", i)
	}
	b.WriteString("func long(" + strings.Repeat("a int, ", 200) + ") {}\n")
	text := outlineOf(t, "many.go", b.String())
	if strings.Count(text, "\nfunc")+strings.Count(text, ": func") < maxOutlineEntries {
		t.Errorf("fewer entries than the cap:\n%.300s", text)
	}
	if !strings.Contains(text, "first 300 entries of 351") {
		t.Errorf("cap not reported:\n%s", text[len(text)-200:])
	}

	text = outlineOf(t, "long.go", "func long("+strings.Repeat("a int, ", 200)+") {}\n")
	if len(text) > 400 || !strings.Contains(text, "…") {
		t.Errorf("signature not clipped (%d bytes)", len(text))
	}
}

func TestOutlineUnknownAndBinaryAndMissing(t *testing.T) {
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "a.xyz"), []byte("hello\n"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "b.go"), []byte("func\x00\n"), 0o644)

	for _, name := range []string{"a.xyz", "missing.go"} {
		res, _, _ := ReadFile(context.Background(), nil, ReadInput{Path: name, Outline: true}, root)
		if !res.IsError {
			t.Errorf("%s: expected an error", name)
		}
	}
	text, _ := readText(t, root, ReadInput{Path: "b.go", Outline: true})
	if !strings.Contains(text, "binary") {
		t.Errorf("binary file not reported: %s", text)
	}

	// A file with nothing to list says so instead of returning nothing.
	text = outlineOf(t, "empty.go", "// just a comment\n")
	if !strings.Contains(text, "no declarations") {
		t.Errorf("got %q", text)
	}

	// metadataOnly wins over outline.
	text, _ = readText(t, root, ReadInput{Path: "b.go", Outline: true, MetadataOnly: true})
	if strings.Contains(text, "[outline:") {
		t.Errorf("metadataOnly returned an outline: %s", text)
	}
}

func TestOutlineInABatchOfPaths(t *testing.T) {
	root := t.TempDir()
	_ = os.WriteFile(filepath.Join(root, "a.go"), []byte("func A() {}\n"), 0o644)
	_ = os.WriteFile(filepath.Join(root, "b.py"), []byte("def b(): pass\n"), 0o644)
	text, _ := readText(t, root, ReadInput{Paths: []string{"a.go", "b.py", "c.xyz"}, Outline: true})
	for _, want := range []string{"=== a.go ===", "1: func A()", "=== b.py ===", "1: def b()", "=== c.xyz === error"} {
		if !strings.Contains(text, want) {
			t.Errorf("batch outline lacks %q:\n%s", want, text)
		}
	}
}
