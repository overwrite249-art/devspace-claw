package tools

import (
	"slices"
	"strings"
	"testing"
)

// TestLineSinkBoundsOutputWithoutNewlines: a progress bar or a binary stream
// may never print a newline; the unfinished line must not grow past the cap.
func TestLineSinkBoundsOutputWithoutNewlines(t *testing.T) {
	sink := &lineSink{}
	chunk := []byte(strings.Repeat("x", 64*1024))
	for range 48 { // 3 MiB
		_, _ = sink.Write(chunk)
	}

	sink.mu.Lock()
	held := sink.held + len(sink.partial)
	sink.mu.Unlock()
	if held > maxJobOutputBytes+maxJobLineBytes {
		t.Fatalf("the sink holds %d bytes of a stream without newlines, want at most %d", held, maxJobOutputBytes+maxJobLineBytes)
	}
	if _, _, total, dropped := sink.snapshot(1, 0); total == 0 || dropped == 0 {
		t.Errorf("total = %d, dropped = %d; the stream must be kept as lines with the oldest dropped", total, dropped)
	}
}

// TestLineSinkShowsCarriageReturnProgress: a progress bar redraws one line
// with lone CRs; like a terminal, the sink keeps what was drawn last, and a
// line still being drawn is shown without being counted.
func TestLineSinkShowsCarriageReturnProgress(t *testing.T) {
	sink := &lineSink{}
	_, _ = sink.Write([]byte("start\n10%\r20%\r30%"))

	lines, next, total, _ := sink.snapshot(1, 0)
	if want := []string{"start", "30%"}; !slices.Equal(lines, want) {
		t.Fatalf("lines = %q, want %q", lines, want)
	}
	if total != 1 || next != 2 {
		t.Errorf("total = %d, next = %d; the unfinished line must not be counted", total, next)
	}

	_, _ = sink.Write([]byte("\r100%\r\ndone\r\n"))
	lines, _, total, _ = sink.snapshot(next, 0)
	if want := []string{"100%", "done"}; !slices.Equal(lines, want) || total != 3 {
		t.Errorf("lines = %q (total %d), want %q (total 3)", lines, total, want)
	}
}

// TestLineSinkKeepsALineEndedByCRCRLF: tools that convert line endings twice
// print CR CR LF; the second CR is still the same line ending, not a redraw.
func TestLineSinkKeepsALineEndedByCRCRLF(t *testing.T) {
	sink := &lineSink{}
	_, _ = sink.Write([]byte("a\r\r\nb\n"))
	if lines, _, _, _ := sink.snapshot(1, 0); !slices.Equal(lines, []string{"a", "b"}) {
		t.Errorf("lines = %q, want [a b]", lines)
	}
}
