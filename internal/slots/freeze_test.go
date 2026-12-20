package slots

import (
	"strings"
	"testing"
	"time"
)

// A frozen run holds new grants but the lead's check and a short light run;
// thawing it lets them in (TODO #973).
func TestAFrozenRunHoldsNewGrants(t *testing.T) {
	q, c := warmQueue(t, 12000)
	learnWarm(q, 1000, "a", "b")
	a, _ := q.Ask(warmBuild("a"), nil)
	q.Freeze(a.ID, 3000*MB)
	b, why := q.Ask(warmBuild("b"), nil)
	if b.State != Queued || !strings.Contains(why, "frozen for memory since") {
		t.Fatalf("beside a frozen run: %s %q", b.State, why)
	}
	short := Request{Agent: "Eos", Class: Light, Worktree: "devspace-go-wt/x", Command: "gofmt -l internal"}
	for range 3 {
		q.Learn(short, 50*MB, true)
		q.Ran(short, 2*time.Second)
	}
	if s, why := q.Ask(short, nil); s.State != Granted {
		t.Errorf("a short light run while frozen: %s %q", s.State, why)
	}
	lead := Request{Agent: "Zeus", Class: Heavy, Item: "merge", Lead: true, Worktree: "kiri-wt/train", Command: "make -k check"}
	if _, why := q.Ask(lead, nil); strings.Contains(why, "frozen") {
		t.Errorf("the lead's check held by the freeze: %q", why) // memory may hold it, the freeze never
	}
	q.Thaw(a.ID)
	_ = c
	if got := q.Frozen(); len(got) != 0 {
		t.Errorf("still frozen: %v", got)
	}
}

// The queue says to resume a frozen run after two good samples, to kill it
// after FreezeFor or at KillCommit.
func TestAFrozenRunsEnd(t *testing.T) {
	q, c := warmQueue(t, 12000)
	learnWarm(q, 1000, "a")
	a, _ := q.Ask(warmBuild("a"), nil)
	q.Freeze(a.ID, 3000*MB) // back over 2000 + 1500 free resumes it
	kinds := func(s Sample) []string {
		var out []string
		for _, e := range q.Observe(s) {
			if e.Kind == "thaw" || e.Kind == "unfreeze" {
				out = append(out, e.Kind)
			}
		}
		return out
	}
	c.add(8 * time.Second)
	if got := kinds(idle(c.t, 3000)); len(got) != 0 {
		t.Fatalf("3000 free: %v", got)
	}
	c.add(8 * time.Second)
	if got := kinds(idle(c.t, 3600)); len(got) != 0 {
		t.Fatalf("one good sample: %v", got)
	}
	c.add(8 * time.Second)
	if got := kinds(idle(c.t, 3600)); len(got) != 1 || got[0] != "thaw" {
		t.Fatalf("two good samples: %v, want thaw", got)
	}
	q.Thaw(a.ID)
	q.Freeze(a.ID, 3000*MB)
	c.add(3 * time.Minute)
	if got := kinds(idle(c.t, 900)); len(got) != 1 || got[0] != "unfreeze" {
		t.Errorf("after FreezeFor: %v, want unfreeze", got)
	}
	q.Thaw(a.ID)
	q.Freeze(a.ID, 3000*MB)
	s := idle(c.t, 900)
	s.Commit = 96
	if got := kinds(s); len(got) != 1 || got[0] != "unfreeze" {
		t.Errorf("at KillCommit: %v, want unfreeze", got)
	}
}
