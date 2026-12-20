package tools

import (
	"fmt"
	"unicode/utf8"
)

// maxMatchLineBytes bounds one line of search output. A minified bundle or a
// data file can hold a single line of megabytes, and one such match would
// otherwise fill the whole context window.
const maxMatchLineBytes = 400

// clipLine shortens an over-long line at a character boundary and says how
// much was cut.
func clipLine(s string) string {
	if len(s) <= maxMatchLineBytes {
		return s
	}
	// A line only a few bytes over the limit is shorter than the look-ahead.
	cut := clipPoint(s[:min(len(s), maxMatchLineBytes+utf8.UTFMax-1)], maxMatchLineBytes)
	return s[:cut] + clipMarker(len(s)-cut)
}

// clipLineBytes is clipLine for a scanner buffer. Only the kept prefix is
// copied, so a huge line costs no more than a short one.
func clipLineBytes(b []byte) string {
	if len(b) <= maxMatchLineBytes {
		return string(b)
	}
	head := b[:min(len(b), maxMatchLineBytes+utf8.UTFMax-1)]
	cut := 0
	for cut = maxMatchLineBytes; cut > 0 && !utf8.RuneStart(head[cut]); cut-- {
	}
	return string(b[:cut]) + clipMarker(len(b)-cut)
}

func clipPoint(head string, at int) int {
	for at > 0 && !utf8.RuneStart(head[at]) {
		at--
	}
	return at
}

func clipMarker(omitted int) string {
	return fmt.Sprintf(" …[+%d B]", omitted)
}
