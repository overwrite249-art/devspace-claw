package slots

import (
	"strings"
	"testing"
	"time"
)

// A build whose lanes are both busy is told so, not the grant gap; with a
// lane free a grant 12 s ago still holds it for the gap (Iris on TODO #996).
func TestABusyLaneIsNamedBeforeTheGrantGap(t *testing.T) {
	q, c := lanesQueue(t, 9000)
	q.rules.GrantGap = 20 * time.Second
	a, _ := q.Ask(laneBuild("a"), nil)
	c.add(25 * time.Second)
	b, _ := q.Ask(laneBuild("b"), nil)
	if a.State != Granted || b.State != Granted || a.Lane != "build A" || b.Lane != "build B" {
		t.Fatalf("two builds: %s %q, %s %q", a.State, a.Lane, b.State, b.Lane)
	}
	c.add(12 * time.Second)
	third, why := q.Ask(laneBuild("c"), nil)
	if third.State != Queued || !strings.Contains(why, "both build lanes are busy") {
		t.Fatalf("both lanes busy 12 s after a grant: %s %q", third.State, why)
	}
	q.Release(a.ID)
	if why := q.Why(third.ID); !strings.Contains(why, "the last heavy grant was 12s ago") {
		t.Fatalf("a lane free 12 s after a grant: %q", why)
	}
	c.add(10 * time.Second)
	q.Observe(idle(c.t, 9000))
	got, _ := q.Ticket(third.ID)
	if got.State != Granted || got.Lane != "build B" {
		t.Fatalf("after the gap: %s %q (%q)", got.State, got.Lane, q.Why(third.ID))
	}
	c.add(21 * time.Second) // the merge lane keeps the grant gap too
	q.Observe(idle(c.t, 9000))
	m, _ := q.Ask(mergeCheck(), nil)
	if m.State != Granted || m.Lane != "merge" {
		t.Fatalf("the merge check: %s %q why %q", m.State, m.Lane, q.Why(m.ID))
	}
}
