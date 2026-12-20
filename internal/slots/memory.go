package slots

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Heavy runs side by side as memory allows (Zeus F3, TODO #939): a warm
// incremental build counts at its own worktree's last runs, not at the
// folder's cold builds, and runs past the first two places start while the
// peaks fit, the CPU is not busy and the last heavy grant has shown.

// freshWords make a run build from nothing: its worktree's own last runs say
// nothing of it, so they don't count for it (Iris on #939).
var freshWords = map[string]bool{"clean": true, "--fresh": true, "--clean-first": true, "rebuild": true,
	"--rebuild": true, "distclean": true, "--no-cache": true}

// freshBuild reports whether cmd has a build step that starts from nothing.
func freshBuild(cmd string) bool {
	for _, step := range buildSteps(cmd) {
		for _, w := range step {
			if freshWords[strings.ToLower(w)] {
				return true
			}
		}
	}
	return false
}

// besideSource says where besideLocked's count comes from.
type besideSource int

const (
	besideNone     besideSource = iota
	besideWorktree              // every kind at its worktree's own last runs
	besideFolder                // a kind at its folder's runs: an estimate
	besideCommand               // the command's last runs (in its folder)
	besideDeclared              // some kinds' runs, its declaration for the rest (TODO #966)
)

// besideLocked is what r counts at beside another heavy run, and what a
// running one may still reach: per kind, the most of its worktree's own last
// runs of it, else of its folder's last ones, else the most of its command's
// last runs. The most, not the median that predicts and orders: an
// under-estimate is what runs the machine out of memory (Iris, Hestia on
// #939).
func (q *Queue) besideLocked(r Request) (uint64, bool) {
	peak, _, src := q.besideWhyLocked(r, true)
	return peak, src != besideNone
}

// ownBesideLocked is besideLocked from r's own runs only, its worktree's or
// its command's, never the folder's kinds: what makes a run small enough for
// the small rule (smallLocked), as a learned peak did before #939.
func (q *Queue) ownBesideLocked(r Request) (uint64, bool) {
	peak, _, src := q.besideWhyLocked(r, false)
	return peak, src != besideNone
}

// besideWhyLocked is besideLocked with where the count comes from; folderToo
// lets a kind count at its folder's runs when its worktree has none.
func (q *Queue) besideWhyLocked(r Request, folderToo bool) (uint64, string, besideSource) {
	// By its kinds, which an ad-hoc command line shares with the ones before it
	// (build.cmd release, make tidy-changed); a fresh build by its folder's.
	if kinds := kindsOf(r.Command); len(kinds) > 0 {
		fresh := freshBuild(r.Command)
		var most uint64
		how := ""
		src := besideWorktree
		all := true
		for _, kind := range kinds {
			here, folder := kindKeys(r, kind)
			if here == "" {
				all = false
				break
			}
			if runs := q.kindPeaks[here]; len(runs) > 0 && !fresh {
				if p := max(slices.Max(runs), kindFloor); p > most || how == "" {
					most, how = p, fmt.Sprintf("%s's last runs in its worktree (%d MB)", kind, p/MB)
				}
				continue
			}
			// A fresh build by the most of the folder's whole history of the kind
			// (kindFolderRuns): its last ones are mostly warm (Hestia F1 on #939).
			runs := lastN(q.kindPeaks[folder], peakRuns)
			if fresh {
				runs = q.kindPeaks[folder]
			}
			if len(runs) == 0 || !folderToo {
				all = false
				continue // the others still count for a stand-in (TODO #966)
			}
			src = besideFolder
			if p := max(slices.Max(runs), kindFloor); p > most || how == "" {
				most, how = p, fmt.Sprintf("%s's last runs in %s (%d MB)", kind, parentOf(r.Worktree), p/MB)
			}
		}
		if all {
			if half, ok := q.halfCountLocked(r); ok && half < most {
				return half, fmt.Sprintf("its runs at half the jobs (%d MB)", half/MB), src // TODO #963
			}
			return most, how, src
		}
	}
	if runs := q.peaks[peakKey(r)]; len(runs) > 0 {
		most := slices.Max(runs)
		return most, fmt.Sprintf("the command's last runs (%d MB)", most/MB), besideCommand
	}
	// A kind that only runs inside chains (kiri-tests*) never gets runs of its
	// own, the chain's peak going to its heaviest kind: the kinds with runs and
	// the declaration for the rest, max-type only and one kind learned at least
	// (Hestia #29913, Iris; TODO #966).
	if peak, ok := q.partialStandInLocked(r, folderToo); ok {
		decl, _, _ := q.declaredLocked(r)
		return peak, fmt.Sprintf("its kinds' runs and its declaration in %s (%d MB)", r.Declared.Path, decl/MB), besideDeclared
	}
	return 0, "", besideNone
}

// liveSettle and liveShare make the live cap: a run going that has run
// liveSettle with its top under liveShare of its count counts at twice its
// top, unknownFloor at least (Zeus F3 on TODO #939: the first devspace-go
// train check counted at 8000 MB for its whole run while it held 0.9 GB, and
// eight runs waited behind it). Builds reach most of their peak early; a tidy
// grows later, hence the 2x.
const (
	liveSettle = 60 * time.Second
	liveShare  = 3
)

// liveCapLocked is count for an unknown run going, or less by the live cap.
// Only a count from no runs of its own (unknownPeakLocked, the placeholder)
// is capped, never a learned one, and never the lead's merge check: a
// multi-phase run's top at 60 s says little of its peak (Iris, Hestia m1 on
// TODO #939), nor a declared one (TODO #960). The cap is set once, from the top when it first applies
// (capTop), and a run whose top passes it counts at its full count again
// for the rest of its run: passing it says it is the multi-phase kind.
func (q *Queue) liveCapLocked(g *Ticket, count uint64) uint64 {
	if g.uncapped || g.Lead || g.Declared != nil || g.Top == 0 || g.Granted.IsZero() || q.now().Sub(g.Granted) < liveSettle {
		return count
	}
	if g.capTop == 0 {
		if g.Top*liveShare > count {
			return count
		}
		g.capTop = g.Top
	}
	limit := max(2*g.capTop, unknownFloor)
	if g.Top > limit {
		g.uncapped = true
		return count
	}
	return min(count, limit)
}

// runningCountLocked is what a run going counts at: besideLocked, else
// unknownPeakLocked under the live cap.
func (q *Queue) runningCountLocked(g *Ticket) uint64 {
	if peak, ok := q.besideLocked(g.Request); ok {
		return peak
	}
	return q.liveCapLocked(g, q.unknownPeakLocked(g))
}

// heavyPlaces is how many heavy runs may run at once: MaxHeavy and the one
// beside it, or MaxHeavyByMemory when that is more.
func (r Rules) heavyPlaces() int {
	return max(r.MaxHeavy+1, r.MaxHeavyByMemory)
}

// moreHeavyLocked says why t cannot take a place past the first two
// (MaxHeavy and the one beside): t and every running run must have a known
// peak, no build outside the queue, the CPU not busy, and the last heavy
// grant MoreHeavyGap ago, so the free memory and the CPU it reads have the
// last one in them (Iris, Hestia on #939). The peaks' room is the second
// place's count (secondHeavyLocked). Empty when it can.
func (q *Queue) moreHeavyLocked(t *Ticket) string {
	r := q.rules
	if q.unclaimed > 0 {
		return "a third waits: the builds outside the queue have no learned peak"
	}
	if t.Seed {
		return "a seed never runs beside"
	}
	if _, _, src := q.besideWhyLocked(t.Request, false); src != besideWorktree {
		// The place with the least slack: its own runs, never a folder's
		// estimate (Hestia F2 on #939).
		return "a third waits: this command has no runs of its own in its worktree yet"
	}
	for _, c := range []Class{Heavy, Light} {
		if _, unknown := q.growthLocked(c, 1); unknown != nil {
			return fmt.Sprintf("a third waits: %s's running %s has no learned peak yet", who(unknown.Agent), strings.TrimSpace(string(c)+" run "+itemOf(unknown)))
		}
	}
	if cpu, ok := q.recentCPULocked(); ok {
		gate := r.ThirdHeavyCPU
		if r.HeavyCPU > 0 && (gate == 0 || r.HeavyCPU < gate) {
			gate = r.HeavyCPU
		}
		if gate > 0 && cpu >= gate {
			return fmt.Sprintf("a third waits while the CPU is busy (%.0f%% over the last samples, %.0f%% or more holds a third)", cpu, gate)
		}
	}
	if r.MoreHeavyGap > 0 && !q.granted.IsZero() {
		if since := q.now().Sub(q.granted); since < r.MoreHeavyGap {
			return fmt.Sprintf("a third waits %s more: the last heavy grant, %s ago, may not show in memory and CPU yet", (r.MoreHeavyGap - since).Round(time.Second), since.Round(time.Second))
		}
	}
	return ""
}
