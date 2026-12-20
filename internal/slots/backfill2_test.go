package slots

import (
	"strings"
	"testing"
	"time"
)

// headQueue is the 14:05 board (Zeus, TODO #939): Leto's build runs (3000 MB,
// 20 min), Circe's tidy (4800 MB of its own, 4 min) has waited 4 min at the
// head (shortest-predicted-first with aging puts her first): it doesn't fit
// beside at 6000 MB free. Artemis's build (1500 MB, took) asks now.
func headQueue(t *testing.T, took time.Duration) (q *Queue, c *clock, leto, circe, artemis Request) {
	t.Helper()
	return headQueueFor(t, 20*time.Minute, took)
}

// headQueueFor is headQueue with Leto's build predicted at letoTook (0: never timed).
func headQueueFor(t *testing.T, letoTook, took time.Duration) (q *Queue, c *clock, leto, circe, artemis Request) {
	t.Helper()
	c = &clock{t: time.Date(2026, 12, 12, 14, 0, 0, 0, time.UTC)}
	rules := DefaultRules()
	rules.GrantGap = 0
	q = NewQueue(rules, c.now)
	leto = Request{Agent: "Leto", Class: Heavy, Item: "#947", Worktree: "kiri-wt/leto-pins", Command: "./build.cmd release"}
	circe = Request{Agent: "Circe", Class: Heavy, Item: "#880", Worktree: "kiri-wt/circe-idle-mem", Command: "make tidy"}
	artemis = Request{Agent: "Artemis", Class: Heavy, Item: "#950", Worktree: "kiri-wt/artemis-950", Command: "./build.cmd debug"}
	for _, r := range []struct {
		req  Request
		mb   uint64
		took time.Duration
	}{{leto, 3000, letoTook}, {circe, 4800, 4 * time.Minute}, {artemis, 1500, took}} {
		q.Learn(r.req, r.mb*MB, true)
		if r.took > 0 {
			q.Ran(r.req, r.took)
		}
	}
	q.Observe(c.sample(9000))
	if g, _ := q.Ask(leto, nil); g.State != Granted {
		t.Fatalf("Leto's build: %+v", g)
	}
	q.Measure(1, 3000*MB)
	q.Observe(c.sample(6000))
	if h, why := q.Ask(circe, nil); h.State != Queued {
		t.Fatalf("Circe's tidy beside at 6000 MB: %s %q", h.State, why)
	}
	c.add(4 * time.Minute) // she has waited: she is first
	q.Observe(c.sample(6000))
	return q, c, leto, circe, artemis
}

func headState(q *Queue) State {
	for _, tk := range q.Tickets() {
		if tk.Agent == "Circe" {
			return tk.State
		}
	}
	return ""
}

// A run that fits and ends before the one going starts past the head; the
// head keeps its place.
func TestARunThatFitsAndEndsFirstGoesPastTheHead(t *testing.T) {
	q, _, _, _, artemis := headQueue(t, 112*time.Second)
	got, why := q.Ask(artemis, nil)
	if got.State != Granted || !got.Beside {
		t.Fatalf("Artemis's 1m52 build past the tidy: %s %q", got.State, why)
	}
	if s := headState(q); s != Queued {
		t.Errorf("the head: %s", s)
	}
}

// One predicted to outlast the run going waits: the head would wait longer.
func TestARunThatOutlastsTheOneGoingWaitsBehindTheHead(t *testing.T) {
	q, _, _, _, artemis := headQueue(t, 30*time.Minute)
	if got, why := q.Ask(artemis, nil); got.State != Queued || !strings.Contains(why, "1 heavy run(s) ahead") {
		t.Errorf("a 30 min run behind the tidy: %s %q", got.State, why)
	}
}

// A run past the head counts at the most of its last runs, not their median
// (Hestia n1): 2, 2 and 30 min waits behind Leto's 16 min left (2 min alone
// would pass: TestARunThatFitsAndEndsFirstGoesPastTheHead).
func TestARunPastTheHeadCountsAtItsLongestRun(t *testing.T) {
	q, _, _, _, artemis := headQueue(t, 2*time.Minute)
	q.Ran(artemis, 2*time.Minute)
	q.Ran(artemis, 30*time.Minute)
	if got, why := q.Ask(artemis, nil); got.State != Queued {
		t.Errorf("a median of 2 min, a most of 30: %s %q", got.State, why)
	}
}

// Nothing passes a head when a run going has run past its prediction (it may
// end now), nor the lead's merge check waiting.
func TestNoBackfillPastAnOverdueRunOrTheLeadsCheck(t *testing.T) {
	q, c, _, _, artemis := headQueue(t, 112*time.Second)
	c.add(17 * time.Minute) // Leto's 20 min are past
	q.Observe(c.sample(6000))
	if got, _ := q.Ask(artemis, nil); got.State != Queued {
		t.Errorf("past an overdue build: %s", got.State)
	}

	q2, _, leto, _, artemis2 := headQueue(t, 112*time.Second)
	merge := leto
	merge.Agent, merge.Lead, merge.Worktree = "Zeus", true, "kiri-wt/train"
	q2.Ask(merge, nil)
	if got, _ := q2.Ask(artemis2, nil); got.State != Queued {
		t.Errorf("past the lead's merge check: %s", got.State)
	}
}

// Nor beside a run going with no prediction.
func TestNoBackfillBesideARunWithNoPrediction(t *testing.T) {
	q, _, _, _, artemis := headQueueFor(t, 0, 112*time.Second)
	if got, _ := q.Ask(artemis, nil); got.State != Queued {
		t.Errorf("beside a run with no prediction: %s", got.State)
	}
}

// Without the rule the same run waits behind the head: the rule is what lets
// it through.
func TestWithoutBackfillTheRunWaitsBehindTheHead(t *testing.T) {
	q, _, _, _, artemis := headQueue(t, 112*time.Second)
	q.rules.BackfillHeavy = false
	if got, _ := q.Ask(artemis, nil); got.State != Queued {
		t.Errorf("with BackfillHeavy off: %s", got.State)
	}
}
