package tools

import (
	"strings"
	"testing"
)

// TestLineReaderCutsOnlyLinesLongerThanTheLimit: the terminator is not part of
// the line, so a line of exactly maxReadLineBytes is whole, with LF or CRLF,
// and a cut CRLF line has no CR before its marker.
func TestLineReaderCutsOnlyLinesLongerThanTheLimit(t *testing.T) {
	full := strings.Repeat("a", maxReadLineBytes)
	tests := []struct {
		name        string
		input       string
		want        string
		wantClipped bool
	}{
		{"limit, LF", full + "\n", full, false},
		{"limit, CRLF", full + "\r\n", full, false},
		{"limit - 1, CRLF", full[1:] + "\r\n", full[1:], false},
		{"limit, no terminator", full, full, false},
		{"limit + 1, LF", full + "b\n", full + clipMarker(1), true},
		{"limit + 1, CRLF", full + "b\r\n", full + clipMarker(1), true},
		{"limit + 2, CRLF", full + "bc\r\n", full + clipMarker(2), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, clipped, err := newLineReader(strings.NewReader(tt.input)).next(true)
			if err != nil {
				t.Fatal(err)
			}
			if clipped != tt.wantClipped {
				t.Errorf("clipped = %v, want %v", clipped, tt.wantClipped)
			}
			if got != tt.want {
				t.Errorf("line ends %q (%d bytes), want %q (%d bytes)", tail(got), len(got), tail(tt.want), len(tt.want))
			}
		})
	}
}

func tail(s string) string {
	return s[max(0, len(s)-20):]
}
