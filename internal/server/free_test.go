package server

import (
	"reflect"
	"strings"
	"testing"
)

// On the strip a free agent's chip says "free 12m", after the busy and the
// waiting ones, before the idle (TODO #422).
func TestTheStripShowsAFreeAgent(t *testing.T) {
	input := map[string]any{
		"at": "2026-12-09T14:00:00Z",
		"agents": []map[string]string{
			{"name": "Orpheus", "seen": "2026-12-09T13:30:00Z"},
			{"name": "Gaia", "seen": "2026-12-09T13:59:00Z"},
			{"name": "Hermes", "seen": "2026-12-09T13:59:00Z"},
		},
		"working": []map[string]string{{"agent": "Hermes", "tool": "bash", "started": "2026-12-09T13:59:00Z"}},
		"free":    []map[string]string{{"agent": "Gaia", "since": "2026-12-09T13:48:00Z"}},
	}
	var got [][2]string
	runChatJS(t, "// ---- Small helpers", "// ---- Notices", "const state = { skew: 0 };", `
process.stdout.write(JSON.stringify(chipsOf(input.agents, input.working, Date.parse(input.at), [], input.free).map((c) => [c.name, c.label])));
`, input, &got)
	want := [][2]string{{"Hermes", "running bash 1m"}, {"Gaia", "free 12m"}, {"Orpheus", "idle 30m"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("chips %v, want %v", got, want)
	}
	if rule := cssBlock(chatAsset(t, "chat.css"), ".dot.free"); !strings.Contains(rule, "background") {
		t.Errorf("a free chip's dot has no colour: %q", rule)
	}
}

func isFree(fs []freeAgent, name string) bool {
	for _, f := range fs {
		if f.Agent == name {
			return true
		}
	}
	return false
}

func ptr[T any](v T) *T { return &v }

// lineWith is the first line of text holding part; empty when none does.
func lineWith(text, part string) string {
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, part) {
			return l
		}
	}
	return ""
}
