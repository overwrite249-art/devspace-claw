package slots

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// backfillQueue is the default rules (one heavy place, ShortHeavyRun 60 s)
// with no grant gap and 14000 MB free; a long build is learned at 3000 MB
// and 5 min, and a build in kiri-wt/a at 2000 MB and 13 s in that worktree
// (twice: a short one needs two runs of its own, TODO #962).
// The long one is learned at 7000 MB, so a second long one does not fit beside
// it at 14000 MB free (its 4500 MB growth + 7000 + 3000), a short one does.
func backfillQueue(t *testing.T) (q *Queue, c *clock, long, short Request) {
	t.Helper()
	c = &clock{t: time.Date(2026, 12, 11, 17, 0, 0, 0, time.UTC)}
	rules := DefaultRules()
	rules.GrantGap = 0
	rules.OwnHeavyLeft = 0 // written for one margin (TODO #939)
	q = NewQueue(rules, c.now)
	long = Request{Agent: "Zeus", Class: Heavy, Item: "#1", Worktree: "kiri-wt/zeus-train", Command: "make -k check"}
	short = Request{Agent: "Hestia", Class: Heavy, Item: "#892", Worktree: "kiri-wt/a", Command: "./build.cmd release"}
	q.Learn(long, 7000*MB, true) // a second long one does not fit beside it by SecondHeavyLeft
	q.Ran(long, 5*time.Minute)
	q.Learn(short, 2000*MB, true)
	q.Ran(short, 13*time.Second)
	q.Ran(short, 13*time.Second)
	q.Observe(c.sample(14000))
	return q, c, long, short
}

// A heavy run predicted short (its worktree's last runs) passes the heavy
// runs waiting and starts beside the long one going; one at a time (TODO #894).
func TestAShortHeavyRunStartsBesideTheLongOnes(t *testing.T) {
	q, _, long, short := backfillQueue(t)
	first, _ := q.Ask(long, nil)
	if first.State != Granted {
		t.Fatalf("the first heavy run: %s", first.State)
	}
	q.Measure(first.ID, 2500*MB) // may still take 4500
	other := long
	other.Agent, other.Worktree = "Athena", "kiri-wt/athena"
	waiting, why := q.Ask(other, nil)
	if waiting.State != Queued {
		t.Fatalf("a second long one: %s %q", waiting.State, why)
	}
	got, why := q.Ask(short, nil)
	if got.State != Granted || !got.Short || !got.Beside {
		t.Fatalf("a 13 s build behind a long one and a waiting one: %s short %v beside %v %q", got.State, got.Short, got.Beside, why)
	}
	again := short
	again.Agent, again.Worktree = "Circe", "kiri-wt/circe"
	q.Ran(again, 10*time.Second)
	q.Ran(again, 10*time.Second)
	second, why := q.Ask(again, nil)
	if second.State != Queued || !strings.Contains(why, "heavy run") {
		t.Errorf("a second short one beside: %s %q", second.State, why)
	}
	if p := q.Predicted(second.ID); !strings.Contains(p, "10 s") || !strings.Contains(p, "worktree") {
		t.Errorf("the prediction shown: %q", p)
	}
	q.Release(got.ID)
	if now, _ := q.Ticket(second.ID); now.State != Granted || !now.Short {
		t.Errorf("the next short one once the first ended: %s", now.State)
	}
	if now, _ := q.Ticket(waiting.ID); now.State != Queued {
		t.Errorf("the long one waiting took the place beside: %s", now.State)
	}
}

// The prediction is per worktree: the same build that took 4 min in a fresh
// worktree is no short one there, while it is in the one where it ran in
// seconds; a worktree with none falls back to the command's runs.
func TestShortIsPredictedPerWorktree(t *testing.T) {
	q, _, _, short := backfillQueue(t)
	fresh := short
	fresh.Worktree = "kiri-wt/fresh"
	q.Ran(fresh, 4*time.Minute)
	q.Ran(fresh, 4*time.Minute)
	q.mu.Lock()
	freshShort, hereShort := q.shortHeavyLocked(&Ticket{Request: fresh}), q.shortHeavyLocked(&Ticket{Request: short})
	q.mu.Unlock()
	if freshShort || !hereShort {
		t.Errorf("short: the build that took 4 min in its worktree %v, the one of 13 s %v", freshShort, hereShort)
	}
	none := short
	none.Worktree = "kiri-wt/new"
	q.mu.Lock()
	took, from, ok := q.predictLocked(none)
	q.mu.Unlock()
	if !ok || !strings.Contains(from, "command") || took != 4*time.Minute {
		t.Errorf("a worktree with no runs: %v %q %v (the command's median of 13 s, 13 s, 4 min, 4 min)", took, from, ok)
	}
}

