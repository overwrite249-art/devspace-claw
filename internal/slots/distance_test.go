package slots

import (
	"testing"
	"time"
)

func buildIn(wt string) Request {
	return Request{Agent: "Hestia", Class: Heavy, Item: "#951", Worktree: "kiri-wt/" + wt,
		Command: "set -o pipefail; ./build.cmd release > build/r.log 2>&1; echo release=$?; (cd build/release/bin && ./kiri-tests-app.exe)"}
}

// Hestia #29533: a chain whose build failed after 11 s (exit 0: it echoes
// its status) after 3-min runs keeps the 3-min prediction and is not short.
func TestABrokenQuickRunIsNotLearned(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	r := buildIn("hestia-colour")
	for range 3 {
		if !q.WentTheDistance(r, 3*time.Minute) {
			t.Fatal("a 3-min run held")
		}
		q.Ran(r, 3*time.Minute)
	}
	if q.WentTheDistance(r, 11*time.Second) {
		t.Fatal("an 11 s run after 3-min ones counted")
	}
	g := &Ticket{Request: r}
	if took, _, _ := q.predictLocked(r); took != 3*time.Minute || q.shortHeavyLocked(g) {
		t.Errorf("after the held run: predicted %s, short %v; want 3 min, not short", took, q.shortHeavyLocked(g))
	}
	// The next run, a whole one, clears it; a quick one again, within twice
	// of the held one, counts: the build got warm.
	if !q.WentTheDistance(r, 3*time.Minute) {
		t.Error("a 3-min run after the held one")
	}
	if q.WentTheDistance(r, 11*time.Second) {
		t.Error("a quick run after a whole one: want it held again")
	}
	if !q.WentTheDistance(r, 15*time.Second) {
		t.Error("a second quick run in a row: want it counted")
	}
}

func TestAFirstRunCountsAsItIs(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	if !q.WentTheDistance(buildIn("new"), 5*time.Second) {
		t.Error("a worktree's first run held")
	}
}

// A short heavy run needs two runs of its own, the longest short.
func TestAShortHeavyRunNeedsTwoShortRunsOfItsOwn(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	r := buildIn("a")
	g := &Ticket{Request: r}
	q.Ran(r, 10*time.Second)
	if q.shortHeavyLocked(g) {
		t.Error("one 10 s run: short")
	}
	if _, ok := q.longTookLocked(r); ok {
		t.Error("one 10 s run: may pass the head")
	}
	q.Ran(r, 12*time.Second)
	if !q.shortHeavyLocked(g) {
		t.Error("two 10 s runs: not short")
	}
	q.Ran(r, 70*time.Second)
	if q.shortHeavyLocked(g) {
		t.Error("10, 12 and 70 s: short (the longest is over a minute)")
	}
}
