package server

import (
	"strings"
	"unicode/utf8"

	"mcp_coder/internal/redact"
)

// pageCommandLength is how much of a command the page shows.
const pageCommandLength = 120

// pageCommand is a job's command as the chat page shows it: secrets masked,
// on one line cut at pageCommandLength runes.
func pageCommand(command string) string {
	return singleLineText(redact.Command(command), pageCommandLength)
}

// singleLineText is text on one line, cut to n bytes with "..." at a rune
// boundary.
func singleLineText(text string, n int) string {
	flat := strings.Join(strings.Fields(text), " ")
	if len(flat) <= n {
		return flat
	}
	cut := max(0, n-3)
	for cut > 0 && !utf8.RuneStart(flat[cut]) {
		cut--
	}
	return flat[:cut] + "..."
}
