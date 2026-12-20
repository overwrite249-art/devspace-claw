package slots

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

const goodHints = `# devspace-go's slot hints (TODO #960)
[[command]]
match = "make check"   # the train's check
class = "merge"
warm_mb = 2_500
cold_mb = 4000

[[command]]
match = 'go test'
cold_mb = 1500

[[command]]
match = "build.cmd release"
class = "light"
warm_mb = 900
cold_mb = 2000
`

func TestHintsParseTheTOMLSubset(t *testing.T) {
	rows, err := ParseHints([]byte(goodHints))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows: %+v", rows)
	}
	if r := rows[0]; r.Match != "make check" || r.Class != "merge" || r.WarmMB != 2500 || r.ColdMB != 4000 || r.Line != 2 {
		t.Errorf("the first row: %+v", r)
	}
	if r := rows[1]; r.Match != "go test" || r.Class != "heavy" || r.WarmMB != 1500 {
		t.Errorf("a row's defaults: %+v", r)
	}
}

// Any error ignores the whole file and names its line (Iris on the #960 plan).
func TestHintsRefuseWhatTheyDoNotKnow(t *testing.T) {
	many := strings.Repeat("[[command]]\nmatch = \"x\"\ncold_mb = 1\n", 1)
	for i := range maxHintRows {
		many += fmt.Sprintf("[[command]]\nmatch = \"k%d\"\ncold_mb = 1\n", i)
	}
	for _, tc := range []struct{ name, file, want string }{
		{"an unknown key", "[[command]]\nmatch = \"a\"\ncold_mb = 1\nwarm = 2\n", "line 4: unknown key"},
		{"another table", "[repo]\nmax_heavy = 2\n", "line 1: only [[command]]"},
		{"a key outside a row", "match = \"a\"\n", "line 1: match outside"},
		{"no cold_mb", "[[command]]\nmatch = \"a\"\n", "line 1: a [[command]] needs cold_mb"},
		{"a bad class", "[[command]]\nmatch = \"a\"\nclass = \"quiet\"\n", "line 3: class \"quiet\""},
		{"MB out of range", "[[command]]\nmatch = \"a\"\ncold_mb = 70000\n", "line 3: cold_mb = 70000"},
		{"MB not a number", "[[command]]\nmatch = \"a\"\ncold_mb = \"4000\"\n", "line 3: cold_mb"},
		{"a long string", "[[command]]\nmatch = \"" + strings.Repeat("a", 300) + "\"\n", "line 2: match: the string is over 256"},
		{"an unquoted string", "[[command]]\nmatch = make\n", "line 2: match: want a quoted string"},
		{"the same match twice", "[[command]]\nmatch = \"a\"\ncold_mb = 1\n[[command]]\nmatch = \"A\"\ncold_mb = 2\n", "line 4: match \"a\" is on line 1 too"},
		{"too many rows", many, "more than 128"},
		{"warm over cold", "[[command]]\nmatch = \"a\"\nwarm_mb = 3000\ncold_mb = 2000\n", "line 1: warm_mb 3000 is over cold_mb 2000"},
		{"too big", strings.Repeat("#", maxHintsBytes+1), "over 65536"},
	} {
		if _, err := ParseHints([]byte(tc.file)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

func TestACommandIsDeclaredOnlyWhenEveryKindIs(t *testing.T) {
	rows, err := ParseHints([]byte(goodHints))
	if err != nil {
		t.Fatal(err)
	}
	h := MergeHints("devspace-go/.mcp/slots.toml", rows, nil)
	d := h.Declare("make check 2>&1 | tail -5 && go test ./internal/slots/")
	if d == nil || d.Cold != 4000*MB || d.Warm != 2500*MB || d.Light || d.Path != "devspace-go/.mcp/slots.toml" {
		t.Fatalf("a chain of two declared kinds: %+v", d)
	}
	if d := h.Declare("make check && go vet ./..."); d != nil {
		t.Errorf("a chain with an undeclared step: %+v, want none", d)
	}
	if d := h.Declare("git status && gofmt -l ."); d != nil {
		t.Errorf("light steps only: %+v, want none", d)
	}
	if d := h.Declare("./build.cmd release"); d == nil || !d.Light {
		t.Errorf("a light row: %+v", d)
	}
	prefixed, _ := ParseHints([]byte("[[command]]\nmatch = \"kiri-tests*\"\ncold_mb = 600\n[[command]]\nmatch = \"kiri-tests-app*\"\ncold_mb = 700\n[[command]]\nmatch = \"build.cmd release\"\ncold_mb = 3000\n"))
	p := MergeHints("kiri/.mcp/slots.toml", prefixed, nil)
	if d := p.Declare("./build.cmd release && cd build/release/bin && ./kiri-tests-ui.exe --cpu=scalar"); d == nil || d.Cold != 3000*MB {
		t.Errorf("a prefix row for the tests: %+v", d)
	}
	if r, ok := p.rowFor("kiri-tests-app"); !ok || r.ColdMB != 700 {
		t.Errorf("the longest prefix: %+v", r)
	}
	if _, err := ParseHints([]byte("[[command]]\nmatch = \"kiri*tests\"\ncold_mb = 1\n")); err == nil || !strings.Contains(err.Error(), "only at the end") {
		t.Errorf("a * inside: %v", err)
	}
	local, _ := ParseHints([]byte("[[command]]\nmatch = \"go test\"\ncold_mb = 3000\n"))
	if d := MergeHints("x", rows, local).Declare("go test ./..."); d == nil || d.Cold != 3000*MB {
		t.Errorf("the local row over the committed one: %+v", d)
	}
}

// devspace-go's own hints parse, and declare its train's check.
func TestThisRepositorysHintsParse(t *testing.T) {
	data, err := os.ReadFile("../../.mcp/slots.toml")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := ParseHints(data)
	if err != nil {
		t.Fatal(err)
	}
	h := MergeHints(".mcp/slots.toml", rows, nil)
	for _, cmd := range []string{"make -k check", "make check 2>&1 | grep -E 'issues|FAIL' | head", "go test ./internal/slots/ && go vet ./..."} {
		if h.Declare(cmd) == nil {
			t.Errorf("%q is not declared", cmd)
		}
	}
}

func declaredCheck(wt string) Request {
	return Request{Agent: "Hestia", Class: Heavy, Item: "#960", Worktree: "devspace-go-wt/" + wt, Command: "make -k check",
		Declared: &Declared{Path: "devspace-go/.mcp/slots.toml", Cold: 4000 * MB, Warm: 1500 * MB}}
}

// Admission counts a declared run at its cold_mb, never its warm_mb (Iris on
// the #960 plan), and at that rather than the 8000 placeholder.
func TestADeclaredRunCountsAtItsColdPeak(t *testing.T) {
	q, c := warmQueue(t, 8200)
	learnWarm(q, 900, "a")
	if a, _ := q.Ask(warmBuild("a"), nil); a.State != Granted {
		t.Fatalf("the first: %+v", a)
	}
	q.Observe(idle(c.t, 5500))
	// 1500 warm + 900 + 3000 fits in 5500; 4000 cold + 900 + 3000 does not.
	second, why := q.Ask(declaredCheck("x"), nil)
	if second.State != Queued || !strings.Contains(why, "4000 of it its own, estimated from its declaration in devspace-go/.mcp/slots.toml (4000 MB cold, 1500 warm)") {
		t.Fatalf("beside with 5500 MB free: %s %q", second.State, why)
	}
	c.add(time.Minute)
	if events := q.Observe(idle(c.t, 8100)); len(events) != 1 || events[0].Ticket.ID != second.ID {
		t.Errorf("with 8100 MB free it fits at 4000 (it would not at the 8000 placeholder): %+v (%q)", events, q.Why(second.ID))
	}
}

// Learned runs of its kind replace a declaration (Hestia 3).
func TestLearnedRunsBeatADeclaration(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	r := declaredCheck("x")
	if peak, how, ok := q.estimateLocked(r); !ok || peak != 4000*MB || !strings.Contains(how, "declaration") {
		t.Fatalf("declared, nothing learned: %d MB %q", peak/MB, how)
	}
	other := r
	other.Worktree, other.Declared = "devspace-go-wt/y", nil
	for range 3 {
		q.Learn(other, 2500*MB, true)
	}
	if peak, how, ok := q.estimateLocked(r); !ok || peak != 2500*MB || strings.Contains(how, "declaration") {
		t.Errorf("the folder's runs of the kind: %d MB %q, want 2500 learned", peak/MB, how)
	}
	r.Declared = &Declared{Path: "p", Cold: 50000 * MB}
	if peak, _, _ := (NewQueue(DefaultRules(), nil)).declaredLocked(r); peak != DefaultRules().UnknownHeavyPeak {
		t.Errorf("a declaration over the placeholder: %d MB, want it clamped to %d", peak/MB, DefaultRules().UnknownHeavyPeak/MB)
	}
	r.Declared = &Declared{Path: "p", Cold: 10 * MB}
	if peak, _, _ := (NewQueue(DefaultRules(), nil)).declaredLocked(r); peak != kindFloor {
		t.Errorf("a tiny declaration: %d MB, want the %d floor", peak/MB, kindFloor/MB)
	}
}

// class = light runs a heavy ask light only with learned runs that agree
// (Iris 3).
func TestADeclaredLightRunNeedsLearnedRuns(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	r := warmBuild("x")
	r.Declared = &Declared{Path: "kiri/.mcp/slots.toml", Cold: 2000 * MB, Light: true}
	if q.RunsLight(r) {
		t.Fatal("light on the declaration alone")
	}
	for range 2 {
		q.Learn(warmBuild("x"), 900*MB, true)
	}
	if !q.RunsLight(r) {
		t.Error("declared light, its runs here at 900 MB: want light")
	}
	// It ran light (AskedHeavy) and peaked at 2500: its kinds learn it, and
	// the next ask stays heavy (Hestia m1).
	ran := r
	ran.Class, ran.AskedHeavy = Light, true
	q.Learn(ran, 2500*MB, true)
	if q.RunsLight(r) {
		t.Error("a run ran light at 2500 MB: want the next one heavy")
	}
	lead := warmBuild("y")
	lead.Lead, lead.Declared = true, r.Declared
	if q.RunsLight(lead) {
		t.Error("the lead's check light")
	}
}

// A light run with a known peak needs that and LightLeft, not LightFree
// whatever it takes (Zeus on TODO #960: a go test waited 5 min with 5.6 GB
// free beside two heavy runs); one with none still needs LightFree, its
// declaration or not (Iris on 387ca03).
func TestALightRunWithAKnownPeakNeedsItsPeakAndLightLeft(t *testing.T) {
	q, c, _ := newTestQueue(t)
	build := Request{Agent: "Athena", Class: Heavy, Worktree: "neiro-wt/a", Command: "cargo test -p neiro-app"}
	q.Learn(build, 3700*MB, true)
	a, _ := q.Ask(build, nil)
	q.Measure(a.ID, 1500*MB)
	q.Observe(c.sample(5000))
	known := Request{Agent: "Eos", Class: Light, Worktree: "devspace-go-wt/x", Command: "go test ./internal/slots/"}
	q.Learn(known, 900*MB, true)
	if light, why := q.Ask(known, nil); light.State != Granted {
		t.Errorf("900 MB + 1000 left + 2200 still to come fits 5000 MB free: %s %q", light.State, why)
	}
	declared := Request{Agent: "Leto", Class: Light, Worktree: "devspace-go-wt/y", Command: "go vet ./...",
		Declared: &Declared{Path: "p", Cold: 1 * MB}}
	if light, why := q.Ask(declared, nil); light.State != Queued || !strings.Contains(why, "a light run needs 3000 and the running heavy runs may still take 2200") {
		t.Errorf("a light run declared at 1 MB with no runs needs LightFree (Iris): %s %q", light.State, why)
	}
}

// The live cap never applies to a declared run (Iris 2).
func TestTheLiveCapLeavesADeclaredRun(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 12, 16, 0, 0, 0, time.UTC)}
	q := NewQueue(DefaultRules(), c.now)
	g := &Ticket{Request: declaredCheck("x"), State: Granted, Granted: c.t, Top: 900 * MB}
	c.add(61 * time.Second)
	if got := q.runningCountLocked(g); got != 4000*MB {
		t.Errorf("a declared 4000 MB run at 0.9 GB after 61 s: %d MB, want 4000", got/MB)
	}
}
