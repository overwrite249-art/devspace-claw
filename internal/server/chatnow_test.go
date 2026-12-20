package server

import (
	"reflect"
	"testing"
)

// The Now column's facts (TODO #1002, Mike #31816), each once: a row per lane
// (merge, build A, build B; quiet and light as they run), a free lane saying
// so, the queue in one line per lane group, the trains with a failed one
// marked, and the one line a narrow window shows, the failing train first.
// Until the server names a slot's lane (TODO #1003) a heavy for the merge is
// the merge lane and the others take build A, then B. A command shows only
// when the server marks it redacted (TODO #1003).
func TestTheNowColumnSaysEachFactOnce(t *testing.T) {
	type lane struct {
		Lane string `json:"lane"`
		Who  string `json:"who"`
		Tag  string `json:"tag"`
		Sub  string `json:"sub"`
		Busy bool   `json:"busy"`
	}
	type train struct {
		Name string `json:"name"`
		Tag  string `json:"tag"`
		Bad  bool   `json:"bad"`
		Sub  string `json:"sub"`
	}
	var got struct {
		Lanes   []lane         `json:"lanes"`
		Busy    int            `json:"busy"`
		Waiting string         `json:"waiting"`
		Trains  []train        `json:"trains"`
		Machine map[string]any `json:"machine"`
		Line    string         `json:"line"`
		Empty   string         `json:"empty"`
		Tunnel  string         `json:"tunnel"`
	}
	input := map[string]any{
		"at": "2026-12-13T07:00:00Z",
		"activity": map[string]any{
			"tunnel": map[string]any{"try": 2, "next": "2026-12-13T07:00:30Z"},
			"machine": map[string]any{
				"totalMb": 16384, "freeMb": []int{8192, 6144}, "cpu": 33.6,
				"slots": []map[string]any{
					{"id": 41, "class": "heavy", "state": "granted", "agent": "Zeus", "item": "merge", "since": "2026-12-13T06:56:00Z", "worktree": "kiri-wt/zeus-train", "command": "make -k check", "commandRedacted": true},
					{"id": 42, "class": "heavy", "state": "granted", "agent": "Hermes", "item": "984", "since": "2026-12-13T06:58:00Z", "worktree": "kiri-wt/hermes-984", "command": "TOKEN=abc ./build.cmd"},
					{"id": 43, "class": "light", "state": "granted", "agent": "Iris", "item": "#830", "since": "2026-12-13T06:59:50Z"},
					{"id": 44, "class": "heavy", "state": "queued", "agent": "Leto", "item": "988", "since": "2026-12-13T06:57:00Z"},
					{"id": 45, "class": "heavy", "state": "queued", "agent": "Gaia", "item": "992", "since": "2026-12-13T06:58:00Z"},
					{"id": 46, "class": "heavy", "state": "queued", "agent": "Circe", "item": "995", "since": "2026-12-13T06:59:00Z"},
				},
				"trains": []map[string]any{
					{"repo": "kiri", "train": 41, "state": "checking", "readies": []string{"R166", "R172"}},
					{"repo": "devspace-go", "train": 9, "state": "failed", "readies": []string{"R3"}, "reason": "go vet: chat.go:12"},
				},
			},
		},
	}
	runChatJS(t, "// ---- Small helpers", "// ---- Notices", "const state = { skew: 0 };", `
const at = Date.parse(input.at);
const n = nowOf(input.activity, [], at);
const none = nowOf({}, [{ name: "Zeus", state: "running" }], at);
process.stdout.write(JSON.stringify({
  lanes: n.lanes.map((r) => ({ lane: r.lane, who: r.who, tag: r.tag, sub: r.sub, busy: r.busy })),
  busy: n.busy, waiting: n.waiting,
  trains: n.trains.map((t) => ({ name: t.name, tag: t.tag, bad: t.bad, sub: t.sub })),
  machine: n.machine, line: n.line, empty: none.line,
  tunnel: n.warn.find((w) => w.key === "tunnel").text,
}));
`, input, &got)
	wantLanes := []lane{
		{"merge", "kiri · train 41", "checking 4m", "2 READY · Zeus · kiri-wt/zeus-train · make -k check", true},
		{"build A", "Hermes #984", "2m", "kiri-wt/hermes-984", true},
		{"build B", "free", "", "", false},
		{"light", "Iris #830", "10s", "", true},
	}
	if !reflect.DeepEqual(got.Lanes, wantLanes) {
		t.Errorf("lanes\n%+v\nwant\n%+v", got.Lanes, wantLanes)
	}
	if got.Busy != 2 {
		t.Errorf("%d of the three lanes busy, want 2 (a light run is not a lane's)", got.Busy)
	}
	if got.Waiting != "build 3 (Leto #988, Gaia #992, +1)" {
		t.Errorf("waiting %q", got.Waiting)
	}
	wantTrains := []train{{"train 41", "checking", false, ""}, {"train 9", "failed", true, "go vet: chat.go:12"}}
	if !reflect.DeepEqual(got.Trains, wantTrains) {
		t.Errorf("trains %+v, want %+v", got.Trains, wantTrains)
	}
	if !reflect.DeepEqual(got.Machine, map[string]any{"cpu": 34.0, "ram": 63.0, "ramText": "10.0/16.0 GB"}) {
		t.Errorf("machine %v", got.Machine)
	}
	if got.Line != "train 9 failed · 3 running · 3 queued · train 41 checking · CPU 34%" {
		t.Errorf("the one line %q", got.Line)
	}
	if got.Empty != "1 agent: 1 running" {
		t.Errorf("with no machine yet the line says %q, want the agents' counts", got.Empty)
	}
	if got.Tunnel != "tunnel try 2 in 30s" {
		t.Errorf("the tunnel's warning %q", got.Tunnel)
	}
}

