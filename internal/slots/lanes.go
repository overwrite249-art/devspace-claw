package slots

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Fixed lanes (Mike #30784, #30793; TODO #980): heavy runs take a lane, not
// a share of an estimate. One merge lane for the lead's merge check (trains),
// never lent to builds, so a train never waits for a build; BuildLanes build
// lanes for every other heavy run, in the shortest-first order with aging
// (sjf.go, TODO #977). A run starts when its lane is free and the machine
// floors hold (held, frozen, quiet, GrantGap, LaneFree, LaneCommitFree,
// MaxCommit, HoldDisk): no learned peak or estimate admits or refuses it;
// they only order the queue. The net is the memory guard: freeze, then stop
// the newest re-runnable build-lane run and ask it again (TODO #972, #973).
// The estimate mode keeps the admission by learned peaks (slots.mode).

// The modes of slots.mode.
const (
	ModeLanes    = "lanes"
	ModeEstimate = "estimate"
)

// ModeOf names a slots.mode value: estimate when it says so, else lanes
// (the server's default).
func ModeOf(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), ModeEstimate) {
		return ModeEstimate
	}
	return ModeLanes
}

// SetMode sets the admission mode live (slots.mode): lanes or estimate.
func (q *Queue) SetMode(mode string) {
	q.mu.Lock()
	q.rules.Mode = ModeOf(mode)
	granted := q.grantLocked()
	q.mu.Unlock()
	q.run(granted)
}

// Lanes reports whether heavy runs are admitted by lanes.
func (r Rules) Lanes() bool { return r.Mode == ModeLanes }

// buildLanes is how many build lanes there are: BuildLanes, 2 when unset.
func (r Rules) buildLanes() int {
	if r.BuildLanes > 0 {
		return r.BuildLanes
	}
	return 2
}

// inMergeLane reports whether t runs in a merge lane: the lead's merge check.
func inMergeLane(t *Ticket) bool { return t.Lead }

// RepoOf names the repository a run's worktree belongs to, the key of its
// merge lane (TODO #1287): "Calx-wt/train" and "Zig/Calx" are Calx's,
// "devspace-go-wt/apollo-x" devspace-go's. A worktree saved before (no
// repository of its own) derives the same way (Iris p3); an empty one is
// "", which is one lane as before.
func RepoOf(worktree string) string {
	parts := strings.FieldsFunc(strings.TrimSpace(worktree), func(r rune) bool { return r == '/' || r == '\\' })
	if len(parts) == 0 {
		return ""
	}
	if len(parts) >= 2 {
		if parent := parts[len(parts)-2]; strings.HasSuffix(parent, "-wt") && len(parent) > 3 {
			return strings.TrimSuffix(parent, "-wt")
		}
	}
	return parts[len(parts)-1]
}

// repoOf is t's merge lane: its worktree's repository, as typed (for the
// board). The lane is derived only, not handed down by the train: every
// train checks in its repository's '<repo>-wt/train' (Iris n1).
func repoOf(t *Ticket) string { return RepoOf(t.Worktree) }

// repoKey is the merge lane's key: the repository without case, as Windows
// paths are ('Calx-wt	rain' and 'calx-wt/train' are one lane: Iris m1).
func repoKey(t *Ticket) string { return strings.ToLower(repoOf(t)) }

// laneOf is the key grantLocked blocks a waiting run under: its class, or
// for a heavy run in lanes mode its lane, so a waiting merge check and a
// waiting build never hold each other back, nor two repositories' merge
// checks (one merge lane per repository, TODO #1287).
func (q *Queue) laneOf(t *Ticket) Class {
	if t.Class == Heavy && q.rules.Lanes() && inMergeLane(t) {
		return Heavy + "-merge:" + Class(repoKey(t))
	}
	return t.Class
}

// mergesLocked are the granted merge checks by repository key (TODO #1287).
func (q *Queue) mergesLocked() map[string][]*Ticket {
	out := map[string][]*Ticket{}
	for _, g := range q.tickets {
		if g.State == Granted && g.Class == Heavy && inMergeLane(g) {
			out[repoKey(g)] = append(out[repoKey(g)], g)
		}
	}
	return out
}