// A short one beside still needs the learned peaks to fit, SecondHeavyLeft
// to spare; it waits for memory without holding the queue.
func TestAShortHeavyWaitsForMemory(t *testing.T) {
	q, c, long, short := backfillQueue(t)
	first, _ := q.Ask(long, nil)
	q.Measure(first.ID, 4500*MB) // may still take 2500
	q.Observe(c.sample(6000))
	got, why := q.Ask(short, nil)
	if got.State != Queued || !strings.Contains(why, "a short one beside waits") {
		t.Fatalf("2500 + 2000 + 3000 of 6000 MB: %s %q", got.State, why)
	}
	q.Measure(first.ID, 7000*MB)
	if events := q.Observe(c.sample(6000)); len(events) != 1 || events[0].Ticket.ID != got.ID {
		t.Fatalf("0 + 2000 + 3000 of 6000 MB: %+v (%q)", events, q.Why(got.ID))
	}
}

// The lead's merge check waiting keeps its turn: no short one passes it.
func TestAShortHeavyDoesNotPassTheLeadsMergeCheck(t *testing.T) {
	q, _, long, short := backfillQueue(t)
	first, _ := q.Ask(long, nil)
	q.Measure(first.ID, 2500*MB)
	merge := long
	merge.Lead = true
	if m, _ := q.Ask(merge, nil); m.State != Queued {
		t.Fatalf("the merge check: %s", m.State)
	}
	if got, why := q.Ask(short, nil); got.State != Queued {
		t.Errorf("a short one with the merge check waiting: %s %q", got.State, why)
	}
}

// The heavy runs waiting go shortest predicted first, less the time waited:
// a 2 min build asked now goes before a 5 min one asked a minute ago, but
// not before one that has waited 4 min.
func TestHeavyRunsWaitShortestFirstWithAging(t *testing.T) {
	q, c, long, _ := backfillQueue(t)
	q.rules.ShortHeavyRun = 0 // the order alone
	first, _ := q.Ask(long, nil)
	five := long
	five.Agent, five.Worktree = "Athena", "kiri-wt/athena"
	two := long
	two.Agent, two.Worktree, two.Command = "Boreas", "kiri-wt/boreas", "./build.cmd debug"
	q.Ran(two, 2*time.Minute)
	a, _ := q.Ask(five, nil)
	c.add(time.Minute)
	b, _ := q.Ask(two, nil)
	q.Release(first.ID)
	if got, _ := q.Ticket(b.ID); got.State != Granted {
		t.Fatalf("the 2 min one (5 min - 1 min waited > 2 min): %s", got.State)
	}
	q.Release(b.ID)
	if got, _ := q.Ticket(a.ID); got.State != Granted {
		t.Fatalf("then the 5 min one: %s", got.State)
	}
	// Aging: the 5 min one that has waited 4 min goes before a fresh 2 min one.
	c2 := long
	c2.Agent, c2.Worktree = "Circe", "kiri-wt/circe"
	old, _ := q.Ask(c2, nil)
	c.add(4 * time.Minute)
	fresh, _ := q.Ask(two, nil)
	q.Release(a.ID)
	if got, _ := q.Ticket(old.ID); got.State != Granted {
		t.Errorf("the 5 min one after 4 min waiting (1 min) before a fresh 2 min one: %s; the fresh one %s", got.State, func() State { f, _ := q.Ticket(fresh.ID); return f.State }())
	}
}

// The worktree run times are kept across restarts with the peaks.
func TestWorktreeRunTimesAreKept(t *testing.T) {
	file := filepath.Join(t.TempDir(), "peaks.json")
	q, _, _, short := backfillQueue(t)
	if err := q.KeepPeaks(file, nil); err != nil {
		t.Fatal(err)
	}
	q.Ran(short, 14*time.Second)
	q.Ran(short, 14*time.Second) // the last three: 13, 14, 14 s
	again := NewQueue(DefaultRules(), nil)
	if err := again.KeepPeaks(file, nil); err != nil {
		t.Fatal(err)
	}
	again.mu.Lock()
	took, from, ok := again.predictLocked(short)
	again.mu.Unlock()
	if !ok || !strings.Contains(from, "worktree") || took != 14*time.Second {
		t.Errorf("after a restart: %v %q %v", took, from, ok)
	}
}
