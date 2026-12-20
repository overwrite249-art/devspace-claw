package tools

import (
	"strings"
	"testing"
)

// Every room line, notice and ledger entry shows a command through
// clipCommand: its secrets are masked before the cut, so a cut never leaves
// half a secret (TODO #1003).
func TestClipCommandMasksBeforeItCuts(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"GITHUB_TOKEN=ghp_abc make check", "GITHUB_TOKEN=*** make check"},
		{strings.Repeat("a", 50) + " --password=hunter22hunter22", strings.Repeat("a", 50) + " --passwo…"},
		{"go test ./...", "go test ./..."},
	} {
		if got := clipCommand(c.in); got != c.want {
			t.Errorf("clipCommand(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