// lanesLocked are the granted heavy runs per lane: the merge lanes' (all
// repositories) and the build lanes' (builds outside the queue count in a
// build lane each), with who holds the build lanes.
func (q *Queue) lanesLocked() (merge, build int, holders []string) {
	var builds []*Ticket
	for _, g := range q.tickets {
		if g.State != Granted || g.Class != Heavy {
			continue
		}
		if inMergeLane(g) {
			merge++
			continue
		}
		builds = append(builds, g)
	}
	byGrant(builds) // the map's order is random: the oldest first, as the board letters them
	for _, g := range builds {
		build++
		holders = append(holders, strings.TrimSpace(who(g.Agent)+" "+strings.TrimPrefix(itemOf(g), "for ")))
	}
	for range q.unclaimed {
		build++
		holders = append(holders, "a build outside the queue")
	}
	return merge, build, holders
}

// laneRefusalLocked says why heavy t cannot take its lane now; empty when it
// can. The floors come after (laneFloorLocked).
func (q *Queue) laneRefusalLocked(t *Ticket) string {
	_, build, holders := q.lanesLocked()
	if inMergeLane(t) {
		return q.mergeRefusalLocked(t)
	}
	lanes := q.buildLanesLocked()
	if build >= lanes {
		what := "both build lanes are busy"
		switch {
		case q.steppedDownLocked():
			what = fmt.Sprintf("one build lane until %s after %d memory stops in %s, and it is busy", q.stepDownUntil.Format("15:04"), q.rules.StepDownAfter, shortSpan(q.rules.StepDownWithin))
		case lanes == 1:
			what = "the build lane is busy"
		case lanes != 2:
			what = fmt.Sprintf("the %d build lanes are busy", lanes)
		}
		return fmt.Sprintf("%s (%s); the next goes by shortest first", what, strings.Join(holders, ", "))
	}
	if t.Seed && build > 0 {
		return "a seed never runs beside: it waits for both build lanes to be free"
	}
	return ""
}

// mergeRefusalLocked says why merge check t can't take its repository's
// lane now: that lane is busy, or another repository's check runs and the
// commit headroom is under twice LaneCommitFree (two checks at once need
// room for both: Iris p2 on #1287, the PC hit 96% on 12-13); empty when it
// can.
func (q *Queue) mergeRefusalLocked(t *Ticket) string {
	merges := q.mergesLocked()
	repo, key := repoOf(t), repoKey(t)
	if len(merges[key]) > 0 {
		if repo == "" {
			return "the merge lane is busy with the lead's check"
		}
		return fmt.Sprintf("the %s merge lane is busy with the lead's check", repo)
	}
	others := 0
	for k, g := range merges {
		if k != key {
			others += len(g)
		}
	}
	if others > 0 && q.have {
		r, s := q.rules, q.last
		if r.LaneCommitFree > 0 && s.CommitKnown && s.CommitFree < 2*r.LaneCommitFree {
			return fmt.Sprintf("another repository's merge check runs and %d MB is left of the commit limit; a second check starts with %d MB left", s.CommitFree/MB, 2*r.LaneCommitFree/MB)
		}
	}
	return ""
}

// laneFloorLocked says why the machine holds any lane run back now: free
// memory under LaneFree or commit headroom under LaneCommitFree (Iris on
// TODO #980: paging is recoverable, a failed allocation is not); empty when
// neither, or with no sample.
func (q *Queue) laneFloorLocked() string {
	if !q.have {
		return ""
	}
	r, s := q.rules, q.last
	if r.LaneFree > 0 && s.Free < r.LaneFree {
		return fmt.Sprintf("free memory is %d MB; a run starts in a lane with %d MB free", s.Free/MB, r.LaneFree/MB)
	}
	if r.LaneCommitFree > 0 && s.CommitKnown && s.CommitFree < r.LaneCommitFree {
		return fmt.Sprintf("%d MB is left of the commit limit; a run starts in a lane with %d MB left", s.CommitFree/MB, r.LaneCommitFree/MB)
	}
	return ""
}

// laneNameLocked names the lane heavy run t is being granted in: "merge"
// (its repository's: Ticket.Repo via RepoOf), or its build lane's letter by
// the build runs going (as LanesLine letters them, the oldest A).
func (q *Queue) laneNameLocked(t *Ticket) string {
	if inMergeLane(t) {
		return "merge"
	}
	_, build, _ := q.lanesLocked()
	return "build " + string(rune('A'+build))
}

