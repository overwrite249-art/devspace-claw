package slots

import (
	"fmt"
	"slices"
	"time"
)

// Freeze before kill (Hestia #30360, TODO #973): the memory guard freezes a
// run instead of killing it (the server suspends its processes and pushes
// their pages out); the queue keeps its ticket and count, holds every new
// grant but the lead's check and a short light run while one is frozen, so
// the memory it gave up comes back to it, and says when to resume it (free
// memory back over KillRecover and half what it held, the commit charge down,
// two samples in a row) or to kill it after all (FreezeFor frozen, or the
// commit charge at KillCommit). Never a frozen run holding a slot past
// FreezeFor (Iris).

// frozenRun is a frozen ticket: when, what it held, good samples since.
type frozenRun struct {
	at   time.Time
	held uint64
	good int
}

// Freeze marks the granted ticket id frozen, holding held bytes.
func (q *Queue) Freeze(id int, held uint64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if t, ok := q.tickets[id]; !ok || t.State != Granted {
		return
	}
	if q.frozen == nil {
		q.frozen = map[int]*frozenRun{}
	}
	q.frozen[id] = &frozenRun{at: q.now(), held: held}
	q.low = time.Time{} // a new period: the freeze gave memory back
}

// Thaw ends id's freeze (resumed or killed) and grants what now fits.
func (q *Queue) Thaw(id int) {
	q.mu.Lock()
	delete(q.frozen, id)
	granted := q.grantLocked()
	q.mu.Unlock()
	q.run(granted)
}

// Frozen lists the frozen tickets, the oldest first.
func (q *Queue) Frozen() []int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.frozenLocked()
}

func (q *Queue) frozenLocked() []int {
	ids := make([]int, 0, len(q.frozen))
	for id := range q.frozen {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b int) int { return q.frozen[a].at.Compare(q.frozen[b].at) })
	return ids
}

// frozenWhyLocked says why a grant waits while a run is frozen; empty when
// none is, or t may pass (the lead's check, a short light run).
func (q *Queue) frozenWhyLocked(t *Ticket) string {
	if len(q.frozen) == 0 || t.Lead || q.shortLocked(t) {
		return ""
	}
	id := q.frozenLocked()[0]
	f, g := q.frozen[id], q.tickets[id]
	if g == nil {
		return ""
	}
	return fmt.Sprintf("%s's %s run%s is frozen for memory since %s: nothing new starts until it resumes",
		who(g.Agent), g.Class, itemSuffixOf(g), f.at.Format("15:04:05"))
}

func itemSuffixOf(t *Ticket) string {
	if t.Item == "" {
		return ""
	}
	return " for " + t.Item
}

// frozenEventsLocked are the frozen runs' ends on sample s: "thaw" when the
// memory is back (two samples in a row), "unfreeze" (kill) after FreezeFor
// or at KillCommit.
func (q *Queue) frozenEventsLocked(s Sample) []Event {
	r := q.rules
	var events []Event
	for _, id := range q.frozenLocked() {
		f, t := q.frozen[id], q.tickets[id]
		if t == nil {
			delete(q.frozen, id)
			continue
		}
		switch {
		case r.FreezeFor > 0 && s.At.Sub(f.at) >= r.FreezeFor:
			events = append(events, Event{Kind: "unfreeze", Ticket: *t, Why: fmt.Sprintf("frozen %s, the most a run stays frozen", r.FreezeFor)})
		case r.KillCommit > 0 && s.Commit >= r.KillCommit:
			events = append(events, Event{Kind: "unfreeze", Ticket: *t, Why: fmt.Sprintf("the commit charge reached %.0f%% while it was frozen", s.Commit)})
		case s.Free >= max(r.KillRecover, r.KillFree)+f.held/2 && (r.KillCommit == 0 || s.Commit < r.KillCommit-5):
			if f.good++; f.good >= 2 {
				events = append(events, Event{Kind: "thaw", Ticket: *t, Why: fmt.Sprintf("free memory back over %d MB", (max(r.KillRecover, r.KillFree)+f.held/2)/MB)})
			}
		default:
			f.good = 0
		}
	}
	return events
}
