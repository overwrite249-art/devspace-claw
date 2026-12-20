package server

import (
	"reflect"
	"strings"
	"testing"
)

// The header (Mike #22823, TODO #867): the jobs, the queue and the machine
// on a line of their own above the agents' chips, so they show without a
// scroll; the chips fold to a line of counts; nothing is laid out again
// under the mouse, so a tooltip can be read; and the machine's tooltip lists
// every big build folder of the open workspaces, not only cargo's target/.
func TestTheHeaderKeepsJobsInViewAndStillUnderTheMouse(t *testing.T) {
	type order struct {
		Ranked []string `json:"ranked"`
		Shown  []string `json:"shown"`
		Keep   bool     `json:"keep"`
	}
	type input struct {
		Orders  []order          `json:"orders"`
		Chips   []map[string]any `json:"chips"`
		Machine map[string]any   `json:"machine"`
	}
	var got struct {
		Orders  [][]string `json:"orders"`
		Summary string     `json:"summary"`
		One     string     `json:"one"`
		Title   string     `json:"title"`
	}
	runChatJS(t, "// ---- Small helpers", "// ---- Notices", "const state = { skew: 0 };", `
process.stdout.write(JSON.stringify({
  orders: input.orders.map((o) => chipOrder(o.ranked, o.shown, o.keep)),
  summary: agentsSummary(input.chips),
  one: agentsSummary(input.chips.slice(0, 1)),
  title: machineTitle(input.machine),
}));
`, input{
		Orders: []order{
			{Ranked: []string{"Iris", "Zeus", "Leto"}, Shown: []string{"Zeus", "Leto", "Iris"}, Keep: false},
			{Ranked: []string{"Iris", "Zeus", "Leto", "Gaia"}, Shown: []string{"Zeus", "Hermes", "Leto", "Iris"}, Keep: true},
			{Ranked: []string{"Iris", "Zeus"}, Shown: nil, Keep: true},
		},
		Chips: []map[string]any{
			{"name": "Zeus", "state": "running"}, {"name": "Leto", "state": "running"},
			{"name": "Iris", "state": "waiting"}, {"name": "Gaia", "state": "off"},
		},
		Machine: map[string]any{
			"board": "free 8.3 of 15.9 GB, commit 52%",
			"lanes": "merge: idle; build A: Artemis #978 3 min; build B: idle; queue: empty",
			"disks": []map[string]any{{"name": "C:", "freeGb": 79, "sizeGb": 476}},
			"targets": []map[string]any{
				{"worktree": "kiri-wt/leto-inplace", "folder": "build", "sizeGb": 6.2},
				{"worktree": "neiro-wt/seed", "folder": "target", "sizeGb": 15.8, "done": true},
			},
		},
	}, &got)
	want := [][]string{
		{"Iris", "Zeus", "Leto"},         // not pointed at: the ranked order
		{"Zeus", "Leto", "Iris", "Gaia"}, // pointed at: as shown, Hermes gone, Gaia at the end
		{"Iris", "Zeus"},                 // nothing shown yet
	}
	if !reflect.DeepEqual(got.Orders, want) {
		t.Errorf("chip orders %v, want %v", got.Orders, want)
	}
	if got.Summary != "4 agents: 2 running, 1 waiting, 1 off" || got.One != "1 agent: 1 running" {
		t.Errorf("folded line %q / %q", got.Summary, got.One)
	}
	for _, line := range []string{
		"free 8.3 of 15.9 GB, commit 52%",
		"Lanes: merge: idle; build A: Artemis #978 3 min; build B: idle; queue: empty", // TODO #985
		"C: 79 of 476 GB free",
		"Build folders: 22.0 GB in 2",
		"  kiri-wt/leto-inplace/build 6.2 GB",
		"  neiro-wt/seed/target 15.8 GB (branch in main: delete it?)",
	} {
		if !strings.Contains(got.Title, line) {
			t.Errorf("the machine's tooltip lacks %q:\n%s", line, got.Title)
		}
	}

	// The Now column draws through those, keeping its elements (TODO #1002):
	// a row is made once and only its words change in place, a pointed-at
	// row keeps its title, the agents keep their order under the mouse, and
	// everything in it is text, never markup (Iris #31880).
	script := chatAsset(t, "chat.js")
	start := strings.Index(script, "function syncRows(box, rows)")
	end := strings.Index(script, "// A chip opens the Agents tab at its agent.")
	if start < 0 || end <= start {
		t.Fatal("chat.js has no syncRows … drawActivity block")
	}
	draw := script[start:end]
	for _, want := range []string{
		`if (e.dataset.shape !== shape) {`, // made again only when its shape changes
		`if (e.children[j].textContent !== (p.text || "")) e.children[j].textContent = p.text || "";`,
		`if (!e.matches(":hover") && e.title !== (r.title || "")) e.title = r.title || "";`,
		`const order = chipOrder(n.agents.map((x) => x.name), shown, agBody.matches(":hover") || agBody.contains(document.activeElement));`,
		`title: x.key === "ram" ? machineTitle(state.activity.machine) : ""`,
		`setText(strip.querySelector(".strip-text"), n.line || "Nothing running");`,
	} {
		if !strings.Contains(draw, want) {
			t.Errorf("the Now column's drawing lacks %q", want)
		}
	}
	if strings.Contains(draw, "innerHTML") {
		t.Error("the Now column sets markup: it carries agents' names, items and commands")
	}
	if n := strings.Count(draw, "replaceChildren("); n != 1 {
		t.Errorf("the Now column replaces rows whole %d times; only a row whose shape changed is made again", n)
	}
}
