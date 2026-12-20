package ui

import (
	"strings"
	"testing"
)

// visible is a line as wide as a terminal shows it: escape codes take no room.
func visible(line string) int {
	return visibleWidth(line)
}

// Output fits an 80-column terminal: a value too long for its row wraps under
// itself, a detail under its indent, a paragraph at two spaces, and no word
// is cut, so a path stays whole. Long rows ran past the edge, and the
// terminal folded them back to column 0 (T6).
func TestLongLinesWrapAtEightyColumns(t *testing.T) {
	long := "external engines: rg 16.0.0, fd 10.5.2, jq jq-1.8.2 (missing: tokei, ast-grep) and a few more words to wrap"
	path := "/home/someone/" + strings.Repeat("deep/", 20) + "file.txt"
	for _, styled := range []bool{false, true} {
		var b strings.Builder
		p := New(&b)
		if styled {
			p = Styled(&b, true)
		}
		p.Rows(Row{"Engines", long}, Row{"Path", path}, Row{"", "short"})
		p.Detail("%s", long+" "+long)
		p.Warn("%s", long)
		p.Para("%s %s", long, long)
		p.Command("mcp-coder config set %s", strings.Repeat("x", 90))
		out := b.String()
		lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
		for _, line := range lines {
			if visible(line) > 80 && !strings.Contains(line, path) && !strings.Contains(line, "mcp-coder config set") {
				t.Errorf("styled=%v: %d columns: %q", styled, visible(line), line)
			}
		}
		plain := stripStyle(out)
		if !strings.Contains(plain, path) {
			t.Errorf("styled=%v: the path was cut:\n%s", styled, plain)
		}
		// Continuations line up under where their text began.
		// "  Engines  " is 11 columns: the second line starts there.
		if !strings.Contains(plain, "\n"+strings.Repeat(" ", 11)+"ast-grep)") {
			t.Errorf("styled=%v: a wrapped row does not continue under its value:\n%s", styled, plain)
		}
		if strings.Join(strings.Fields(plain), " ") == "" || !strings.Contains(strings.Join(strings.Fields(plain), " "), long) {
			t.Errorf("styled=%v: words were lost:\n%s", styled, plain)
		}
	}
}
