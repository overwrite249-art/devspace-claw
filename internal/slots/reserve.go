package slots

import (
	"fmt"
	"strings"
	"time"
)

// The merge check's reserve (Zeus, TODO #1375: Calx train checks 171 and 184
// died of OutOfMemory while build lanes ran beside them). Lanes mode admits
// builds by the machine floors only, whatever their peaks (Mike #30784), so a
// build granted while a check is at 2 GB of its 7 GB peak took what the check
// still needed. Now a build-lane run also leaves the merge checks their room:
// each running check's peak less what it holds now, and a waiting check's
// whole peak (it goes first), both with a margin; builds beside builds stay
// as they were.

// mergeMarginShare and mergeMarginMin pad a check's learned peak: sampling
// misses the linker's short spike, and the code grows (Iris p2 on #1375).
const (
	mergeMarginShare = 0.15
	mergeMarginMin   = 500 * MB
)

// mergeFairWait is how long a run waits before the merge checks asked after it
// stop holding it back (Zeus, TODO #1396: with a kiri and a Calx check both
// going, 12.9 GB reserved kept a build waiting 12 min while the checks used
// 2 GB). Past it the run counts only the reserve of the checks that were there
// first, and must still fit the memory actually free beside its own peak.
const mergeFairWait = 5 * time.Minute

// smallPassPeak and smallPassFree: a run whose learned peak is at most
// smallPassPeak isn't held to the merge checks' reserve while the memory free
// now leaves smallPassFree beside it (Zeus, TODO #1396).
const (
	smallPassPeak = 1500 * MB
	smallPassFree = 1000 * MB
)

// mergePeakLocked is what merge check g may reach: the median of its
// command's last runs' peaks (TODO #1396, Zeus: the most of them kept one
// run's spike, 8 GB beside runs of 4, reserved for every later check, and the
// commit guard and the memory guard are the net for a spike), else what a
// running run counts at, padded by the margin.
func (q *Queue) mergePeakLocked(g *Ticket) uint64 {
	var peak uint64
	if runs := q.peaks[peakKey(g.Request)]; len(runs) > 0 {
		peak = median(runs)
	} else if g.State == Granted {
		peak = q.runningCountLocked(g)
	} else if est, _, ok := q.estimateLocked(g.Request); ok {
		peak = est
	} else {
		peak = q.rules.UnknownHeavyPeak
	}
	return padded(peak)
}

// padded is a merge check's peak with its margin.
func padded(peak uint64) uint64 {
	return peak + max(uint64(float64(peak)*mergeMarginShare), mergeMarginMin)
}

// mergeCommitPeakLocked is mergePeakLocked for the commit limit: the most of
// its learned commit peaks, padded, else its working-set one (TODO #1378).
func (q *Queue) mergeCommitPeakLocked(g *Ticket) uint64 {
	if peak, ok := q.commitPeakLocked(g.Request); ok {
		return padded(peak)
	}
	return q.mergePeakLocked(g)
}

// mergeReserveLocked is the memory the merge checks other than t may still
// take: a running one's padded peak less its memory now (none past it, Iris
// p5), a waiting one's padded peak whole when its repository's lane is free
// (one behind a running check of its own repository can't start beside it);
// and who they are, for the text.
func (q *Queue) mergeReserveLocked(t *Ticket) (uint64, []string) {
	sum, _, who, _ := q.mergeReservesLocked(t)
	return sum, who
}

// agedPast says whether merge check g no longer holds back waiting run t: t
// has waited longer than mergeFairWait and g was asked after it (TODO #1396).
func (q *Queue) agedPast(t, g *Ticket) bool {
	return t.ID >= 0 && t.State == Queued && !t.Asked.IsZero() && g.Asked.After(t.Asked) &&
		q.now().Sub(t.Asked) > mergeFairWait
}

// mergeReservesLocked is mergeReserveLocked with the commit limit's reserve
// too: each check's padded commit peak less its commit now (TODO #1378); and
// the checks it no longer counts for t, aged past them (TODO #1396).
func (q *Queue) mergeReservesLocked(t *Ticket) (uint64, uint64, []string, []string) {
	var sum, commit uint64
	var who, waived []string
	merges := q.mergesLocked()
	for _, g := range q.tickets {
		if g.ID == t.ID || !inMergeLane(g) || g.Class != Heavy {
			continue
		}
		if q.agedPast(t, g) {
			waived = append(waived, g.Worktree)
			continue
		}
		peak, cpeak := q.mergePeakLocked(g), q.mergeCommitPeakLocked(g)
		switch g.State {
		case Granted:
			if now := commitNow(g); cpeak > now {
				commit += cpeak - now
			}
			if peak > g.Mem {
				sum += peak - g.Mem
				who = append(who, fmt.Sprintf("the merge check in %s may still take %d of its %d MB", g.Worktree, (peak-g.Mem)/MB, peak/MB))
			}
		case Queued:
			if len(merges[repoKey(g)]) > 0 {
				continue
			}
			sum += peak
			commit += cpeak
			who = append(who, fmt.Sprintf("the merge check waiting for %s needs %d MB", g.Worktree, peak/MB))
		}
	}
	return sum, commit, who, waived
}

