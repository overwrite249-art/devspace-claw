package slots

import (
	"strings"
	"testing"
	"time"
)

// secondQueue is the default rules with no grant gap, and Zeus's Neiro gate
// granted at its learned peak (7000 MB, all of it taken): the first heavy
// place is held, and freeMB are free (TODO #308).
func secondQueue(t *testing.T, freeMB uint64) (q *Queue, c *clock, gate Ticket) {
	t.Helper()
	c = &clock{t: time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)}
	rules := DefaultRules()
	rules.OwnHeavyLeft = 0 // the cases were written for one margin (TODO #939)
	rules.GrantGap = 0
	q = NewQueue(rules, c.now)
	first := Request{Agent: "Zeus", Class: Heavy, Item: "merge", Worktree: "neiro-wt/integration", Command: "bash scripts/check.sh"}
	q.Learn(first, 7000*MB, true)
	q.Observe(c.sample(freeMB))
	gate, _ = q.Ask(first, nil)
	if gate.State != Granted || gate.Beside {
		t.Fatalf("the first heavy run: %+v", gate)
	}
	q.Measure(gate.ID, 7000*MB)
	return q, c, gate
}

func neiroTests(agent string) Request {
	return Request{Agent: agent, Class: Heavy, Item: "#242", Worktree: "neiro-wt/" + agent, Command: "cargo nextest run -p neiro-library"}
}

// A heavy run bigger than the small rule's 3000 MB takes the second heavy
// place when it at its learned peak and the running runs at theirs leave
// 3000 MB free; never a third (Zeus, TODO #308).
func TestABigHeavyRunTakesTheSecondPlaceWhenThePeaksFit(t *testing.T) {
	q, c, _ := secondQueue(t, 7999)
	big := neiroTests("Nike")
	q.Learn(big, 5000*MB, true)
	second, why := q.Ask(big, nil)
	if second.State != Queued || !strings.Contains(why, "1 heavy run holds the slot; a second would take 5000 MB more at the peaks (5000 of it its own), leaving under 3000 of 7999 MB free") {
		t.Fatalf("a 5000 MB run with 7999 MB free: %s %q", second.State, why)
	}
	events := q.Observe(c.sample(8000))
	if len(events) != 1 || events[0].Ticket.ID != second.ID || !events[0].Ticket.Beside || events[0].Ticket.Small {
		t.Fatalf("5000 + 3000 of 8000 MB: %+v (%q)", events, q.Why(second.ID))
	}
	q.Observe(c.sample(60000))
	third, why := q.Ask(neiroTests("Orpheus"), nil)
	if third.State != Queued || !strings.Contains(why, "2 heavy runs hold the slot") {
		t.Errorf("a third heavy run with room: %s %q", third.State, why)
	}
}

// A command with no learned peak counts at 8000 MB; a running heavy run with
// none at 8000 less what it holds, a light one at 2000 less (as #250).
func TestTheSecondPlaceCountsUnknownPeaks(t *testing.T) {
	q, c, _ := secondQueue(t, 10999)
	unknown, why := q.Ask(Request{Agent: "Orpheus", Class: Heavy, Worktree: "lockstep-wt/cue", Command: "cargo test -p neiro-library --lib cue::"}, nil)
	if unknown.State != Queued || !strings.Contains(why, "(8000 of it its own, with no learned peak yet), leaving under 3000 of 10999 MB free") {
		t.Fatalf("a command never measured with 10999 MB free: %s %q", unknown.State, why)
	}
	if events := q.Observe(c.sample(11000)); len(events) != 1 || events[0].Ticket.ID != unknown.ID {
		t.Fatalf("8000 + 3000 of 11000 MB: %+v", events)
	}

	c2 := &clock{t: c.t}
	rules := DefaultRules()
	rules.OwnHeavyLeft = 0 // the cases were written for one margin (TODO #939)
	rules.GrantGap = 0
	q = NewQueue(rules, c2.now)
	q.Observe(c2.sample(13999))
	first, _ := q.Ask(Request{Agent: "Nike", Class: Heavy, Worktree: "lockstep-wt/n", Command: "bash target/hunt/gate.sh"}, nil)
	q.Measure(first.ID, 2000*MB) // no learned peak: 8000, 6000 still to come
	light, _ := q.Ask(Request{Agent: "Hermes", Class: Light, Worktree: "devspace-go-wt/h", Command: "make check"}, nil)
	q.Measure(light.ID, 500*MB) // no learned peak: 2000, 1500 still to come
	big := neiroTests("Artemis")
	q.Learn(big, 3500*MB, true)
	second, why := q.Ask(big, nil)
	if second.State != Queued || !strings.Contains(why, "a second would take 11000 MB more at the peaks (3500 of it its own), leaving under 3000 of 13999 MB free") {
		t.Fatalf("beside an unknown heavy and an unknown light run: %s %q", second.State, why)
	}
	if events := q.Observe(c2.sample(14000)); len(events) != 1 || events[0].Ticket.ID != second.ID {
		t.Errorf("3500 + 6000 + 1500 + 3000 of 14000 MB: %+v", events)
	}
}

