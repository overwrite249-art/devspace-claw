package server

import (
	"strings"
	"testing"
	"time"
)

// The Agents tab says what each agent does: "running bash · 3m 36s" while a
// call is in flight, "idle for 3m 36s" since its last call ended otherwise.
// It said "last call 3m 36s ago", which read like a final call, and an agent
// inside a long command looked gone while it worked (Mike).
func TestChatAgentsTabSaysWhatEachDoes(t *testing.T) {
	type agentCase struct {
		Agent   map[string]string   `json:"agent"`
		Working []map[string]string `json:"working"`
		Want    string              `json:"want"`
	}
	at := "2026-12-05T18:00:00Z"
	cases := []agentCase{
		{map[string]string{"name": "Zeus", "seen": "2026-12-05T17:50:00Z"}, []map[string]string{{"agent": "Zeus", "tool": "bash", "started": "2026-12-05T17:56:24Z"}}, "running bash · 3m 36s"},
		{map[string]string{"name": "Zeus", "seen": "2026-12-05T17:59:00Z"}, []map[string]string{{"agent": "Hermes", "tool": "bash", "started": "2026-12-05T17:00:00Z"}, {"agent": "Zeus", "tool": "chat", "summary": "waiting for your message", "started": "2026-12-05T17:59:48Z"}}, "waiting for messages · 12s"},
		{map[string]string{"name": "Zeus", "seen": "2026-12-05T17:56:24Z"}, []map[string]string{{"agent": "Hermes", "tool": "bash", "started": "2026-12-05T17:00:00Z"}}, "idle for 3m 36s"},
		{map[string]string{"name": "Zeus"}, nil, "no call since the server started"},
	}
	var got []string
	runChatJS(t, "// ---- Small helpers", "// ---- Messages", "const state = { skew: 0 };", `
const at = Date.parse("`+at+`");
process.stdout.write(JSON.stringify(input.map((c) => agentState(c.agent, c.working || [], at))));
`, cases, &got)
	for i, c := range cases {
		if i >= len(got) || got[i] != c.Want {
			t.Errorf("case %d: %q, want %q", i, got, c.Want)
		}
	}

	// The rows are rebuilt only when the list changes to the half minute,
	// but the times they tick from are always the newest.
	data, err := chatUI.ReadFile("chatui/chat.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "if (key === state.agentKey) { state.agents = agents; return; }") {
		t.Error("a call that ended within the same half minute leaves the tab counting from its start")
	}

	// Idle counts from the end of the last call: Seen, set when a call
	// starts, moves again when it ends.
	srv, _ := chatServer(t)
	store := srv.chat.store
	if _, _, err := store.Join("Zeus", ""); err != nil {
		t.Fatal(err)
	}
	seen := func() time.Time {
		for _, a := range store.Agents() {
			if a.Name == "Zeus" {
				return a.Seen
			}
		}
		return time.Time{}
	}
	end := newActivity(store).begin("bash", "", "agent", "Zeus")
	started := seen()
	// Until the clock has moved past it: on Windows the wall clock ticks
	// every 0.5 to 15.6 ms, so a short fixed sleep could end the call in the
	// same tick it started (Circe).
	for !time.Now().After(started.Add(20 * time.Millisecond)) {
		time.Sleep(time.Millisecond)
	}
	end(false)
	if !seen().After(started) {
		t.Errorf("Seen stayed at %v after the call ended", started)
	}
}
