package slots

import (
	"fmt"
	"slices"
	"time"
)

// Backfill (TODO #894): a heavy run predicted to be short starts beside the
// long ones instead of queueing behind them, and the heavy runs waiting go
// shortest-predicted first, with aging so a long one is never starved.
// Measured before (a day's 699 slot runs on the PC): the 259 heavy runs that
// took under 60 s waited a median 72 s, a mean 203 s, p90 610 s, at most
// 25 min (878 min in all); 71 of them waited over 5 min, mostly behind
// 5-minute builds in the same queue.

// maxWorktreeTimes is how many worktree-and-command run time lists are kept.
const maxWorktreeTimes = 512

// unknownHeavyRun is what a heavy run with no learned time counts as in the
// waiting order: long, so a known short one goes first.
const unknownHeavyRun = 10 * time.Minute

// worktreeKey names r's command in its own worktree: one worktree's
// incremental builds take seconds while the same build in a fresh one takes
// minutes, so the run time is learned per worktree too (peakKey is per
// repository).
func worktreeKey(r Request) string {
	return r.Worktree + "\t" + peakKey(r)
}

// ranHereLocked records took for r's worktree (Ran holds the lock).
func (q *Queue) ranHereLocked(r Request, took time.Duration) {
	if r.Worktree == "" {
		return
	}
	key := worktreeKey(r)
	if _, ok := q.wtTimes[key]; !ok {
		q.wtTimeOrder = append(q.wtTimeOrder, key)
	}
	q.wtTimes[key] = lastTimes(append(q.wtTimes[key], took))
	for len(q.wtTimeOrder) > maxWorktreeTimes {
		delete(q.wtTimes, q.wtTimeOrder[0])
		q.wtTimeOrder = q.wtTimeOrder[1:]
	}
}

// predictLocked is how long r is expected to run: the median of its
// worktree's last runs of the command, else of its kind's there (kind.go),
// else of the command's last runs in the repository, else of its kind's in
// its -wt folder; from says which. False when none has run.
func (q *Queue) predictLocked(r Request) (took time.Duration, from string, ok bool) {
	if times := q.wtTimes[worktreeKey(r)]; len(times) > 0 {
		sorted := slices.Clone(times)
		slices.Sort(sorted)
		return sorted[len(sorted)/2], fmt.Sprintf("its worktree's last %d run(s)", len(sorted)), true
	}
	if took, from, ok := q.kindPredictLocked(r, false); ok {
		return took, from, true
	}
	if took, ok := q.tookLocked(r); ok {
		return took, "the command's last runs", true
	}
	return q.kindPredictLocked(r, true)
}

// shortHeavyLocked reports whether t is a short heavy run: two or more runs
// of its own, the longest at most ShortHeavyRun (distance.go, TODO #962).
// A seed rebuild never is: it yields to every run.
func (q *Queue) shortHeavyLocked(t *Ticket) bool {
	if t.Class != Heavy || t.Seed || q.rules.ShortHeavyRun <= 0 {
		return false
	}
	return q.shortByOwnRunsLocked(t.Request)
}

// shortHeavyRunningLocked reports whether a short heavy run is granted: one
// at a time takes the place beside.
func (q *Queue) shortHeavyRunningLocked() bool {
	for _, g := range q.tickets {
		if g.State == Granted && g.Class == Heavy && g.Short {
			return true
		}
	}
	return false
}

// heavyScoreLocked orders the heavy runs waiting: the predicted run time
// less the time waited, so the shortest go first and each second waited
// counts as a second less to run (a 10 min build that waited 10 min ties
// with a fresh one of 0 s): a long run waits at most about its own predicted
// time behind a stream of shorter ones, never forever.
func (q *Queue) heavyScoreLocked(t *Ticket) time.Duration {
	took, _, ok := q.predictLocked(t.Request)
	if !ok {
		took = unknownHeavyRun
	}
	return took - q.now().Sub(t.Asked)
}

// Predicted says what a queued or running ticket is expected to take, for
// its reply and the page: "predicted to run about 13 s (its worktree's last
// 3 run(s))"; empty with nothing learned.
func (q *Queue) Predicted(id int) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	t, ok := q.tickets[id]
	if !ok {
		return ""
	}
	took, from, known := q.predictLocked(t.Request)
	if !known {
		return ""
	}
	short := ""
	if q.shortHeavyLocked(t) {
		short = ": short, it may start beside the long ones"
	}
	return fmt.Sprintf("predicted to run about %s (%s)%s", aboutTime(took), from, short)
}

// aboutTime is a run time for people: "13 s", "4 min 10 s", "1 h 5 min".
func aboutTime(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d/time.Second))
	case d < time.Hour:
		if s := int(d%time.Minute) / int(time.Second); s != 0 {
			return fmt.Sprintf("%d min %d s", int(d/time.Minute), s)
		}
		return fmt.Sprintf("%d min", int(d/time.Minute))
	}
	return aboutMinutes(d)
}
