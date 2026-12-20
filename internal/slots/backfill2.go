package slots

import (
	"slices"
	"time"
)

// Past a head that doesn't fit (Zeus, TODO #939 at 14:05): Circe's tidy
// (9.5 GB beside Leto's build) waited at the head of the heavy queue and
// every run behind her waited too, Artemis's predicted at 1m52 among them,
// though it fit beside Leto. A heavy run may start past the waiting head when
// it fits now and is predicted to end before the head can start: when enough
// of the heavy runs going have ended (by their predictions) for the head to
// fit. The head's wait doesn't grow.

// backfillLocked reports whether heavy t may start past the heavy runs
// waiting ahead of it: its prediction ends no later than headStartLocked of
// the first one waiting. Every heavy run going needs a prediction it hasn't
// run past (an overdue one may end any moment, and then the head goes). Not
// a seed; not with nothing running (then memory, not a place, holds the
// head, and a run beside would only take more of it).
func (q *Queue) backfillLocked(t *Ticket) bool {
	if !q.rules.BackfillHeavy || t.Class != Heavy || t.Seed {
		return false
	}
	took, ok := q.longTookLocked(t.Request)
	if !ok {
		return false
	}
	var head *Ticket
	for _, w := range q.waitingLocked() {
		if w.Class == Heavy && w.ID != t.ID {
			head = w
			break
		}
	}
	if head == nil {
		return false
	}
	start, ok := q.headStartLocked(head)
	return ok && !q.now().Add(took).After(start.Add(q.rules.BackfillSlack))
}

// longTookLocked is how long r may run, for a run past the head: the most of
// its worktree's last runs (three or more), else its prediction and half
// again: a median overrun is the head's extra wait (Hestia n1 on #939).
func (q *Queue) longTookLocked(r Request) (time.Duration, bool) {
	if times := q.wtTimes[worktreeKey(r)]; len(times) >= 3 {
		return slices.Max(times), true
	}
	took, _, ok := q.predictLocked(r)
	if ok && took < cutRun && len(q.ownTimesLocked(r)) < shortRuns {
		return 0, false // one quick run says too little: it may have been a broken one (TODO #962)
	}
	return took + took/2, ok
}

// headStartLocked is when head can start by the predictions: the end of the
// heavy run going after whose end (with the ones ending before it) head's
// count and the second place's margin fit in what is free now plus what
// they held. False when a run going has no prediction, has run past it, or
// none runs.
func (q *Queue) headStartLocked(head *Ticket) (time.Time, bool) {
	return q.headStartWithLocked(head, nil)
}

// headStartWithLocked is headStartLocked with extra, a waiting run, counted
// as if it started now: it ends at its longTookLocked and holds its count
// until then (a short passing the head, TODO #977).
func (q *Queue) headStartWithLocked(head, extra *Ticket) (time.Time, bool) {
	type going struct {
		end    time.Time
		mem    uint64 // what it holds now: free once it ended
		growth uint64 // what it may still take before its peak (in toPeaks): no more once it ended
	}
	now := q.now()
	var runs []going
	for _, g := range q.tickets {
		if g.State != Granted || g.Class != Heavy {
			continue
		}
		took, _, known := q.predictLocked(g.Request)
		if !known {
			return time.Time{}, false
		}
		end := g.Granted.Add(took)
		if !end.After(now) {
			return time.Time{}, false // overdue: it may end now, and the head goes then
		}
		peak := q.runningCountLocked(g) // as toPeaksLocked counts it
		runs = append(runs, going{end: end, mem: g.Mem, growth: peak - min(peak, g.Mem)})
	}
	var extraCount uint64
	if extra != nil {
		took, ok := q.longTookLocked(extra.Request)
		if !ok {
			return time.Time{}, false
		}
		count, known := q.besideLocked(besideReq(extra.Request))
		if !known {
			return time.Time{}, false
		}
		extraCount = count
		runs = append(runs, going{end: now.Add(took), growth: count})
	}
	if len(runs) == 0 {
		return time.Time{}, false
	}
	slices.SortFunc(runs, func(a, b going) int { return a.end.Compare(b.end) })
	own, ok := q.besideLocked(besideReq(head.Request))
	if !ok {
		own = q.rules.UnknownHeavyPeak
	}
	need := own + q.rules.SecondHeavyLeft + q.peaksFor(head, own, q.rules.SecondHeavyLeft) + extraCount
	free := q.last.Free
	for _, r := range runs {
		free += r.mem               // what it held frees
		need -= min(need, r.growth) // and what it might still have taken is no longer to come (Hestia n2)
		if need <= free {
			return r.end, true
		}
	}
	return runs[len(runs)-1].end, true // all of them ended: it goes then, or memory holds it
}
