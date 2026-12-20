package server

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// The day bar (TODO #373) says "everyone is off" once the lead signed off too,
// not "everyone but the lead is off" (TODO #442); its words stay short enough
// for a phone, the names of who signed off in its title (TODO #445).
func TestTheDayBarSaysEveryoneIsOff(t *testing.T) {
	stopped, handoff := "2026-12-09T13:59:00Z", "2026-12-09T14:00:00Z"
	cases := []map[string]any{
		{"lead": "Zeus", "day": map[string]any{"stopped": stopped, "signedOff": []string{"Athena", "Hermes", "Iris", "Zeus"}, "handoff": "x", "handoffAt": handoff}},
		{"lead": "Zeus", "day": map[string]any{"stopped": stopped, "signedOff": []string{"Athena", "Hermes", "Iris"}}},
		{"lead": "Zeus", "day": map[string]any{"stopped": stopped, "signedOff": []string{"Athena"}, "stillOn": []string{"Hermes", "Iris"}}},
		{"lead": "Zeus", "day": map[string]any{"signedOff": []string{"Athena", "Hermes"}}},
	}
	var got []struct{ Text, Title string }
	runChatJS(t, "// ---- Small helpers", "// ---- Notices", "const state = { skew: 0 };", `
process.stdout.write(JSON.stringify(input.map((c) => dayLine(c.day, c.lead))));
`, cases, &got)
	if len(got) != len(cases) {
		t.Fatalf("got %d lines for %d days", len(got), len(cases))
	}
	if all := got[0]; !strings.Contains(all.Text, "everyone is off") || strings.Contains(all.Text, "but the lead") || !strings.Contains(all.Text, "hand-off ") {
		t.Errorf("everyone incl. the lead off: %q", all.Text)
	}
	if got[0].Title != "Signed off: Athena, Hermes, Iris, Zeus" || strings.Contains(got[0].Text, "Athena") {
		t.Errorf("the names belong in the title, not the words: %q / %q", got[0].Text, got[0].Title)
	}
	if utf8.RuneCountInString(got[0].Text) > 56 {
		t.Errorf("the words do not fit a phone's line or two: %q", got[0].Text)
	}
	if !strings.Contains(got[1].Text, "everyone but the lead is off") {
		t.Errorf("the lead still on: %q", got[1].Text)
	}
	if !strings.Contains(got[2].Text, "still on: Hermes, Iris · 1 off") {
		t.Errorf("two still on: %q", got[2].Text)
	}
	if !strings.Contains(got[3].Text, "2 signed off, taken back with join any") || got[3].Title != "Signed off: Athena, Hermes" {
		t.Errorf("resumed with two signed off: %q / %q", got[3].Text, got[3].Title)
	}
}

// A signed-off agent's chip says "off" with no idle timer, after the idle
// ones (TODO #443).
func TestTheStripShowsWhoSignedOff(t *testing.T) {
	input := map[string]any{
		"at": "2026-12-09T14:00:00Z",
		"agents": []map[string]string{
			{"name": "Athena", "seen": "2026-12-09T13:59:50Z"},
			{"name": "Hermes", "seen": "2026-12-09T13:59:00Z"},
		},
		"off": []string{"Athena"},
	}
	var got [][2]string
	runChatJS(t, "// ---- Small helpers", "// ---- Notices", "const state = { skew: 0 };", `
process.stdout.write(JSON.stringify(chipsOf(input.agents, [], Date.parse(input.at), [], [], input.off).map((c) => [c.name, c.label])));
`, input, &got)
	if want := [][2]string{{"Hermes", "idle 1m"}, {"Athena", "off"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("chips %v, want %v", got, want)
	}
	css, script := chatAsset(t, "chat.css"), chatAsset(t, "chat.js")
	if rule := cssBlock(css, ".dot.off"); !strings.Contains(rule, "border: 1px solid") {
		t.Errorf("a signed-off chip's dot is not hollow: %q", rule)
	}
	if !strings.Contains(script, "(state.day && state.day.signedOff) || []") {
		t.Error("the strip is not told who signed off")
	}
}

// The Stop dialogs (TODO #444): the question is the heading, the page under
// them is dimmed, the answer that ends the day is filled; on a phone the day
// bar's words take their own line (TODO #445).
func TestTheStopDialogsLookLikeAQuestion(t *testing.T) {
	css, script := chatAsset(t, "chat.css"), chatAsset(t, "chat.js")
	if rule := cssBlock(css, ".day-dialog .msg-dialog-head"); !strings.Contains(rule, "font-size: 17px") || !strings.Contains(rule, "color: var(--text)") {
		t.Errorf("the Stop dialog's title is not a heading: %q", rule)
	}
	// Two classes: .msg-dialog's own width and backdrop come later in the file with one (TODO #552).
	if rule := cssBlock(css, ".msg-dialog.day-dialog::backdrop"); !strings.Contains(rule, "rgba(0, 0, 0, .6)") {
		t.Errorf("no darker dim behind the Stop dialog: %q", rule)
	}
	if rule := cssBlock(css, ".msg-dialog.day-dialog"); !strings.Contains(rule, "min(480px") {
		t.Errorf("the Stop dialog keeps .msg-dialog's 720 px: %q", rule)
	}
	if !strings.Contains(script, "$(\"dayYes\").classList.toggle(\"solid\", step === 1)") || cssBlock(css, ".day-buttons .ghost.danger.solid") == "" {
		t.Error("the second step's answer is not filled")
	}
	if !strings.Contains(css, "@media (max-width: 600px) { .day-text { flex-basis: 100%; } }") {
		t.Error("on a phone the day bar's words share a line with its buttons")
	}
}
