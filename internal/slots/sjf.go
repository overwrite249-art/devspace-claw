package slots

import (
	"fmt"
	"slices"
	"time"
)

// Shortest job first with aging (Mike #30574, TODO #977): Hermes waited
// 47 min for a 2-min run. A waiting heavy run whose own runs (two or more,
// whole ones: #962) all took ShortTier or less is short: shorts go ahead of
// the longer ones, the quickest first. A short one may also pass a head that
// waits, when that moves the head's predicted start (with the short counted
// as a run going: its time and its memory) by no more than PassStep and 20 %
// of the head's own predicted time, and the head's delay from passes stays
// within PassBudget in all (Iris, Hestia). A long run that has been passed
// for PassedFor goes ahead of the shorts (never starved); the lead's check
// is always first.

// shortTierLocked reports whether t is short for the order and for passing.
func (q *Queue) shortTierLocked(t *Ticket) bool {
	if t.Class != Heavy || t.Seed || t.Lead || q.rules.ShortTier <= 0 {
		return false
	}
	times := q.ownTimesLocked(t.Request)
	return len(times) >= shortRuns && slices.Max(times) <= q.rules.ShortTier
}

// promotedLocked reports whether a long run has been passed for PassedFor.
func (q *Queue) promotedLocked(t *Ticket) bool {
	return !t.passedSince.IsZero() && q.rules.PassedFor > 0 && q.now().Sub(t.passedSince) >= q.rules.PassedFor
}

// heavyBeforeLocked orders two waiting heavy runs (neither the lead's):
// promoted ones first (passed the longest first), then shorts (the quickest
// first), then the rest by heavyScoreLocked; 0 when it can't tell.
func (q *Queue) heavyBeforeLocked(a, b *Ticket) int {
	if pa, pb := q.promotedLocked(a), q.promotedLocked(b); pa != pb {
		return map[bool]int{true: -1, false: 1}[pa]
	} else if pa {
		return a.passedSince.Compare(b.passedSince)
	}
	if sa, sb := q.shortTierLocked(a), q.shortTierLocked(b); sa != sb {
		return map[bool]int{true: -1, false: 1}[sa]
	} else if sa {
		return int(slices.Max(q.ownTimesLocked(a.Request)) - slices.Max(q.ownTimesLocked(b.Request)))
	}
	sa, sb := q.heavyScoreLocked(a), q.heavyScoreLocked(b)
	switch {
	case sa < sb:
		return -1
	case sa > sb:
		return 1
	}
	return 0
}

// shortPassLocked says whether the short t may pass head, the heavy run
// waiting first, and by how much that delays head's predicted start.
func (q *Queue) shortPassLocked(t, head *Ticket) (time.Duration, bool) {
	if head == nil || head == t || head.Lead || head.Seed || !q.shortTierLocked(t) {
		return 0, false
	}
	before, ok := q.headStartWithLocked(head, nil)
	if !ok {
		return 0, false
	}
	after, ok := q.headStartWithLocked(head, t)
	if !ok {
		return 0, false
	}
	delay := max(0, after.Sub(before))
	step := q.rules.PassStep
	if took, _, known := q.predictLocked(head.Request); known {
		step = min(step, max(took/5, 12*time.Second)) // 20 % of the head's own time (Hestia)
	}
	if delay > step || head.passDelay+delay > q.rules.PassBudget {
		return 0, false
	}
	return delay, true
}

// passedNoteLocked is a waiting long run's line about being passed, for its
// reason; empty when it hasn't been.
func (q *Queue) passedNoteLocked(t *Ticket) string {
	if t.passedSince.IsZero() || t.State != Queued {
		return ""
	}
	since := q.now().Sub(t.passedSince)
	if q.promotedLocked(t) {
		return fmt.Sprintf("; passed by shorter runs for %s: it goes before them now", since.Round(time.Second))
	}
	return fmt.Sprintf("; passed by shorter runs for %s: first among them after %s", since.Round(time.Second), q.rules.PassedFor-since.Round(time.Second))
}
