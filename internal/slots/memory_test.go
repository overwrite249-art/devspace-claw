package slots

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// warmQueue is the default rules with no grant gap on a 14 GB machine at
// CPU 10%, freeMB free (Zeus's board at 12:07, TODO #939).
func warmQueue(t *testing.T, freeMB uint64) (*Queue, *clock) {
	t.Helper()
	c := &clock{t: time.Date(2026, 12, 12, 12, 7, 0, 0, time.UTC)}
	rules := DefaultRules()
	rules.GrantGap = 0
	q := NewQueue(rules, c.now)
	q.Observe(idle(c.t, freeMB))
	return q, c
}

func idle(at time.Time, freeMB uint64) Sample {
	s := machine(at, freeMB)
	s.CPU = 10
	return s
}

func warmBuild(wt string) Request {
	return Request{Agent: wt, Class: Heavy, Item: "#939", Worktree: "kiri-wt/" + wt,
		Command: "set -o pipefail; ./build.cmd release > build/r.log 2>&1; echo exit=$?"}
}

// learnWarm gives each worktree three warm runs of its build at mb.
func learnWarm(q *Queue, mb uint64, wts ...string) {
	for _, wt := range wts {
		for range 3 {
			q.Learn(warmBuild(wt), mb*MB, true)
		}
	}
}

// Three warm builds of ~0.9 GB run at once with 8.2 GB free; a fourth waits
// for a place (MaxHeavyByMemory 3); each past the second waits MoreHeavyGap.
func TestWarmHeavyRunsRunSideBySideAsTheirPeaksFit(t *testing.T) {
	q, c := warmQueue(t, 8200)
	learnWarm(q, 900, "a", "b", "c", "d")
	a, _ := q.Ask(warmBuild("a"), nil)
	b, _ := q.Ask(warmBuild("b"), nil)
	if a.State != Granted || b.State != Granted || !b.Beside {
		t.Fatalf("the first two: %+v %+v", a, b)
	}
	third, why := q.Ask(warmBuild("c"), nil)
	if third.State != Queued || !strings.Contains(why, "a third waits 45s more") {
		t.Fatalf("a third at once: %s %q", third.State, why)
	}
	c.add(46 * time.Second)
	if events := q.Observe(idle(c.t, 8200)); len(events) != 1 || events[0].Ticket.ID != third.ID {
		t.Fatalf("the third after the gap: %+v (%q)", events, q.Why(third.ID))
	}
	c.add(time.Minute)
	fourth, why := q.Ask(warmBuild("d"), nil)
	if fourth.State != Queued || !strings.Contains(why, "3 heavy runs hold the slot") {
		t.Errorf("a fourth: %s %q", fourth.State, why)
	}
}

// Past the second place the peaks must leave SecondHeavyLeft free, a running
// run with no learned peak holds the third, and a busy CPU does.
func TestAThirdHeavyWaitsForMemoryKnownPeaksAndAnIdleCPU(t *testing.T) {
	q, c := warmQueue(t, 8200)
	learnWarm(q, 900, "a", "b", "c")
	q.Ask(warmBuild("a"), nil)
	q.Ask(warmBuild("b"), nil)
	c.add(time.Minute)
	q.Observe(idle(c.t, 4500)) // 1000 + 2 x 1000 still to come + 3000 > 4500
	third, why := q.Ask(warmBuild("c"), nil)
	if third.State != Queued || !strings.Contains(why, "of 4500 MB free") { // the small rule's count, or the second's
		t.Fatalf("a third with 4500 MB free: %s %q", third.State, why)
	}
	q.SetHeavyCPU(85)       // the gate is off by default (TODO #939)
	busy := idle(c.t, 4500) // still no room: the CPU is said first
	busy.CPU = 95
	for range cpuSamples {
		q.Observe(busy)
	}
	if why := q.Why(third.ID); !strings.Contains(why, "a third waits while the CPU is busy") {
		t.Errorf("a busy CPU: %q", why)
	}

	q2, c2 := warmQueue(t, 12000)
	learnWarm(q2, 900, "a", "c")
	q2.Ask(warmBuild("a"), nil)
	q2.Ask(Request{Agent: "x", Class: Heavy, Worktree: "kiri-wt/x", Command: "./tools/new.cmd"}, nil) // no peak
	c2.add(time.Minute)
	q2.Observe(idle(c2.t, 12000))
	if third, why := q2.Ask(warmBuild("c"), nil); third.State != Queued || !strings.Contains(why, "has no learned peak yet") {
		t.Errorf("a third beside a run with no learned peak: %s %q", third.State, why)
	}
}

