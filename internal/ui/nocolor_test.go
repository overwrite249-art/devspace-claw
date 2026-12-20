package ui

import (
	"strings"
	"testing"
)

// NO_COLOR turns colour off and nothing else (no-color.org): on a terminal the
// symbols and frames stay. It gave the "ok / !! / xx" and +---+ of piped
// output (T3). TERM=dumb still gets plain ASCII.
func TestNoColorKeepsTheSymbols(t *testing.T) {
	env := func(pairs ...string) func(string) string {
		return func(key string) string {
			for i := 0; i+1 < len(pairs); i += 2 {
				if pairs[i] == key {
					return pairs[i+1]
				}
			}
			return ""
		}
	}
	print := func(p *Printer, b *strings.Builder) string {
		p.OK("fine")
		p.Fail("broken")
		p.Box("framed")
		return b.String()
	}
	var b strings.Builder
	got := print(newFor(&b, true, "linux", env("NO_COLOR", "1")), &b)
	if strings.Contains(got, "\x1b") || !strings.Contains(got, "\u2714") || !strings.Contains(got, "\u2716") || !strings.Contains(got, "\u256D") {
		t.Errorf("NO_COLOR on a terminal: %q", got)
	}
	b.Reset()
	got = print(newFor(&b, true, "linux", env("TERM", "dumb")), &b)
	if strings.Contains(got, "\x1b") || !strings.Contains(got, "  ok  fine") || !strings.Contains(got, "+--") {
		t.Errorf("TERM=dumb: %q", got)
	}
	b.Reset()
	got = print(newFor(&b, false, "linux", env()), &b)
	if strings.Contains(got, "\x1b") || !strings.Contains(got, "  xx  broken") {
		t.Errorf("piped: %q", got)
	}
	b.Reset()
	got = print(newFor(&b, true, "linux", env()), &b)
	if !strings.Contains(got, "\x1b[") || !strings.Contains(got, "\u2714") {
		t.Errorf("a terminal: %q", got)
	}
}

// On Windows, the terminals that show UTF-8 get the symbols: Windows Terminal,
// VS Code's, ConEmu, and mintty (Git Bash), which sets TERM; the old console
// keeps ASCII (T16).
func TestWindowsTerminalsThatShowUnicodeGetIt(t *testing.T) {
	for _, c := range []struct {
		key, value string
		want       bool
	}{
		{"WT_SESSION", "x", true},
		{"TERM_PROGRAM", "vscode", true},
		{"ConEmuANSI", "ON", true},
		{"TERM", "xterm-256color", true},
		{"", "", false},
	} {
		get := func(key string) string {
			if key == c.key {
				return c.value
			}
			return ""
		}
		if got := unicodeFor("windows", get); got != c.want {
			t.Errorf("%s=%s: unicode %v", c.key, c.value, got)
		}
	}
	if !unicodeFor("linux", func(string) string { return "" }) {
		t.Error("linux without symbols")
	}
}
