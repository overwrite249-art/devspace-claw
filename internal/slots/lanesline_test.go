package slots

import (
	"strings"
	"testing"
	"time"
)

// The board's lanes line (TODO #985): idle, then a check and two builds
// with the queue's next, then a step down; the estimate mode says the heavy
// runs going.
func TestTheLanesLineSaysWhoHoldsEachLane(t *testing.T) {
	q, c := lanesQueue(t, 9000)
	if got, want := q.LanesLine(), "merge: idle; build A: idle; build B: idle; queue: empty"; got != want {
		t.Fatalf("idle: %q, want %q", got, want)
	}
	for _, wt := range []string{"a", "b", "c"} {
		for range 2 {
			q.Learn(laneBuild(wt), 3000*MB, true)
			q.Ran(laneBuild(wt), 4*time.Minute)
		}
	}
	m := mergeCheck()
	m.Worktree = "kiri-wt/train"
	mt, _ := q.Ask(m, nil)
	q.Measure(mt.ID, 9200*MB) // at its padded peak: no reserve here (TODO #1375 has its own test)
	q.Ask(laneBuild("a"), nil)
	c.add(2 * time.Minute)
	q.Ask(laneBuild("b"), nil)
	c.add(30 * time.Second)
	q.Ask(laneBuild("c"), nil)
	want := "merge kiri: Zeus kiri-wt/train 2 min; build A: a #939 2 min; build B: b #939 30 s; queue: 1 (next c #939, ~2 min)" // its repository's lane (TODO #1287)
	if got := q.LanesLine(); got != want {
		t.Fatalf("busy:\n got %q\nwant %q", got, want)
	}
	low(q, c)
	low(q, c)
	if got := q.LanesLine(); !strings.Contains(got, "build A: a #939") || !strings.Contains(got, "build B: b #939") {
		t.Fatalf("stepped down with both running: %q", got)
	}
	q.Release(1)
	for _, tk := range q.Tickets() {
		if tk.Worktree == "kiri-wt/a" {
			q.Release(tk.ID)
		}
	}
	if got := q.LanesLine(); !strings.Contains(got, "build B: closed until ") || !strings.Contains(got, "merge: idle") {
		t.Fatalf("stepped down, one build: %q", got)
	}
	est, _ := warmQueue(t, 9000)
	if got, want := est.LanesLine(), "heavy: none; queue: empty"; got != want {
		t.Fatalf("estimate mode: %q, want %q", got, want)
	}
	est.Ask(laneBuild("a"), nil)
	if got, want := est.LanesLine(), "heavy: a #939 0 s; queue: empty"; got != want {
		t.Fatalf("estimate mode with one: %q, want %q", got, want)
	}
}
