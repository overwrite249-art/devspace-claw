package ui

import (
	"strings"
	"testing"
)

func TestPipedOutputIsPlainASCII(t *testing.T) {
	var b strings.Builder
	p := New(&b) // not a terminal
	if p.Colored() {
		t.Fatal("a strings.Builder was treated as a terminal")
	}
	p.Title("MCP_CODER", "dev")
	p.Section("Server")
	p.Rows(Row{"Listening", "http://127.0.0.1:7676"}, Row{"Roots", "/a"}, Row{"", "/b"})
	p.OK("shell %s", "bash")
	p.Warn("careful")
	p.Fail("broken")
	p.Note("fyi")
	p.Step("working")
	p.Detail("more")
	p.Command("mcp-coder serve")
	p.Table([]string{"key", "value"}, [][]string{{"port", "7676"}, {"host", "127.0.0.1"}})
	p.Box("one", "", "three")

	out := b.String()
	if strings.Contains(out, "\x1b") {
		t.Errorf("escape codes in piped output: %q", out)
	}
	for _, r := range out {
		if r > 127 {
			t.Fatalf("non-ASCII %q in piped output:\n%s", r, out)
		}
	}
	for _, want := range []string{
		"MCP_CODER  dev", "Server", "  Listening  http://127.0.0.1:7676", "  Roots      /a", "             /b",
		"  ok  shell bash", "  !!  careful", "  xx  broken", "  *  fyi", "  >  working",
		"      more", "      $ mcp-coder serve", " key   value", " port  7676", "+------", "|  one",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestStyledOutputKeepsAlignmentAndResets(t *testing.T) {
	var b strings.Builder
	p := Styled(&b, true)
	p.OK("done")
	p.Rows(Row{"a", "1"}, Row{"long", "2"})
	p.Box("x")
	out := b.String()
	if !strings.Contains(out, "\x1b[32m\u2714\x1b[0m") {
		t.Errorf("no green check mark: %q", out)
	}
	if strings.Count(out, "\x1b[0m") < strings.Count(out, "\x1b[")/2 {
		t.Errorf("styles are not closed: %q", out)
	}
	if !strings.Contains(out, "\u256D") {
		t.Errorf("no rounded box: %q", out)
	}
}

func TestStyleHelpersReturnTextWhenPlain(t *testing.T) {
	p := New(&strings.Builder{})
	if p.Bold("x") != "x" || p.Bad("y") != "y" || p.Dim("") != "" {
		t.Error("plain printer changed the text")
	}
}
