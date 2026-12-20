package slots

import (
	"slices"
	"time"
)

// Runs that did not go the distance (Hestia #29533, TODO #962): a chain
// whose build failed to compile after 11 s still exits 0 when it echoes its
// own status, and its time taught the queue that the full build and tests
// (minutes) were short: the re-queue was "predicted 11 s: short, it may
// start beside the long ones". So a short heavy run needs two or more runs
// of its own, the longest of them short (shortHeavyLocked), and a run far
// under its worktree's runs of the command is held until another agrees
// (WentTheDistance).

const (
	// cutRun and cutShare make a run suspect: under cutRun and under
	// 1/cutShare of the median of its worktree's last runs of the command.
	cutRun   = time.Minute
	cutShare = 4
	// shortRuns is how many of its own runs a short heavy run needs.
	shortRuns = 2
)

// WentTheDistance reports whether a run of r that ended by itself (exit 0)
// after took counts as a whole run: its time is learned and its peak taken
// as measured. A run under cutRun and under a quarter of the median of its
// worktree's last runs of the command is suspect: the first one is held
// (not learned, its peak only a floor), and a second in a row within twice
// or half of it counts (a build that got warm, not a broken one).
func (q *Queue) WentTheDistance(r Request, took time.Duration) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	key := worktreeKey(r)
	held, wasHeld := q.suspect[key]
	delete(q.suspect, key)
	runs := q.wtTimes[key]
	if r.Worktree == "" || took >= cutRun || len(runs) == 0 || took*cutShare >= median(runs) {
		return true
	}
	if wasHeld && took <= 2*held && held <= 2*took {
		return true
	}
	if q.suspect == nil {
		q.suspect = map[string]time.Duration{}
	}
	q.suspect[key] = took
	return false
}

// ownTimesLocked are the run times a short heavy run is judged by: its
// worktree's last runs of the command, else of its one kind there, else the
// command's in the repository; the first with shortRuns or more.
func (q *Queue) ownTimesLocked(r Request) []time.Duration {
	if times := q.wtTimes[worktreeKey(r)]; len(times) >= shortRuns {
		return times
	}
	if kinds := kindsOf(r.Command); len(kinds) == 1 {
		if here, _ := kindKeys(r, kinds[0]); here != "" && len(q.kindTimes[here]) >= shortRuns {
			return q.kindTimes[here]
		}
	}
	if times := q.times[peakKey(r)]; len(times) >= shortRuns {
		return times
	}
	return nil
}

// shortByOwnRunsLocked reports whether r's own runs make it short: two or
// more, the longest at most ShortHeavyRun.
func (q *Queue) shortByOwnRunsLocked(r Request) bool {
	times := q.ownTimesLocked(r)
	return len(times) >= shortRuns && slices.Max(times) <= q.rules.ShortHeavyRun
}
