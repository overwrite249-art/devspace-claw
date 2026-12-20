package slots

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// A run going with no runs of its own that has run 60 s with its top under a
// third of its count counts at twice its top: the first devspace-go train
// check counted at 8000 MB while it held 0.9 GB (Zeus F3 on TODO #939). The
// lead's check itself is never capped (Iris), so the board is replayed with
// an agent's check.
func TestARunFarUnderItsCountCountsAtTwiceItsTop(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 12, 15, 39, 0, 0, time.UTC)}
	rules := DefaultRules()
	rules.GrantGap = 0
	q := NewQueue(rules, c.now)
	q.Observe(c.sample(9200))
	check := Request{Agent: "Hestia", Class: Heavy, Item: "#939", Worktree: "devspace-go-wt/hestia-x", Command: "make -k check"}
	g, _ := q.Ask(check, nil)
	if g.State != Granted {
		t.Fatalf("the check: %+v", g)
	}
	q.Measure(g.ID, 900*MB)
	q.Observe(c.sample(8300))
	build := warmBuild("theseus")
	learnWarm(q, 3500, "theseus") // over the small rule's 3000: the second place's count
	if second, why := q.Ask(build, nil); second.State != Queued || !strings.Contains(why, "of 8300 MB free") {
		t.Fatalf("beside an unknown check at its first 0 s: %s %q", second.State, why)
	}
	c.add(61 * time.Second)
	q.Measure(g.ID, 900*MB)
	if events := q.Observe(c.sample(8300)); len(events) != 1 {
		t.Errorf("after 61 s at 0.9 GB the check counts at 2 GB and the build fits: %+v (%q)", events, q.Why(2))
	}
}

// The live cap's scope (Iris, Hestia m1 on TODO #939): a learned count is
// never capped, nor the lead's merge check; an unknown run is, and once its
// top passes the cap it counts at its full count again.
func TestTheLiveCapIsForUnknownRunsOnly(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 12, 15, 45, 0, 0, time.UTC)}
	q := NewQueue(DefaultRules(), c.now)
	learnWarm(q, 5000, "theseus")
	learned := &Ticket{Request: warmBuild("theseus"), State: Granted, Granted: c.t, Top: 900 * MB}
	unknown := &Ticket{Request: Request{Agent: "Hestia", Class: Heavy, Worktree: "devspace-go-wt/hestia-x", Command: "make -k check"}, State: Granted, Granted: c.t, Top: 900 * MB}
	lead := &Ticket{Request: Request{Agent: "Zeus", Class: Heavy, Item: "merge", Lead: true, Worktree: "devspace-go-wt/train", Command: "make -k check"}, State: Granted, Granted: c.t, Top: 900 * MB}
	c.add(61 * time.Second)
	if got := q.runningCountLocked(learned); got != 5000*MB {
		t.Errorf("a learned 5 GB run at 0.9 GB after 61 s: %d MB, want its 5000", got/MB)
	}
	if got := q.runningCountLocked(lead); got != q.rules.UnknownHeavyPeak {
		t.Errorf("the lead's unknown check: %d MB, want %d", got/MB, q.rules.UnknownHeavyPeak/MB)
	}
	if got := q.runningCountLocked(unknown); got != unknownFloor {
		t.Errorf("an unknown run at 0.9 GB after 61 s: %d MB, want the 2000 cap", got/MB)
	}
	unknown.Top = 1900 * MB
	if got := q.runningCountLocked(unknown); got != unknownFloor {
		t.Errorf("under its cap still: %d MB, want 2000", got/MB)
	}
	unknown.Top = 2100 * MB // past 2x its top at 60 s (and the floor)
	if got := q.runningCountLocked(unknown); got != q.rules.UnknownHeavyPeak {
		t.Errorf("past its cap: %d MB, want its full %d", got/MB, q.rules.UnknownHeavyPeak/MB)
	}
	unknown.Top = 1000 * MB
	if got := q.runningCountLocked(unknown); got != q.rules.UnknownHeavyPeak {
		t.Errorf("once past, for the rest of its run: %d MB, want %d", got/MB, q.rules.UnknownHeavyPeak/MB)
	}
}

// Under a third only: a run near its count keeps it.
func TestTheLiveCapLeavesARunNearItsCount(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 12, 15, 39, 0, 0, time.UTC)}
	q := NewQueue(DefaultRules(), c.now)
	g := &Ticket{State: Granted, Granted: c.t, Top: 3000 * MB}
	c.add(2 * time.Minute)
	if got := q.liveCapLocked(g, 8000*MB); got != 8000*MB {
		t.Errorf("3000 of 8000: %d MB, want 8000 kept", got/MB)
	}
	g.Top = 500 * MB
	if got := q.liveCapLocked(g, 8000*MB); got != unknownFloor {
		t.Errorf("500 of 8000: %d MB, want the 2000 floor", got/MB)
	}
}

// A chain's peak goes to its heaviest kind only, never to a kind with runs
// of its own, and a format step has no kind (format-check was estimated at
// 4985 MB, Zeus F3 on TODO #939). A kind with none takes it as its first run
// (TODO #971, firstrun_test.go).
func TestAChainsPeakGoesToItsHeaviestKind(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	wt := "kiri-wt/theseus-e2e"
	build := Request{Class: Heavy, Worktree: wt, Command: "./build.cmd debug"}
	q.Learn(build, 4985*MB, true)
	q.Learn(Request{Class: Heavy, Worktree: wt, Command: "make tidy-changed"}, 2000*MB, true)
	chain := Request{Class: Heavy, Worktree: wt, Command: "./build.cmd debug && make tidy-changed && make format-check"}
	if kinds := kindsOf(chain.Command); !slices.Equal(kinds, []string{"build.cmd debug", "make tidy-changed"}) {
		t.Fatalf("the chain's kinds: %q", kinds)
	}
	q.Learn(chain, 4990*MB, true)
	here, _ := kindKeys(chain, "make tidy-changed")
	if runs := q.kindPeaks[here]; len(runs) != 1 || runs[0] != 2000*MB {
		t.Errorf("the tidy got the chain's peak: %v, want its own 2000 only", runs)
	}
	here, _ = kindKeys(chain, "build.cmd debug")
	if runs := q.kindPeaks[here]; len(runs) != 2 {
		t.Errorf("the build's runs: %v", runs)
	}
}