// The third place keeps a CPU gate of its own (ThirdHeavyCPU 95) when the
// second's is off (Hestia on d656bbc, TODO #939).
func TestTheThirdPlaceWaitsAtNinetyFivePercentByDefault(t *testing.T) {
	q, c := warmQueue(t, 12000)
	learnWarm(q, 900, "a", "b", "c")
	q.Ask(warmBuild("a"), nil)
	q.Ask(warmBuild("b"), nil)
	c.add(time.Minute)
	hot := idle(c.t, 12000)
	hot.CPU = 99
	for range cpuSamples {
		q.Observe(hot)
	}
	third, why := q.Ask(warmBuild("c"), nil)
	if third.State != Queued || !strings.Contains(why, "95% or more holds a third") {
		t.Fatalf("a third at 99%% CPU: %s %q", third.State, why)
	}
	warm := idle(c.t, 12000)
	warm.CPU = 60
	for range cpuSamples {
		q.Observe(warm)
	}
	if got := q.Why(third.ID); got != "" {
		t.Errorf("at 60%% CPU the third should start: %q", got)
	}
}

// A new worktree has no runs of its own: it counts at its command's last runs
// in the folder, a cold build among them, not at another worktree's warm ones.
// A clean build doesn't count at its worktree's warm runs either.
func TestANewWorktreeOrACleanBuildCountsAtTheFoldersPeaks(t *testing.T) {
	q, _ := warmQueue(t, 8200)
	learnWarm(q, 900, "a", "b")
	q.Learn(warmBuild("cold"), 6000*MB, true)
	if peak, how, src := q.besideWhyLocked(warmBuild("new"), true); src != besideFolder || peak != 6000*MB || !strings.Contains(how, "last runs in kiri-wt") {
		t.Errorf("a new worktree: %d MB %q %v", peak/MB, how, src)
	}
	if peak, ok := q.besideLocked(warmBuild("a")); !ok || peak != kindFloor {
		t.Errorf("a warm worktree: %d MB %v", peak/MB, ok)
	}
	clean := warmBuild("a")
	clean.Command = "./build.cmd release clean"
	if peak, how, src := q.besideWhyLocked(clean, true); src == besideWorktree {
		t.Errorf("a clean build at its worktree's warm runs: %d MB %q", peak/MB, how)
	}
	q.Ask(warmBuild("a"), nil)
	second, why := q.Ask(warmBuild("new"), nil)
	if second.State != Queued || !strings.Contains(why, "6000 of it its own") {
		t.Errorf("a new worktree beside: %s %q", second.State, why)
	}
}

// Beside another heavy run a command counts at the most of its last runs,
// not their median (Hestia, Iris on #939): peaks 5900, 1000, 1100.
func TestBesideAHeavyRunTheMostOfTheLastRunsCounts(t *testing.T) {
	q, c := warmQueue(t, 7000)
	q.Learn(warmBuild("b"), 900*MB, true)
	for _, mb := range []uint64{5900, 1000, 1100} {
		q.Learn(warmBuild("a"), mb*MB, true)
	}
	if first, _ := q.Ask(warmBuild("b"), nil); first.State != Granted {
		t.Fatalf("the first: %+v", first)
	}
	q.Observe(idle(c.t, 5200))
	second, why := q.Ask(warmBuild("a"), nil)
	if second.State != Queued || !strings.Contains(why, "5900 of it its own") {
		t.Errorf("1100 MB's median + 3000 fits 5200 MB, 5900 doesn't: %s %q", second.State, why)
	}
	if peak, _ := q.Peak(warmBuild("a")); peak != 1100*MB {
		t.Errorf("the prediction stays the median: %d MB", peak/MB)
	}
}

