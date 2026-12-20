package slots

import (
	"strings"
	"testing"
	"time"
)

// low makes one low-memory episode the guard acts on: free under KillFree
// for the lanes' kill time, then back.
func low(q *Queue, c *clock) []Event {
	q.Observe(c.sample(500))
	c.add(31 * time.Second)
	events := q.Observe(c.sample(500))
	q.Observe(c.sample(9000))
	return events
}

func kinds(events []Event, kind string) []Event {
	var out []Event
	for _, e := range events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// Two memory stops in 30 min close the second build lane for 30 min; the
// build going goes on, the merge check keeps its lane, and it reopens by
// itself (Hestia #30883, Iris #30906; TODO #983).
func TestTwoMemoryStopsIn30MinCloseABuildLane(t *testing.T) {
	q, c := lanesQueue(t, 9000)
	a, _ := q.Ask(laneBuild("a"), nil)
	b, _ := q.Ask(laneBuild("b"), nil)
	if a.State != Granted || b.State != Granted {
		t.Fatalf("two builds: %s %s", a.State, b.State)
	}
	if e := low(q, c); len(kinds(e, "low")) != 1 || len(kinds(e, "lanes")) != 0 {
		t.Fatalf("the first stop: %+v", e)
	}
	c.add(10 * time.Minute)
	e := low(q, c)
	step := kinds(e, "lanes")
	if len(kinds(e, "low")) != 1 || len(step) != 1 || !strings.Contains(step[0].Why, "2 memory stops in 30 min (lanes mode): one build lane until") {
		t.Fatalf("the second stop 10 min later: %+v", e)
	}
	q.Release(a.ID)
	third, why := q.Ask(laneBuild("c"), nil)
	if third.State != Queued || !strings.Contains(why, "one build lane until") || !strings.Contains(why, "after 2 memory stops in 30 min, and it is busy") {
		t.Fatalf("a build beside b while stepped down: %s %q", third.State, why)
	}
	m, why := q.Ask(mergeCheck(), nil)
	if m.State != Granted {
		t.Fatalf("the merge check while stepped down: %s %q", m.State, why)
	}
	q.Measure(m.ID, 9200*MB) // at its padded peak: no reserve (TODO #1375)
	c.add(30 * time.Minute)
	e = q.Observe(c.sample(9000))
	open := kinds(e, "lanes")
	if len(open) != 1 || !strings.Contains(open[0].Why, "both build lanes are open again") {
		t.Fatalf("30 min on: %+v", e)
	}
	if got, _ := q.Ticket(third.ID); got.State != Granted {
		t.Fatalf("c after the reopen: %s %q", got.State, q.Why(third.ID))
	}
}

// Stops 31 min apart step nothing down; the estimate mode never does; a
// slots.buildLanes of 1 has nothing to close.
func TestNoStepDownForStopsFarApartOrInEstimateMode(t *testing.T) {
	q, c := lanesQueue(t, 9000)
	low(q, c)
	c.add(31 * time.Minute)
	if e := low(q, c); len(kinds(e, "lanes")) != 0 {
		t.Fatalf("31 min apart: %+v", e)
	}
	est, ce := warmQueue(t, 9000)
	low(est, ce)
	if e := low(est, ce); len(kinds(e, "lanes")) != 0 {
		t.Fatalf("estimate mode: %+v", e)
	}
	one, co := lanesQueue(t, 9000)
	one.SetBuildLanes(1)
	low(one, co)
	if e := low(one, co); len(kinds(e, "lanes")) != 0 {
		t.Fatalf("one build lane set: %+v", e)
	}
	a, _ := one.Ask(laneBuild("a"), nil)
	b, why := one.Ask(laneBuild("b"), nil)
	if a.State != Granted || b.State != Queued || !strings.Contains(why, "the build lane is busy") {
		t.Fatalf("slots.buildLanes 1: %s %s %q", a.State, b.State, why)
	}
}

// Another stop while stepped down moves the end on.
func TestAStopWhileSteppedDownExtendsIt(t *testing.T) {
	q, c := lanesQueue(t, 9000)
	low(q, c)
	low(q, c)
	c.add(20 * time.Minute)
	e := kinds(low(q, c), "lanes")
	if len(e) != 1 || !strings.Contains(e[0].Why, "another memory stop while stepped down") {
		t.Fatalf("a third stop: %+v", e)
	}
	c.add(15 * time.Minute) // past the first end, before the new one
	if e := kinds(q.Observe(c.sample(9000)), "lanes"); len(e) != 0 {
		t.Fatalf("reopened at the old end: %+v", e)
	}
}

// The commit floor tells none left from unread (Iris's nit on #980).
func TestTheCommitFloorNeedsAReadCommitLimit(t *testing.T) {
	q, c := lanesQueue(t, 9000)
	s := idle(c.t, 9000)
	s.CommitFree, s.CommitKnown = 0, true
	q.Observe(s)
	a, why := q.Ask(laneBuild("a"), nil)
	if a.State != Queued || !strings.Contains(why, "0 MB is left of the commit limit") {
		t.Fatalf("none left: %s %q", a.State, why)
	}
	s.CommitKnown = false
	q.Observe(s)
	if got, _ := q.Ticket(a.ID); got.State != Granted {
		t.Fatalf("unread: %s %q", got.State, q.Why(a.ID))
	}
}