// laneBesideLocked reports whether lane run t, being granted, runs with
// half the cores: for a build, the other build lane is busy or another
// build waits for it (Mike: each gets half the cores when both run); for a
// merge check, another repository's check runs or waits (TODO #1287: two
// trains' checks share the machine). A merge check alone gets every core,
// whatever the builds do.
func (q *Queue) laneBesideLocked(t *Ticket) bool {
	if inMergeLane(t) {
		key := repoKey(t)
		for k, g := range q.mergesLocked() {
			if k != key && len(g) > 0 {
				return true
			}
		}
		for _, w := range q.tickets {
			if w.ID != t.ID && w.State == Queued && w.Class == Heavy && inMergeLane(w) && repoKey(w) != key {
				return true
			}
		}
		return false
	}
	if _, build, _ := q.lanesLocked(); build > 0 {
		return true
	}
	for _, w := range q.tickets {
		if w.ID != t.ID && w.State == Queued && w.Class == Heavy && !inMergeLane(w) && !w.Seed {
			return true
		}
	}
	return false
}

// LanesLine is the heavy runs on one line, for the board (TODO #985): in
// lanes mode each lane, who holds it and for how long, the step down, and
// the queue with its next run and when it is expected to start; in the
// estimate mode the heavy runs going and the queue.
func (q *Queue) LanesLine() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	var merge, build []*Ticket
	for _, g := range q.tickets {
		if g.State != Granted || g.Class != Heavy {
			continue
		}
		if q.rules.Lanes() && inMergeLane(g) {
			merge = append(merge, g)
		} else {
			build = append(build, g)
		}
	}
	byGrant(merge)
	byGrant(build)
	var parts []string
	if q.rules.Lanes() {
		// one merge lane per repository (TODO #1287): each busy one by name
		if len(merge) == 0 {
			parts = append(parts, "merge: idle")
		}
		for _, g := range merge {
			name := "merge"
			if repo := repoOf(g); repo != "" {
				name += " " + repo
			}
			parts = append(parts, name+": "+q.holderLocked(g))
		}
		if reserve, _ := q.mergeReserveLocked(&Ticket{ID: -1}); reserve > 0 {
			parts = append(parts, fmt.Sprintf("reserved: %d MB for merge", reserve/MB)) // TODO #1375
		}
		holders := make([]string, 0, len(build)+q.unclaimed)
		for _, g := range build {
			holders = append(holders, q.holderLocked(g))
		}
		for range q.unclaimed {
			holders = append(holders, "outside the queue")
		}
		for i := range max(q.rules.buildLanes(), len(holders)) {
			name := "build " + string(rune('A'+i))
			switch {
			case i < len(holders):
				parts = append(parts, name+": "+holders[i])
			case i >= q.buildLanesLocked():
				parts = append(parts, name+": closed until "+q.stepDownUntil.Format("15:04"))
			default:
				parts = append(parts, name+": idle")
			}
		}
	} else {
		going := make([]string, 0, len(build))
		for _, g := range build {
			going = append(going, q.holderLocked(g))
		}
		if len(going) == 0 {
			going = append(going, "none")
		}
		parts = append(parts, "heavy: "+strings.Join(going, ", "))
	}
	var waiting []*Ticket
	for _, w := range q.waitingLocked() {
		if w.Class == Heavy {
			waiting = append(waiting, w)
		}
	}
	if len(waiting) == 0 {
		return strings.Join(append(parts, "queue: empty"), "; ")
	}
	next := waiting[0]
	line := fmt.Sprintf("queue: %d (next %s", len(waiting), strings.TrimSpace(who(next.Agent)+" "+next.Item))
	if at, ok := q.startLocked(next); ok {
		line += ", ~" + aboutMinutes(at)
	}
	return strings.Join(append(parts, line+")"), "; ")
}

// byGrant sorts granted tickets oldest grant first (then by id).
func byGrant(s []*Ticket) {
	sort.Slice(s, func(i, j int) bool {
		return s[i].Granted.Before(s[j].Granted) || (s[i].Granted.Equal(s[j].Granted) && s[i].ID < s[j].ID)
	})
}

// holderLocked names a running heavy run for the board: who, its item (the
// lead's merge check by its worktree), and how long it has run.
func (q *Queue) holderLocked(g *Ticket) string {
	ran := q.now().Sub(g.Granted)
	took := fmt.Sprintf("%d s", int(ran/time.Second))
	if ran >= time.Minute {
		took = fmt.Sprintf("%d min", int(ran/time.Minute))
	}
	what := g.Item
	if inMergeLane(g) && g.Worktree != "" {
		what = g.Worktree
	}
	return strings.TrimSpace(who(g.Agent)+" "+what) + " " + took
}