// A running run with no learned peak counts at 8000 MB for its first two
// minutes, then at the most it has held and a quarter more (2000 MB at
// least, 8000 at most): a new 1 GB command no longer holds the second place
// shut (Circe #8202, TODO #377).
func TestAnUnknownRunCountsAtItsOwnPeakOnceItHasRun(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC)}
	rules := DefaultRules()
	rules.OwnHeavyLeft = 0 // the cases were written for one margin (TODO #939)
	rules.GrantGap = 0
	q := NewQueue(rules, c.now)
	q.Observe(c.sample(10000))
	first, _ := q.Ask(Request{Agent: "Artemis", Class: Heavy, Worktree: "wtop-wt/b", Command: "bash target/bench-ab-d.sh"}, nil)
	q.Measure(first.ID, 1600*MB)
	q.Measure(first.ID, 900*MB) // its top stays 1600
	big := neiroTests("Nike")
	q.Learn(big, 4000*MB, true)
	second, why := q.Ask(big, nil)
	if second.State != Queued || !strings.Contains(why, "a second would take 11100 MB more at the peaks") {
		t.Fatalf("beside a new unknown run (8000 - 900 to come): %s %q", second.State, why)
	}
	c.add(2 * time.Minute)
	events := q.Observe(c.sample(10000))
	if len(events) != 1 || events[0].Ticket.ID != second.ID {
		t.Fatalf("after 2 min it counts at 2000 (1600 x 1.25 under the floor): 4000 + 1100 + 3000 of 10000 MB: %+v (%q)", events, q.Why(second.ID))
	}
	g, _ := q.Ticket(first.ID)
	for _, tc := range []struct{ top, want uint64 }{{1000, 2000}, {4000, 5000}, {7000, 8000}} {
		g.Top = tc.top * MB
		if got := q.unknownPeakLocked(&g); got != tc.want*MB {
			t.Errorf("top %d MB counts at %d MB, want %d", tc.top, got/MB, tc.want)
		}
	}
}

// A small run the small rule holds back (the running run has no learned
// peak) still takes the second place when the counts fit; its why stays the
// small rule's.
func TestASmallRunFallsBackToTheSecondPlacesCount(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)}
	rules := DefaultRules()
	rules.OwnHeavyLeft = 0 // the cases were written for one margin (TODO #939)
	rules.GrantGap = 0
	q := NewQueue(rules, c.now)
	q.Observe(c.sample(10999))
	first, _ := q.Ask(Request{Agent: "Nike", Class: Heavy, Worktree: "neiro-wt/n", Command: "bash target/hunt/hunt.sh"}, nil)
	q.Measure(first.ID, 2000*MB)
	small := Request{Agent: "Hestia", Class: Heavy, Worktree: "sayumi-wt/s", Command: "bash scripts/gate.sh --locked"}
	q.Learn(small, 2000*MB, true)
	s, why := q.Ask(small, nil)
	if s.State != Queued || !strings.Contains(why, "has no learned peak yet") {
		t.Fatalf("a small run beside an unknown one, 10999 MB free: %s %q", s.State, why)
	}
	events := q.Observe(c.sample(11000))
	if len(events) != 1 || events[0].Ticket.ID != s.ID || !events[0].Ticket.Small {
		t.Errorf("2000 + 6000 + 3000 of 11000 MB: %+v", events)
	}
}

