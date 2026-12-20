package slots

import (
	"strings"
	"testing"
)

// A running merge check keeps the room it may still take: a build waits
// while it beside the check's padded peak (the most of its runs and 15 %)
// less what the check holds now would leave under LaneFree; it starts once
// the check has grown into its room (Zeus, TODO #1375).
func TestARunningMergeCheckReservesItsPeak(t *testing.T) {
	q, c := lanesQueue(t, 9000)
	q.Learn(mergeCheck(), 7000*MB, true)
	learnWarm(q, 3000, "a")
	m, _ := q.Ask(mergeCheck(), nil)
	if m.State != Granted {
		t.Fatalf("the check: %s", m.State)
	}
	q.Measure(m.ID, 2000*MB)
	a, why := q.Ask(laneBuild("a"), nil)
	if a.State != Queued || !strings.Contains(why, "the merge check in kiri may still take 6050 of its 8050 MB: this run (3000 MB) beside it would leave -50 MB free, under 2000") {
		t.Fatalf("a build beside a check at 2 of 8 GB: %s %q", a.State, why)
	}
	if got := q.LanesLine(); !strings.Contains(got, "reserved: 6050 MB for merge") {
		t.Errorf("the board: %q", got)
	}
	q.Measure(m.ID, 6000*MB)
	q.Observe(idle(c.t, 9000))
	if got, _ := q.Ticket(a.ID); got.State != Granted {
		t.Fatalf("with the check at 6 GB: %s %q", got.State, q.Why(a.ID))
	}
	// past its peak a check reserves nothing (Iris p5)
	q.Measure(m.ID, 9000*MB)
	if r := q.MergeReserve(); r != 0 {
		t.Errorf("a check past its peak reserves %d MB", r/MB)
	}
}

// A grant counts at once: two builds that each fit beside the check alone
// don't both start on one sample (Iris p4).
func TestTwoBuildsDontShareTheChecksRoom(t *testing.T) {
	q, _ := lanesQueue(t, 9000)
	q.Learn(mergeCheck(), 7000*MB, true)
	learnWarm(q, 3000, "a", "b")
	m, _ := q.Ask(mergeCheck(), nil)
	q.Measure(m.ID, 6000*MB)
	a, why := q.Ask(laneBuild("a"), nil)
	if a.State != Granted {
		t.Fatalf("the first build: %s %q", a.State, why)
	}
	b, why := q.Ask(laneBuild("b"), nil)
	if b.State != Queued || !strings.Contains(why, "and the other runs' 3000 MB to their peaks") {
		t.Fatalf("the second build on the same sample: %s %q", b.State, why)
	}
}

// A waiting check whose lane is free (it waits for the commit headroom of a
// second repository's check) reserves its whole padded peak; one behind its
// own repository's running check reserves nothing.
func TestAWaitingMergeCheckReservesWhenItsLaneIsFree(t *testing.T) {
	q, c := lanesQueue(t, 9000)
	q.Learn(repoCheck("kiri-wt/train"), 4000*MB, true)
	learnWarm(q, 3000, "a")
	calx, _ := q.Ask(repoCheck("Calx-wt/train"), nil)
	q.Measure(calx.ID, 9200*MB) // at its padded peak (no runs: the unknown 8000)
	s := idle(c.t, 9000)
	s.CommitFree, s.CommitKnown = 8000*MB, true
	q.Observe(s)
	kiri, _ := q.Ask(repoCheck("kiri-wt/train"), nil)
	if kiri.State != Queued {
		t.Fatalf("kiri's check: %s", kiri.State)
	}
	s.CommitFree = 11000 * MB // past the lane's 6000 for a build, under 12000 for a second check
	q.Observe(s)
	a, why := q.Ask(laneBuild("a"), nil)
	if a.State != Queued || !strings.Contains(why, "the merge check waiting for kiri-wt/train needs 4600 MB") {
		t.Fatalf("a build while kiri's check waits: %s %q", a.State, why)
	}
	// a second check of the running repository can't start beside it: no reserve
	q2, _ := lanesQueue(t, 9000)
	m1, _ := q2.Ask(mergeCheck(), nil)
	q2.Measure(m1.ID, 9200*MB)
	q2.Ask(mergeCheck(), nil)
	if r := q2.MergeReserve(); r != 0 {
		t.Errorf("a check behind its own repository's reserves %d MB", r/MB)
	}
}

// With no check going a build starts whatever its peak (the floors only):
// a new worktree's unknown command never starves (Iris p3).
func TestNoCheckNoReserve(t *testing.T) {
	q, _ := lanesQueue(t, 4000)
	a, why := q.Ask(laneBuild("new"), nil)
	if a.State != Granted {
		t.Fatalf("an unknown build alone: %s %q", a.State, why)
	}
}

// A big light run (a learned peak past 1000 MB) keeps the checks' room too;
// a small one and one with no learned peak pass as before (Iris n1); an
// unknown build says what it is counted at (Iris n2).
func TestBigLightRunsKeepTheChecksRoom(t *testing.T) {
	q, _ := lanesQueue(t, 9000)
	q.Learn(mergeCheck(), 7000*MB, true)
	big := Request{Agent: "Iris", Class: Light, Item: "#1", Worktree: "Calx-wt/iris", Command: "zig build test-tools"}
	small := Request{Agent: "Eos", Class: Light, Item: "#2", Worktree: "kiri-wt/eos", Command: "go vet ./..."}
	for range 3 {
		q.Learn(big, 1800*MB, true)
		q.Learn(small, 300*MB, true)
	}
	m, _ := q.Ask(mergeCheck(), nil)
	q.Measure(m.ID, 2000*MB)
	b, why := q.Ask(big, nil)
	if b.State != Queued || !strings.Contains(why, "this run (1800 MB) beside it would leave") {
		t.Fatalf("a 1.8 GB light run beside a check at 2 of 8 GB: %s %q", b.State, why)
	}
	if s, why := q.Ask(small, nil); s.State != Granted {
		t.Fatalf("a small light run: %s %q", s.State, why)
	}
	n, why := q.Ask(laneBuild("new"), nil)
	if n.State != Queued || !strings.Contains(why, "this run (no learned peak: counted at 8000 MB)") {
		t.Fatalf("an unknown build: %s %q", n.State, why)
	}
}
