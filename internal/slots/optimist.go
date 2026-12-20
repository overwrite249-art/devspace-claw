package slots

import (
	"math"
	"slices"
	"time"
)

// Optimistic admission (Zeus #30350, Mike OK #30352, TODO #972): every
// admission added the running runs' growth to their learned peaks as if all
// of them peaked in the same second; at 19:29 the train's check waited with
// 9.4 GB free and the CPU at 3 % because Boreas's chain, holding 60 MB, was
// counted to 4.3 GB. Peaks of different runs rarely coincide, but one of them
// will be reached (Iris, Hestia): the largest single growth counts in full,
// the others at GrowthShare. In full whatever the mode: a run with no count
// of its own, a fresh build, the lead's merge check. Only the second heavy
// place, the light runs and the backfill's head start are optimistic; the
// third place and past, the lead's check and anything while it runs, and any
// admission at CautiousCommit or more stay cautious. A grant optimism alone
// let in is Optimistic: the memory guard stops the newest of those first.

// Growth modes for slots.growth.
const (
	GrowthOptimistic = "optimistic"
	GrowthCautious   = "cautious"
	optimisticShare  = 0.25
)

// GrowthShareOf is the share a slots.growth mode counts the running runs'
// growth past the largest at: cautious 1, optimistic (the default) 0.25.
func GrowthShareOf(mode string) float64 {
	if mode == GrowthCautious {
		return 1
	}
	return optimisticShare
}

// SetGrowthShare sets GrowthShare on the running queue (slots.growth, live).
func (q *Queue) SetGrowthShare(share float64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if math.IsNaN(share) {
		share = 1
	}
	q.rules.GrowthShare = min(max(share, 0), 1)
}

// optimisticLocked reports whether the mode counts growth at a share now:
// not while the lead's merge check runs, nor at CautiousCommit or more, nor
// while a grant is being tried cautiously (Optimistic marking).
func (q *Queue) optimisticLocked() bool {
	r := q.rules
	if q.cautiousTry || r.GrowthShare >= 1 || r.Lanes() {
		return false // lanes count no growth (TODO #980)
	}
	if r.CautiousCommit > 0 && q.have && q.last.Commit >= r.CautiousCommit {
		return false
	}
	for _, g := range q.tickets {
		if g.State == Granted && g.Lead {
			return false
		}
	}
	return true
}

// shareFor is the growth share an admission of t counts at: GrowthShare when
// optimistic and t is not past the second heavy place, the lead's check only
// beside runs that may run again; 1 otherwise.
func (q *Queue) shareFor(t *Ticket) float64 {
	if !q.optimisticLocked() {
		return 1
	}
	if t.Lead {
		// The lead's check optimistically too (Zeus, #30391), but only when
		// every heavy run going could be stopped and asked again: the guard
		// never stops the check, so the risk is theirs (Iris #30395).
		if !q.everyHeavyRerunnableLocked() {
			return 1
		}
		return q.rules.GrowthShare
	}
	if t.Class == Heavy {
		heavy, _ := q.countsLocked()
		if heavy+q.unclaimed > q.rules.MaxHeavy {
			return 1 // the third place and past: the least slack (Iris)
		}
	}
	return q.rules.GrowthShare
}

// fullGrowth reports whether a running run's growth counts in full in every
// mode: no count of its own, a fresh build, the lead's merge check.
func (q *Queue) fullGrowth(g *Ticket) bool {
	if g.Lead || freshBuild(g.Command) {
		return true
	}
	_, ok := q.besideLocked(g.Request)
	return !ok
}

// growthSum adds the runs' growths: the full ones in full, the largest of
// the rest at largestShare, the others at share.
func growthSum(full uint64, shared []uint64, share, largestShare float64) uint64 {
	if len(shared) == 0 {
		return full
	}
	largest := slices.Max(shared)
	var rest uint64
	for _, g := range shared {
		rest += g
	}
	rest -= largest
	return full + uint64(float64(largest)*largestShare) + uint64(float64(rest)*share)
}

// peaksFor is what the running runs may still take, for t's admission with
// own its count and left its margin: the growth at t's share (shareFor),
// the largest at LargestShare only when every heavy run going may run again
// and what is left of the commit limit still holds the whole growth
// uncounted, so a coinciding peak pages for the guard's 30 s at worst and
// never fails an allocation (Iris #30416); else the largest in full.
func (q *Queue) peaksFor(t *Ticket, own, left uint64) uint64 {
	share, largest := q.shareFor(t), 1.0
	if share < 1 && q.rules.LargestShare < 1 && q.everyHeavyRerunnableLocked() {
		if all := q.toPeaksLocked(1, 1); q.have && q.last.CommitFree >= own+all+left {
			largest = min(max(q.rules.LargestShare, 0), 1)
		}
	}
	return q.toPeaksLocked(share, largest)
}

// everyHeavyRerunnableLocked reports whether every heavy run going may be
// stopped and asked again (Rerunnable).
func (q *Queue) everyHeavyRerunnableLocked() bool {
	for _, g := range q.tickets {
		if g.State == Granted && g.Class == Heavy && !Rerunnable(g.Command) {
			return false
		}
	}
	return true
}

// SetLargestShare sets LargestShare live (slots.largestShare), within [0, 1]
// (Zeus #30759: the guard and the re-queue are the net; Iris's guards above
// still hold it to rerunnable runs and commit room).
func (q *Queue) SetLargestShare(share float64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if math.IsNaN(share) || share < 0 {
		share = 1
	}
	q.rules.LargestShare = min(share, 1)
}

// optimisticKillFor is KillFor in optimistic mode: a run optimism let in is
// stopped sooner (Iris, Hestia: paging starts well before a minute).
func (r Rules) killFor() time.Duration {
	if (r.GrowthShare < 1 || r.Lanes()) && r.OptimisticKillFor > 0 { // lanes too (TODO #980)
		return r.OptimisticKillFor
	}
	return r.KillFor
}