// Nothing goes beside while the recent CPU is 85% or more (Zeus on TODO
// #308, as #250 for the light runs).
func TestTheSecondPlaceWaitsWhileTheCPUIsBusy(t *testing.T) {
	q, c, _ := secondQueue(t, 30000)
	q.SetHeavyCPU(85) // the gate is off by default (TODO #939); this is the gate's own test
	cpu := func(percent float64) []Event {
		s := c.sample(30000)
		s.CPU = percent
		c.add(8 * time.Second)
		return q.Observe(s)
	}
	for range 4 {
		cpu(95)
	}
	big := neiroTests("Nike")
	q.Learn(big, 5000*MB, true)
	second, why := q.Ask(big, nil)
	if second.State != Queued || !strings.Contains(why, "one beside waits while the CPU is busy (95% over the last samples") {
		t.Fatalf("a second heavy run at 95%% CPU: %s %q", second.State, why)
	}
	if events := cpu(40); len(events) != 1 || events[0].Ticket.ID != second.ID {
		t.Errorf("at a mean of 81%% it should start: %+v", events)
	}
}

// By default a busy CPU holds no heavy run: builds always run CPU-hot, and
// the gate serialized the queue (Mike, Zeus #28820 on TODO #939).
func TestByDefaultTheSecondPlaceDoesNotWaitForTheCPU(t *testing.T) {
	q, c, _ := secondQueue(t, 30000)
	for range 4 {
		s := c.sample(30000)
		s.CPU = 99
		c.add(8 * time.Second)
		q.Observe(s)
	}
	big := neiroTests("Nike")
	q.Learn(big, 5000*MB, true)
	if second, why := q.Ask(big, nil); second.State != Granted {
		t.Errorf("a second heavy run at 99%% CPU, HeavyCPU 0: %s %q", second.State, why)
	}
	if got := DefaultRules().HeavyCPU; got != 0 {
		t.Errorf("HeavyCPU defaults to %v, want 0 (off)", got)
	}
}

// A small run goes beside by the small rule whatever the CPU does: the first
// run keeps every core busy, so a CPU hold would make it wait again (Orpheus
// F8, TODO #366).
func TestASmallRunGoesBesideWhileTheCPUIsBusy(t *testing.T) {
	q, c, _ := secondQueue(t, 30000)
	for range 4 {
		s := c.sample(30000)
		s.CPU = 95
		c.add(8 * time.Second)
		q.Observe(s)
	}
	small := Request{Agent: "Hestia", Class: Heavy, Worktree: "sayumi-wt/s", Command: "bash scripts/gate.sh --locked"}
	q.Learn(small, 2500*MB, true)
	if s, why := q.Ask(small, nil); s.State != Granted || !s.Beside || !s.Small {
		t.Errorf("a small run beside the gate at 95%% CPU: %s %q", s.State, why)
	}
}

// The first heavy run waiting keeps its turn: a big one asked after it does
// not pass it, though it would fit; a small one still does (TODO #195).
func TestABigRunDoesNotPassTheOneWaitingAhead(t *testing.T) {
	q, _, _ := secondQueue(t, 8500)
	ahead, later := neiroTests("Nike"), neiroTests("Orpheus")
	ahead.Command, later.Command = "cargo build --release -p neiro-app", "cargo nextest run -p neiro-core"
	q.Learn(ahead, 6000*MB, true)
	q.Learn(later, 4000*MB, true)
	waits, _ := q.Ask(ahead, nil)
	if waits.State != Queued {
		t.Fatalf("6000 + 3000 of 8500 MB: %+v", waits)
	}
	l, why := q.Ask(later, nil)
	if l.State != Queued || !strings.Contains(why, "1 heavy run(s) ahead in the queue") {
		t.Errorf("a big one passed the one waiting ahead: %s %q", l.State, why)
	}
	small := Request{Agent: "Hestia", Class: Heavy, Worktree: "sayumi-wt/s", Command: "bash scripts/gate.sh --locked"}
	q.Learn(small, 2500*MB, true)
	if s, why := q.Ask(small, nil); s.State != Granted || !s.Small {
		t.Errorf("a small one beside the gate: %s %q", s.State, why)
	}
}

// A seed rebuild never takes the second place (TODO #207).
func TestASeedNeverTakesTheSecondPlace(t *testing.T) {
	q, _, _ := secondQueue(t, 60000)
	seed := Request{Agent: "seed", Class: Heavy, Worktree: "neiro-wt/seed", Command: "cargo build", Seed: true}
	q.Learn(seed, 1000*MB, true)
	if s, why := q.Ask(seed, nil); s.State != Queued || !strings.Contains(why, "1 heavy run holds the slot") {
		t.Errorf("a seed beside the gate: %s %q", s.State, why)
	}
}
