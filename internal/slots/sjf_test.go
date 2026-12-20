package slots

import (
	"strings"
	"testing"
	"time"
)

// sjfQueue: a warm build "a" (3000 MB, 5 min) runs; "h" learned at 6000 MB
// and 6 min, "s" at 1000 MB and 2 min (twice), on 9000 MB free.
func sjfQueue(t *testing.T) (*Queue, *clock) {
	t.Helper()
	q, c := warmQueue(t, 9000)
	for _, r := range []struct {
		wt   string
		mb   uint64
		took time.Duration
	}{{"a", 3000, 5 * time.Minute}, {"h", 6000, 6 * time.Minute}, {"s", 1000, 2 * time.Minute}} {
		for range 2 {
			q.Learn(warmBuild(r.wt), r.mb*MB, true)
			q.Ran(warmBuild(r.wt), r.took)
		}
	}
	if a, _ := q.Ask(warmBuild("a"), nil); a.State != Granted {
		t.Fatal("a")
	}
	return q, c
}

// A short run asked later is ordered before a long one (Mike #30574).
func TestAShortRunGoesBeforeALongOne(t *testing.T) {
	q, _ := sjfQueue(t)
	q.Observe(idle(q.now(), 4000)) // nothing fits: both wait
	h, _ := q.Ask(warmBuild("h"), nil)
	s, _ := q.Ask(warmBuild("s"), nil)
	q.mu.Lock()
	order := q.waitingLocked()
	q.mu.Unlock()
	if len(order) != 2 || order[0].ID != s.ID || order[1].ID != h.ID {
		t.Errorf("the order: %v, want s (2 min) before h (6 min)", []int{order[0].ID, order[1].ID})
	}
}

// A short passes a head that waits for memory when it ends before the head
// could start anyway; not when it would push the head's start past the step.
func TestAShortPassesAHeadThatWaitsWhenItCostsLittle(t *testing.T) {
	q, c := sjfQueue(t)
	c.add(3 * time.Minute) // a ends in 2 min: then h fits
	q.Observe(idle(c.t, 9000))
	q.Bump("h") // h goes first in its class: the head
	h, why := q.Ask(warmBuild("h"), nil)
	if h.State != Queued {
		t.Fatalf("h: %s %q", h.State, why)
	}
	// s takes 3 min at most (1.5 x 2): it ends a minute after h could start,
	// within 20 % of h's 6 min; the backfill (no later than the head) wouldn't.
	s, why := q.Ask(warmBuild("s"), nil)
	q.mu.Lock()
	delay := q.tickets[h.ID].passDelay
	q.mu.Unlock()
	if s.State != Granted || delay != time.Minute {
		t.Fatalf("s past h: %s %q, h delayed %s; want granted, 1 min", s.State, why, delay)
	}
	q.Release(s.ID)
	// Now s would end after a: it pushes h's start by its own time.
	for range 2 {
		q.Ran(warmBuild("s"), 8*time.Minute) // its runs now take 8 min: not short any more
	}
	s2, why := q.Ask(warmBuild("s"), nil)
	if s2.State != Queued {
		t.Errorf("an 8-min s behind the head: %s %q", s2.State, why)
	}
}

// A long run passed for PassedFor goes before the shorts.
func TestALongRunPassedTenMinutesGoesFirst(t *testing.T) {
	q, c := sjfQueue(t)
	q.Observe(idle(c.t, 4000))
	h, _ := q.Ask(warmBuild("h"), nil)
	q.mu.Lock()
	q.tickets[h.ID].passedSince = c.t
	q.mu.Unlock()
	c.add(11 * time.Minute)
	s, _ := q.Ask(warmBuild("s"), nil)
	q.mu.Lock()
	order := q.waitingLocked()
	note := q.passedNoteLocked(q.tickets[h.ID])
	q.mu.Unlock()
	if order[0].ID != h.ID || order[1].ID != s.ID {
		t.Errorf("after 11 min passed: %v, want h first", []int{order[0].ID, order[1].ID})
	}
	if !strings.Contains(note, "it goes before them now") {
		t.Errorf("its note: %q", note)
	}
}