// The merge lane names the train its check is (TODO #1220, Mike #40631): train
// numbers are one counter across repositories, so Calx's train 131, newer and
// queued behind it, must not label kiri's train 130 checking in kiri-wt/train;
// the count is the READYs that train merged. The one line names it too.
func TestTheMergeLaneNamesTheTrainItRuns(t *testing.T) {
	type lane struct {
		Lane string `json:"lane"`
		Who  string `json:"who"`
		Tag  string `json:"tag"`
		Sub  string `json:"sub"`
	}
	var got struct {
		Lanes []lane `json:"lanes"`
		Line  string `json:"line"`
		Old   lane   `json:"old"`
	}
	slots := []map[string]any{
		{"id": 458, "class": "heavy", "state": "granted", "lane": "merge", "agent": "Zeus", "item": "merge", "jobId": "job_454", "since": "2026-12-13T06:56:00Z", "worktree": "kiri-wt/train", "command": "make -k check", "commandRedacted": true},
		{"id": 460, "class": "heavy", "state": "queued", "lane": "merge", "agent": "Zeus", "item": "merge", "since": "2026-12-13T06:58:00Z", "worktree": "Calx-wt/train"},
	}
	input := map[string]any{
		"at": "2026-12-13T07:00:00Z",
		"activity": map[string]any{"machine": map[string]any{
			"totalMb": 16384, "cpu": 50, "slots": slots,
			"trains": []map[string]any{
				{"repo": "Calx", "train": 131, "state": "running", "job": "slot_460", "merged": 7, "readies": []string{"R404", "R406", "R408"}},
				{"repo": "kiri", "train": 130, "state": "running", "job": "job_454", "merged": 2},
			},
		}},
		// A server before #1220 (no job): the worktree under the repo's -wt folder.
		"old": map[string]any{"machine": map[string]any{
			"totalMb": 16384, "slots": slots[:1],
			"trains": []map[string]any{
				{"repo": "Calx", "train": 131, "state": "running", "readies": []string{"R1"}},
				{"repo": "kiri", "train": 130, "state": "running", "readies": []string{"R398", "R411"}},
			},
		}},
	}
	runChatJS(t, "// ---- Small helpers", "// ---- Notices", "const state = { skew: 0 };", `
const at = Date.parse(input.at);
const n = nowOf(input.activity, [], at);
const row = (r) => ({ lane: r.lane, who: r.who, tag: r.tag, sub: r.sub });
process.stdout.write(JSON.stringify({
  lanes: n.lanes.filter((r) => r.busy).map(row), line: n.line,
  old: row(nowOf(input.old, [], at).lanes[0]),
}));
`, input, &got)
	want := []lane{{"merge", "kiri · train 130", "running 4m", "2 READY · Zeus · kiri-wt/train · make -k check"}}
	if !reflect.DeepEqual(got.Lanes, want) {
		t.Errorf("busy lanes\n%+v\nwant\n%+v", got.Lanes, want)
	}
	if got.Line != "1 running · 1 queued · train 130 running · CPU 50%" {
		t.Errorf("the one line %q", got.Line)
	}
	if want := (lane{"merge", "kiri · train 130", "running 4m", "2 READY · Zeus · kiri-wt/train · make -k check"}); got.Old != want {
		t.Errorf("without jobs: %+v, want %+v", got.Old, want)
	}
}

// Two repositories' checks at once (TODO #1287): a merge row each, named by its own train, and the one line
// says both trains.
func TestEachMergeLaneShowsItsOwnTrain(t *testing.T) {
	type lane struct {
		Lane string `json:"lane"`
		Who  string `json:"who"`
	}
	var got struct {
		Lanes []lane `json:"lanes"`
		Line  string `json:"line"`
	}
	input := map[string]any{
		"at": "2026-12-18T09:30:00Z",
		"activity": map[string]any{"machine": map[string]any{
			"totalMb": 16384, "cpu": 90,
			"slots": []map[string]any{
				{"id": 63, "class": "heavy", "state": "granted", "lane": "merge", "repo": "kiri", "agent": "Zeus", "item": "merge", "jobId": "job_39", "since": "2026-12-18T09:15:00Z", "worktree": "kiri-wt/train"},
				{"id": 69, "class": "heavy", "state": "granted", "lane": "merge", "repo": "Calx", "agent": "Zeus", "item": "merge", "jobId": "job_41", "since": "2026-12-18T09:26:00Z", "worktree": "Calx-wt/train"},
			},
			"trains": []map[string]any{
				{"repo": "kiri", "train": 145, "state": "running", "job": "job_39", "merged": 2},
				{"repo": "Calx", "train": 146, "state": "running", "job": "job_41", "merged": 3},
			},
		}},
	}
	runChatJS(t, "// ---- Small helpers", "// ---- Notices", "const state = { skew: 0 };", `
const n = nowOf(input.activity, [], Date.parse(input.at));
process.stdout.write(JSON.stringify({ lanes: n.lanes.filter((r) => r.busy).map((r) => ({ lane: r.lane, who: r.who })), line: n.line }));
`, input, &got)
	want := []lane{{"merge", "kiri · train 145"}, {"merge", "Calx · train 146"}}
	if !reflect.DeepEqual(got.Lanes, want) {
		t.Errorf("busy lanes\n%+v\nwant\n%+v", got.Lanes, want)
	}
	if got.Line != "2 running · train 145 running · train 146 running · CPU 90%" {
		t.Errorf("the one line %q", got.Line)
	}
}