// A fresh build counts at the most of its folder's whole history of the
// kind, not its last runs, which are mostly warm (Hestia F1 on #939).
func TestAFreshBuildCountsAtTheFoldersWholeHistory(t *testing.T) {
	q, c := warmQueue(t, 9000)
	for i, mb := range []uint64{5900, 1000, 1100, 900} {
		q.Learn(warmBuild(fmt.Sprintf("w%d", i)), mb*MB, true)
	}
	clean := warmBuild("w1")
	clean.Command = "./build.cmd release --fresh" // the same kind: build.cmd release
	if peak, _, src := q.besideWhyLocked(clean, true); src != besideFolder || peak != 5900*MB {
		t.Errorf("a clean build: %d MB from %v", peak/MB, src)
	}
	if first, _ := q.Ask(warmBuild("w2"), nil); first.State != Granted {
		t.Fatalf("the first: %+v", first)
	}
	q.Observe(idle(c.t, 1100+3000))
	if second, why := q.Ask(clean, nil); second.State != Queued || !strings.Contains(why, "5900 of it its own, estimated from") {
		t.Errorf("a clean build beside: %s %q", second.State, why)
	}
}

// The place past the first two takes only a run with runs of its own: a new
// worktree never does (Hestia F2 on #939).
func TestANewWorktreeNeverTakesTheThirdPlace(t *testing.T) {
	q, c := warmQueue(t, 30000)
	learnWarm(q, 900, "a", "b")
	q.Ask(warmBuild("a"), nil)
	q.Ask(warmBuild("b"), nil)
	c.add(time.Minute)
	q.Observe(idle(c.t, 30000))
	third, why := q.Ask(warmBuild("new"), nil)
	if third.State != Queued || !strings.Contains(why, "no runs of its own in its worktree yet") {
		t.Errorf("a new worktree third: %s %q", third.State, why)
	}
}

// Beside a run, a newcomer counted at its own worktree's runs needs
// OwnHeavyLeft (2000 MB) free after the peaks, and since TODO #963 one
// counted at its folder's runs of its kinds too (Mike #29544); a fresh build
// the SecondHeavyLeft 3000 (Zeus, Iris on #939 and #963).
func TestItsOwnWorktreesRunsNeedTheSmallerMargin(t *testing.T) {
	q, c := warmQueue(t, 9000)
	learnWarm(q, 3500, "a", "b") // over the small rule's 3000
	q.Ask(warmBuild("a"), nil)
	q.Measure(1, 3500*MB)
	q.Observe(idle(c.t, 5600)) // 3500 + 2000 fits, + 3000 would not
	if second, why := q.Ask(warmBuild("b"), nil); second.State != Granted {
		t.Errorf("its own runs with 5600 MB free: %s %q", second.State, why)
	}
	q2, c2 := warmQueue(t, 9000)
	learnWarm(q2, 3500, "a")
	q2.Learn(warmBuild("cold"), 3500*MB, true)
	q2.Ask(warmBuild("a"), nil)
	q2.Measure(1, 3500*MB)
	q2.Observe(idle(c2.t, 5600))
	fresh := warmBuild("fresh")
	fresh.Command = "./build.cmd release clean"
	second, why := q2.Ask(fresh, nil)
	if second.State != Queued || !strings.Contains(why, "leaving under 3000 of 5600 MB free") {
		t.Errorf("a fresh build with 5600 MB free: %s %q", second.State, why)
	}
	q2.Cancel(second.ID)
	if second, why := q2.Ask(warmBuild("new"), nil); second.State != Granted {
		t.Errorf("a folder estimate with 5600 MB free (2000 left since #963): %s %q", second.State, why)
	}
}
