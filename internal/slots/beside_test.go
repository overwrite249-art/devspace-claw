package slots

import (
	"strings"
	"testing"
	"time"
)

// besideQueue is the default rules with no grant gap, 14000 MB free, and the
// learned peaks of three commands: Zeus's Neiro gate (7000 MB), a Sayumi
// lint (2500, small) and a Neiro release build (5000).
func besideQueue(t *testing.T) (q *Queue, c *clock, gate, small, other Request) {
	t.Helper()
	c = &clock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	rules := DefaultRules()
	rules.GrantGap = 0
	rules.SecondHeavyLeft = 0 // the small rule alone; second_test.go has the other (TODO #308)
	q = NewQueue(rules, c.now)
	gate = Request{Agent: "Zeus", Class: Heavy, Item: "#162", Worktree: "neiro-wt/integration", Command: "cargo nextest run --workspace"}
	small = Request{Agent: "Athena", Class: Heavy, Item: "#191", Worktree: "sayumi-wt/ui", Command: "cargo clippy --workspace"}
	other = Request{Agent: "Eos", Class: Heavy, Item: "#180", Worktree: "neiro-wt/x", Command: "cargo build --release -p neiro-app"}
	q.Learn(gate, 7000*MB, true)
	q.Learn(small, 2500*MB, true)
	q.Learn(other, 5000*MB, true)
	q.Observe(c.sample(14000))
	return q, c, gate, small, other
}

// A small heavy run (learned peak at most 3000 MB) runs beside the one big
// heavy run when free memory covers what the running runs may still take,
// its own peak and 2000 MB; it passes a bigger one waiting ahead; one runs
// beside at most (Zeus #4541, TODO #195).
func TestASmallHeavyRunsBesideTheBigOne(t *testing.T) {
	q, _, gate, small, other := besideQueue(t)
	big, _ := q.Ask(gate, nil)
	if big.State != Granted || big.Beside {
		t.Fatalf("the first heavy run: %+v", big)
	}
	q.Measure(big.ID, 1000*MB) // it may still take 6000
	waits, why := q.Ask(other, nil)
	if waits.State != Queued || !strings.Contains(why, "1 heavy run holds the slot") || !strings.Contains(why, "3000 MB or less") || !strings.Contains(why, "5000") {
		t.Fatalf("a bigger second heavy run: %s %q", waits.State, why)
	}
	beside, why := q.Ask(small, nil)
	if beside.State != Granted || !beside.Beside {
		t.Fatalf("a small heavy run with 6000 + 2500 + 2000 of 14000 MB: %s %q", beside.State, why)
	}
	third, why := q.Ask(Request{Agent: "Gaia", Class: Heavy, Worktree: "sayumi-wt/b", Command: "cargo clippy --workspace"}, nil)
	if third.State != Queued || !strings.Contains(why, "2 heavy runs hold the slot") {
		t.Errorf("a second small one beside: %s %q", third.State, why)
	}
	if why := q.Why(waits.ID); !strings.Contains(why, "heavy run") {
		t.Errorf("the bigger one waits for: %q", why)
	}
}

// Not while the peaks do not fit: the big one may still take 6000 MB, so
// 9000 MB free leave too little; once it has grown, the small one starts.
func TestASmallHeavyWaitsUntilThePeaksFit(t *testing.T) {
	q, c, gate, small, _ := besideQueue(t)
	big, _ := q.Ask(gate, nil)
	q.Measure(big.ID, 1000*MB)
	q.Observe(c.sample(9000))
	unknown, why := q.Ask(Request{Agent: "Gaia", Class: Heavy, Command: "go test ./..."}, nil)
	if unknown.State != Queued || !strings.Contains(why, "no learned peak") {
		t.Errorf("a command never measured: %s %q", unknown.State, why)
	}
	s, why := q.Ask(small, nil)
	if s.State != Queued || !strings.Contains(why, "one beside would take 8500 MB more at their peaks (2500 of it its own)") {
		t.Fatalf("a small heavy run with 9000 MB free: %s %q", s.State, why)
	}
	q.Measure(big.ID, 6500*MB)
	if events := q.Observe(c.sample(9000)); len(events) != 1 || events[0].Ticket.ID != s.ID || !events[0].Ticket.Beside {
		t.Fatalf("500 + 2500 + 2000 of 9000 MB: %+v (%q)", events, q.Why(s.ID))
	}
}

// Beside the big one, what a small one needs is its peak and the big one's
// growth, with 2000 MB to spare, not the 6000 MB a heavy grant needs alone:
// the big one at its peak leaves 5000 MB, enough for 2500 + 2000 (Zeus #4541:
// "when free RAM covers both peaks + 2 GB").
func TestASmallHeavyBesideNeedsThePeaksNotTheHeavyFloor(t *testing.T) {
	q, c, gate, small, _ := besideQueue(t)
	big, _ := q.Ask(gate, nil)
	q.Measure(big.ID, 7000*MB)
	q.Observe(c.sample(5000))
	if s, why := q.Ask(small, nil); s.State != Granted || !s.Beside {
		t.Fatalf("a small heavy run with 0 + 2500 + 2000 of 5000 MB: %s %q", s.State, why)
	}
}

// A small one passes the heavy runs waiting ahead only to run beside a
// bigger one: once that ends, the next big one waits for the small one
// alone, not for a chain of small ones asked after it.
func TestSmallHeavyRunsDoNotStarveABigOne(t *testing.T) {
	q, _, gate, small, other := besideQueue(t)
	big, _ := q.Ask(gate, nil)
	waits, _ := q.Ask(other, nil)
	beside, _ := q.Ask(small, nil)
	if beside.State != Granted {
		t.Fatalf("the small one beside: %+v", beside)
	}
	q.Release(big.ID)
	if got, _ := q.Ticket(waits.ID); got.State != Queued {
		t.Fatalf("the bigger one started beside the small one: %+v", got)
	}
	next, why := q.Ask(Request{Agent: "Gaia", Class: Heavy, Worktree: "sayumi-wt/b", Command: "cargo clippy --workspace"}, nil)
	if next.State != Queued || !strings.Contains(why, "1 heavy run(s) ahead in the queue") {
		t.Fatalf("a second small one passed the waiting big one beside a small one: %s %q", next.State, why)
	}
	q.Release(beside.ID)
	if got, _ := q.Ticket(waits.ID); got.State != Granted || got.Beside {
		t.Fatalf("the bigger one after the small one: %+v", got)
	}
	if got, _ := q.Ticket(next.ID); got.State != Granted || !got.Beside {
		t.Errorf("the next small one beside the bigger one: %+v (%q)", got, q.Why(next.ID))
	}
}

// Never past a waiting run of the lead's, which takes the next slot.
func TestASmallHeavyDoesNotPassTheLeadsRun(t *testing.T) {
	q, _, gate, small, other := besideQueue(t)
	q.Ask(other, nil)
	gate.Lead = true
	if lead, _ := q.Ask(gate, nil); lead.State != Queued {
		t.Fatalf("the lead's run: %+v", lead)
	}
	s, why := q.Ask(small, nil)
	if s.State != Queued || !strings.Contains(why, "ahead in the queue") {
		t.Errorf("a small one passed the lead's waiting run: %s %q", s.State, why)
	}
}
