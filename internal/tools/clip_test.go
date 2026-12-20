package tools

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// Lines just over the limit are shorter than the look-ahead for a character
// boundary; clipping one crashed the whole server.
func TestClipLineNearTheLimit(t *testing.T) {
	for extra := 0; extra <= 8; extra++ {
		for _, fill := range []string{"a", "é", "€", "😀"} {
			line := strings.Repeat(fill, (maxMatchLineBytes+extra)/len(fill)+1)
			for _, clip := range []func(string) string{clipLine, func(s string) string { return clipLineBytes([]byte(s)) }} {
				got := clip(line)
				if len(line) <= maxMatchLineBytes {
					if got != line {
						t.Errorf("a %d-byte line was changed", len(line))
					}
					continue
				}
				kept, _, found := strings.Cut(got, " …[+")
				if !found || len(kept) > maxMatchLineBytes || !utf8.ValidString(kept) || !strings.HasPrefix(line, kept) {
					t.Errorf("%q x %d bytes: clipped to %q", fill, len(line), got)
				}
			}
		}
	}
}
