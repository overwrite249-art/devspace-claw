package slots

import (
	"strings"
	"testing"
	"time"
)

// agedSetup: kiri's check at its peak (reserving its 500 MB margin), a build
// asked then that waits (4 GB free), and Calx's check asked a minute after it,
// early in its run (6400 of its 6900 MB still to come); free is freeMB again.
func agedSetup(t *testing.T) (*Queue, *clock, *Ticket) {
	t.Helper()
	q, c := lanesQueue(t, 9000)
	q.Learn(repoCheck("kiri-wt/train"), 3000*MB, true)
	q.Learn(repoCheck("Calx-wt/train"), 6000*MB, true)
	learnWarm(q, 2000, "b")
	kiri, _ := q.Ask(repoCheck("kiri-wt/train"), nil)
	if kiri.State != Granted {
		t.Fatalf("kiri's check: %s", kiri.State)
	}
	q.Measure(kiri.ID, 3000*MB)
	q.Observe(idle(c.t, 4000))
	b, why := q.Ask(laneBuild("b"), nil)
	if b.State != Queued {
		t.Fatalf("the build on 4 GB free beside kiri's check: %s %q", b.State, why)
	}
	c.add(time.Minute)
	q.Observe(idle(c.t, 4000)) // still no room for the build
	calx, _ := q.Ask(repoCheck("Calx-wt/train"), nil)
	if calx.State != Granted {
		t.Fatalf("Calx's check: %s %q", calx.State, q.Why(calx.ID))
	}
	q.Measure(calx.ID, 500*MB)
	return q, c, &b
}

// A run waiting longer than mergeFairWait stops counting the reserve of the
// merge checks asked after it (the one there first still counts); before that,
// and for a run asked after the checks, both hold it back (Zeus, TODO #1396).
func TestAnAgedRunIsntHeldBackByALaterMergeCheck(t *testing.T) {
	q, c, b := agedSetup(t)
	q.Observe(idle(c.t, 9000))
	if got, _ := q.Ticket(b.ID); got.State != Queued || !strings.Contains(q.Why(b.ID), "the merge check in Calx-wt/train may still take 6400 of its 6900 MB") {
		t.Fatalf("at 1 min, beside both checks: %s %q", got.State, q.Why(b.ID))
	}
	c.add(3 * time.Minute)
	q.Observe(idle(c.t, 9000))
	if got, _ := q.Ticket(b.ID); got.State != Queued {
		t.Fatalf("at 4 min: %s", got.State)
	}
	late, _ := q.Ask(laneBuild("b"), nil) // asked after both checks
	c.add(2 * time.Minute)
	q.Observe(idle(c.t, 9000))
	if got, _ := q.Ticket(b.ID); got.State != Granted {
		t.Fatalf("at 6 min, against kiri's 500 MB alone: %s %q", got.State, q.Why(b.ID))
	}
	if got, _ := q.Ticket(late.ID); got.State == Granted {
		t.Fatalf("a run asked after both checks: granted")
	}
}

// Aged past a check, a run still has to fit the memory free now beside its own
// peak and the earlier check's reserve (Zeus on #1396).
func TestAnAgedRunStillFitsTheFreeMemory(t *testing.T) {
	q, c, b := agedSetup(t)
	c.add(5*time.Minute + time.Second)
	q.Observe(idle(c.t, 4000)) // 4000 < 500 + 2000 + LaneFree 2000
	got, _ := q.Ticket(b.ID)
	why := q.Why(b.ID)
	if got.State != Queued || !strings.Contains(why, "doesn't hold it back") || !strings.Contains(why, "would leave 1500 MB free, under 2000") {
		t.Fatalf("aged, on 4 GB free: %s %q", got.State, why)
	}
	q.Observe(idle(c.t, 4600))
	if got, _ := q.Ticket(b.ID); got.State != Granted {
		t.Fatalf("aged, on 4.6 GB free: %s %q", got.State, q.Why(b.ID))
	}
}

// A check's reserve counts the median of its last runs' peaks, not one run's
// spike: runs of 4000, 4200 and 8000 MB reserve 4200 + 15 % (Zeus, #1396).
func TestAMergeCheckReservesItsMedianRunNotItsSpike(t *testing.T) {
	q, _ := lanesQueue(t, 9000)
	for _, mb := range []uint64{4000, 8000, 4200} {
		q.Learn(mergeCheck(), mb*MB, true)
	}
	m, _ := q.Ask(mergeCheck(), nil)
	if m.State != Granted {
		t.Fatalf("the check: %s", m.State)
	}
	q.Measure(m.ID, 1000*MB)
	if r := q.MergeReserve(); r != 3830*MB {
		t.Errorf("reserve %d MB, want 4830 - 1000", r/MB)
	}
}

// A small run (learned peak at most 1500 MB) passes the reserve while the
// memory free now leaves 1000 MB beside it; with less it waits as before.
func TestASmallRunPassesTheReserveWhenTheMemoryHoldsIt(t *testing.T) {
	q, c := lanesQueue(t, 3000)
	q.Learn(mergeCheck(), 7000*MB, true)
	learnWarm(q, 1200, "s")
	m, _ := q.Ask(mergeCheck(), nil)
	q.Measure(m.ID, 1000*MB)
	q.Observe(idle(c.t, 2100)) // 2100 < 1200 + 1000
	s, why := q.Ask(laneBuild("s"), nil)
	if s.State != Queued || !strings.Contains(why, "may still take") {
		t.Fatalf("a small build on 2.1 GB free: %s %q", s.State, why)
	}
	c.add(time.Minute)
	q.Observe(idle(c.t, 2300))
	if got, _ := q.Ticket(s.ID); got.State != Granted {
		t.Fatalf("a small build on 2.3 GB free: %s %q", got.State, q.Why(s.ID))
	}
}
