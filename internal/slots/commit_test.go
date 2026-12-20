package slots

import (
	"path/filepath"
	"strings"
	"testing"
)

// A check whose commit peak passes its working set holds a build by the
// commit limit while free memory would let it start (Windows fails on commit
// first: error 1455, LLD's SystemResources; Iris p1 on #1375, TODO #1378).
func TestTheCommitPeakHoldsABuild(t *testing.T) {
	q, c := lanesQueue(t, 20000)
	q.Learn(mergeCheck(), 6000*MB, true)
	q.LearnCommit(mergeCheck(), 9000*MB, true)
	learnWarm(q, 3000, "a")
	s := idle(c.t, 20000)
	s.CommitFree, s.CommitKnown = 12000*MB, true
	q.Observe(s)
	m, _ := q.Ask(mergeCheck(), nil)
	q.Measure(m.ID, 2000*MB)
	q.MeasureCommit(m.ID, 2500*MB)
	a, why := q.Ask(laneBuild("a"), nil)
	// RAM: 6900 − 2000 + 3000 + 2000 under 20000; commit: 10350 − 2500 + 3000 (its working set, no commit peak) leaves 1150 of 12000, under 6000
	if a.State != Queued || !strings.Contains(why, "the merge check in kiri may still take 4900 of its 6900 MB; they may still commit 7850 MB: this run (3000 MB of commit) beside them would leave 1150 MB of the commit limit, under 6000") {
		t.Fatalf("a build beside a check that commits more than it holds: %s %q", a.State, why)
	}
	q.MeasureCommit(m.ID, 8000*MB)
	q.Observe(s)
	if got, _ := q.Ticket(a.ID); got.State != Granted {
		t.Fatalf("with the check's commit at 8 GB: %s %q", got.State, q.Why(a.ID))
	}
}

// Commit peaks are kept in the peaks file beside the runs; a file without
// them reads as none learned (the working set stands in).
func TestCommitPeaksAreKept(t *testing.T) {
	file := filepath.Join(t.TempDir(), "slot-peaks.json")
	q, _ := lanesQueue(t, 9000)
	if err := q.KeepPeaks(file, nil); err != nil {
		t.Fatal(err)
	}
	q.Learn(mergeCheck(), 6000*MB, true)
	q.LearnCommit(mergeCheck(), 9000*MB, true)
	again, _ := lanesQueue(t, 9000)
	if err := again.KeepPeaks(file, nil); err != nil {
		t.Fatal(err)
	}
	if p, ok := again.CommitPeak(mergeCheck()); !ok || p != 9000*MB {
		t.Errorf("commit peak after a restart: %d %v", p/MB, ok)
	}
	if _, ok := again.CommitPeak(laneBuild("a")); ok {
		t.Error("a command never measured has a commit peak")
	}
	// a stopped run's commit is only a floor: it never lowers what was learned
	again.LearnCommit(mergeCheck(), 1000*MB, false)
	if p, _ := again.CommitPeak(mergeCheck()); p != 9000*MB {
		t.Errorf("after a stopped run's smaller commit: %d", p/MB)
	}
}
