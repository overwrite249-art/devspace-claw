package ui

import (
	"strings"
	"testing"
)

// Text from a chat message is printed on the server's terminal and by
// mcp-coder chat log, where an escape sequence in it would run: clear the
// screen, retitle the window, write the clipboard (OSC 52), hide or overwrite
// lines. Printable shows each control character instead, and keeps line
// breaks and tabs.
func TestPrintableDefusesControlCharacters(t *testing.T) {
	in := "done\x1b[2J\x1b[H\x1b]0;pwned\a \x1b]52;c;aGk=\a\x1b[8mhidden \u009b31m \x9b31m del\x7f nul\x00 cr\rover\r\nnext\tcol\n"
	got := Printable(in)
	for _, r := range got {
		if r != '\n' && r != '\t' && (r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f)) {
			t.Fatalf("control %U left in %q", r, got)
		}
	}
	for _, want := range []string{"done␛[2J␛[H␛]0;pwned␇", "␛[8mhidden", "\uFFFD31m \uFFFD31m", "del␡", "nul␀", "cr␍over\nnext\tcol\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("Printable(...) = %q, want %q in it", got, want)
		}
	}
	// A bidi control can reorder what follows it, so a line could read as
	// another one (the Trojan Source trick) (Circe F7b, TODO #56).
	if got := Printable("ok \u202Edlrow\u202C and \u2066x\u2069 \u200Fy"); strings.ContainsAny(got, "\u202E\u202C\u2066\u2069\u200F") || strings.Count(got, "\uFFFD") != 5 {
		t.Errorf("bidi controls: %q", got)
	}
	if plain := "plain text, ünïcode ✓\n\ttabbed"; Printable(plain) != plain {
		t.Errorf("plain text changed: %q", Printable(plain))
	}
}