// buildOwnLocked is what run t counts at for the reserve, and how that is
// said: its learned peak, else the estimate, else UnknownHeavyPeak.
func (q *Queue) buildOwnLocked(t *Ticket) (uint64, string) {
	if peak, ok := q.peakLocked(t.Request); ok {
		return peak, fmt.Sprintf("%d MB", peak/MB)
	}
	if est, _, ok := q.estimateLocked(t.Request); ok {
		return est, fmt.Sprintf("%d MB, estimated", est/MB)
	}
	return q.rules.UnknownHeavyPeak, fmt.Sprintf("no learned peak: counted at %d MB", q.rules.UnknownHeavyPeak/MB) // Iris n2
}

// reserveLightPeak is the learned peak past which a light run counts against
// the merge checks' reserve too (Iris n1 on #1375: a light zig build reaches
// 1.8 GB); smaller ones, and light ones with none, pass as before.
const reserveLightPeak = 1000 * MB

// reservesFor says whether run t is held to the merge checks' reserve: a
// build-lane run, or a light one with a learned peak past reserveLightPeak.
func (q *Queue) reservesFor(t *Ticket) bool {
	if t.Class == Heavy {
		return !inMergeLane(t)
	}
	if t.Class != Light {
		return false
	}
	peak, ok := q.peakLocked(t.Request)
	return ok && peak > reserveLightPeak
}

// mergeReserveRefusalLocked says why build-lane run t waits for the merge
// checks' reserve: it at its count and their reserve must leave LaneFree of
// free memory and LaneCommitFree of the commit limit; empty when they do, or
// with no check running or waiting (so a run with nothing else going always
// starts: Iris p3).
func (q *Queue) mergeReserveRefusalLocked(t *Ticket) string {
	if !q.have || !q.reservesFor(t) {
		return ""
	}
	reserve, creserve, who, waived := q.mergeReservesLocked(t)
	if reserve == 0 && creserve == 0 && len(waived) == 0 {
		return ""
	}
	if len(waived) > 0 {
		who = append(who, fmt.Sprintf("waiting over %d min, the merge check asked after it (%s) doesn't hold it back", int(mergeFairWait.Minutes()), strings.Join(waived, ", ")))
	}
	r, s := q.rules, q.last
	own, ownHow := q.buildOwnLocked(t)
	// a small run passes the reserve when the memory free now holds it with
	// smallPassFree to spare (Zeus on #1396): the floors and the guards stay
	if _, learned := q.peakLocked(t.Request); learned && own <= smallPassPeak && s.Free >= own+smallPassFree {
		return ""
	}
	// the other runs going may still grow to their counts too, a run just
	// granted by its whole count: two builds can't both take the room the
	// check needs on one sample (Iris p4)
	var growth, cgrowth uint64
	for _, g := range q.tickets {
		if g.ID == t.ID || g.State != Granted || g.Class == Quiet || inMergeLane(g) {
			continue
		}
		c := q.runningCountLocked(g)
		if c > g.Mem {
			growth += c - g.Mem
		}
		// its commit count: its learned commit peak, else its working-set count (Iris q3)
		if p, ok := q.commitPeakLocked(g.Request); ok {
			c = p
		}
		if now := commitNow(g); c > now {
			cgrowth += c - now
		}
	}
	cown := own
	if p, ok := q.commitPeakLocked(t.Request); ok {
		cown = p
	}
	need := reserve + growth + own
	// aged past a check, a run still fits the memory free now (Zeus on #1396)
	if (reserve > 0 || len(waived) > 0) && s.Free < need+r.LaneFree {
		return fmt.Sprintf("%s: this run (%s)%s beside it would leave %d MB free, under %d", strings.Join(who, "; "), ownHow, growthNote(growth), int64(s.Free/MB)-int64(need/MB), r.LaneFree/MB)
	}
	if cneed := creserve + cgrowth + cown; r.LaneCommitFree > 0 && s.CommitKnown && s.CommitFree < cneed+r.LaneCommitFree {
		return fmt.Sprintf("%s; they may still commit %d MB: this run (%d MB of commit)%s beside them would leave %d MB of the commit limit, under %d", strings.Join(who, "; "), creserve/MB, cown/MB, growthNote(cgrowth), int64(s.CommitFree/MB)-int64(cneed/MB), r.LaneCommitFree/MB)
	}
	return ""
}

// MergeReserve is the merge checks' reserve now, for the board (0: none).
func (q *Queue) MergeReserve() uint64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.rules.Lanes() {
		return 0
	}
	sum, _ := q.mergeReserveLocked(&Ticket{ID: -1})
	return sum
}

// growthNote says the other runs' growth in a reserve refusal.
func growthNote(growth uint64) string {
	if growth == 0 {
		return ""
	}
	return fmt.Sprintf(" and the other runs' %d MB to their peaks", growth/MB)
}
