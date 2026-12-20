package server

import (
	"reflect"
	"strings"
	"testing"
)

// The page as the #1002 mock (TODO #1203, Mike #39567): the queue is rows a phone can read, not a
// tooltip (d8), first in line first; an agent's row in the Now column says what it is on (d6): the lead
// 'lead', an item, 'queued' while its slot waits, 'signed off'.
func TestTheNowColumnShowsTheQueueAndWhatEachAgentIsOn(t *testing.T) {
	type row struct {
		Who string `json:"who"`
		Tag string `json:"tag"`
		Sub string `json:"sub"`
	}
	var got struct {
		Queue  []row    `json:"queue"`
		Agents []string `json:"agents"`
	}
	input := map[string]any{
		"at": "2026-12-13T07:00:00Z",
		"agents": []map[string]any{
			{"name": "Zeus", "lead": true, "item": "#1"},
			{"name": "Hermes", "item": "#984"},
			{"name": "Leto", "item": "#988"},
			{"name": "Hestia"},
		},
		"activity": map[string]any{
			"waiting": []map[string]any{{"agent": "Leto", "on": "slot_44", "queued": true}},
			"machine": map[string]any{
				"totalMb": 16384, "freeMb": []int{8192},
				"slots": []map[string]any{
					{"id": 44, "class": "heavy", "state": "queued", "agent": "Leto", "item": "988", "since": "2026-12-13T06:57:00Z", "lane": "build"},
					{"id": 45, "class": "quiet", "state": "queued", "agent": "Gaia", "item": "#992", "since": "2026-12-13T06:58:00Z", "expect": "about 2 min"},
				},
			},
		},
	}
	runChatJS(t, "// ---- Small helpers", "// ---- Notices", "const state = { skew: 0 };", `
state.agents = input.agents;
const at = Date.parse(input.at);
const chips = [
  { name: "Zeus", state: "running", label: "running bash 1m" },
  { name: "Hermes", state: "running", label: "running bash 2m" },
  { name: "Leto", state: "waiting", label: "waits on slot_44 3m" },
  { name: "Hestia", state: "off", label: "off" },
];
const n = nowOf(input.activity, chips, at);
process.stdout.write(JSON.stringify({ queue: n.queue.map((q) => ({ who: q.who, tag: q.tag, sub: q.sub })), agents: n.agents.map((a) => a.name + " " + a.what) }));
`, input, &got)
	wantQueue := []row{
		{"Leto #988", "3m", "build · next"},
		{"Gaia #992", "2m", "quiet · #2 in line · about 2 min"},
	}
	if !reflect.DeepEqual(got.Queue, wantQueue) {
		t.Errorf("queue\n%+v\nwant\n%+v", got.Queue, wantQueue)
	}
	wantAgents := []string{"Zeus lead", "Hermes #984", "Leto #988 queued", "Hestia signed off"}
	if !reflect.DeepEqual(got.Agents, wantAgents) {
		t.Errorf("agents %q, want %q", got.Agents, wantAgents)
	}
}

// The log as the mock draws it (TODO #1203): an agent's message is its letter, name, '→ you' and the
// time over plain text (d3); the user's is a bubble with its time and 'seen' inside (d2); notices of either
// kind fold together from two in a row (d1); the unread line counts (d4); Stop says 'Stop for today…' (d7).
func TestTheLogLooksLikeTheMock(t *testing.T) {
	css, page, script := chatAsset(t, "chat.css"), chatAsset(t, "index.html"), chatAsset(t, "chat.js")
	for _, want := range []string{
		`const av = make("div", "av", (agentLabel(m) || "?").slice(0, 1).toUpperCase());`,
		`else if (m.from === "agent" && (!rooms() || m.agent === leadName())) { meta.append(make("span", "to", "→ you"));`,
		`run.length >= 2 || (run.length === 1 && run[0].classList.contains("room"))`, // a lone job event opens too
		`t.append(at, " · ", ticks(m));`,
		`span.textContent = "seen";`,
		`const foldKind = (e) => e.classList.contains("note") ? "note" : "";`,
		`frag.append(make("div", "unread-line", n + " new"));`,
		`$("tabAgents").hidden = true;`,
		`$("agentsOpen").onclick = () => showPanel("agents");`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("chat.js lacks %s", want)
		}
	}
	for _, want := range []string{
		`id="todoAddOpen"`, // adding behind a + (v1)
		`<form id="todoForm" class="add-row" autocomplete="off" hidden>`,
		`id="searchOpen" class="icon search-toggle"`, // the phone's search an icon (v3)
	} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html lacks %s", want)
		}
	}
	for _, want := range []string{
		`const num = make("span", "item-num", "#" + item.id);`, // the row's number column (v1)
		`row.append(num, body, tools);`,
		`const holder = item.owner || item.agent || (item.by === "user" ? "you" : "nobody");`, // who has it (Leto n5)
		`n.agents.length + (n.agents.length === 1 ? " agent" : " agents")`,                    // MACHINE's count (v4)
	} {
		if !strings.Contains(script, want) {
			t.Errorf("chat.js lacks %s", want)
		}
	}
	if strings.Contains(script, "if (x && !x.nameless) tint(b, x.name);") {
		t.Error("the Now column's agent names are drawn in their hue; the mock's are in the text colour (v2)")
	}
	if !strings.Contains(page, ">Stop for today…</button>") {
		t.Error("the header's Stop does not say 'Stop for today…'")
	}
	for _, tc := range []struct{ selector, want string }{
		{".msg.agent", "grid-template-columns: 32px minmax(0, 1fr)"},
		{".msg.agent .bubble, .msg.named .bubble, .msg.aside .bubble, .log.team .msg.aside .bubble", "border: 0"},
		{".msg.user .bubble", "max-width: 70ch"},
		{".note.room", "text-overflow: ellipsis"},
		{".msg.agent > .av", "color: var(--av-ink)"}, // dark ink on the dark theme's light hues, white on the light theme's dark ones (Leto a2)
	} {
		if rule := cssBlock(css, tc.selector); !strings.Contains(rule, tc.want) {
			t.Errorf("%s lacks %q: %q", tc.selector, tc.want, rule)
		}
	}
}
