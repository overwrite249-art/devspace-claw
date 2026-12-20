package tools

import (
	"context"
	"testing"
)

// A caller whose name is its id (a client's name, a chat agent's) is named
// once, not "Builder (Builder)".
func TestCallerNameSaysANameOnce(t *testing.T) {
	cases := []struct{ id, label, want string }{
		{"Builder", "Builder", "Builder"},
		{"A rather long client name", "A rather long client name", "A rather long client name"},
		{"0123456789abcdef", "Claude", "Claude (0123456789ab)"},
		{"0123456789abcdef", "", "0123456789ab"},
		{"", "", "an unidentified caller"},
	}
	for _, c := range cases {
		if got := CallerName(WithAgent(context.Background(), c.id, c.label)); got != c.want {
			t.Errorf("CallerName(%q, %q) = %q, want %q", c.id, c.label, got, c.want)
		}
	}
}
