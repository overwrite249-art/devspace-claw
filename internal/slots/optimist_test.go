package slots

import (
	"strings"
	"testing"
	"time"
)

func TestGrowthCountsTheLargestInFullAndTheRestAtTheShare(t *testing.T) {
	if got := growthSum(0, []uint64{3000 * MB, 3000 * MB}, 0.25, 1); got != 3750*MB {
		t.Errorf("two 3 GB growths: %d MB, want 3750", got/MB)
	}
	if one, four := growthSum(0, []uint64{4000 * MB}, 0.25, 1), growthSum(0, []uint64{1000 * MB, 1000 * MB, 1000 * MB, 1000 * MB}, 0.25, 1); one != 4000*MB || four != 1750*MB {
		t.Errorf("a 4 GB grower %d MB, four 1 GB growers %d MB; want 4000 and 1750", one/MB, four/MB)
	}
	if got := growthSum(500*MB, []uint64{1000 * MB, 1000 * MB}, 1, 1); got != 2500*MB {
		t.Errorf("cautious: %d MB, want the sum 2500", got/MB)
	}
}

// optimisticQueue is warmQueue in optimistic mode.
func optimisticQueue(t *testing.T, freeMB uint64) (*Queue, *clock) {
	q, c := warmQueue(t, freeMB)
	q.SetGrowthShare(GrowthShareOf(GrowthOptimistic))
	return q, c
}

// Two warm builds going, each 3 GB from its peak: a third in the second
// place's count fits optimistically (3 + 0.75) where cautious (6) refuses it;
// the third place itself is always cautious, so the board is the second's.
func TestOptimisticAdmissionCountsLessGrowth(t *testing.T) {
	for _, mode := range []string{GrowthCautious, GrowthOptimistic} {
		q, c := warmQueue(t, 12000)
		q.SetGrowthShare(GrowthShareOf(mode))
		learnWarm(q, 3500, "a", "b")
		a, _ := q.Ask(warmBuild("a"), nil) // the first place: no growth counted
		q.Measure(a.ID, 500*MB)
		c.add(time.Minute)
		q.Observe(idle(c.t, 7000)) // b: 3500 + growth (3000 cautious / 3000 optimistic: one run) + 2000
		b, why := q.Ask(warmBuild("b"), nil)
		// One run going: its growth counts in full either way (the largest).
		if b.State != Queued {
			t.Fatalf("%s: b with 7000 free beside a 3 GB grower: %s %q", mode, b.State, why)
		}
	}
}

// The lead's check goes optimistic only beside runs that may run again
// (Iris #30395); never while one that writes is going.
func TestTheLeadsCheckIsOptimisticOnlyBesideRerunnableRuns(t *testing.T) {
	q, _ := optimisticQueue(t, 12000)
	check := &Ticket{Request: Request{Agent: "Zeus", Class: Heavy, Item: "merge", Lead: true, Worktree: "kiri-wt/train", Command: "make -k check"}}
	learnWarm(q, 3500, "a")
	if g, _ := q.Ask(warmBuild("a"), nil); g.State != Granted {
		t.Fatal("the build")
	}
	q.mu.Lock()
	share := q.shareFor(check)
	q.mu.Unlock()
	if share != optimisticShare {
		t.Errorf("beside a build: share %v, want %v", share, optimisticShare)
	}
	dist := Request{Agent: "Apollo", Class: Heavy, Item: "#959", Worktree: "kiri-wt/v006", Command: "make dist ZIP=1"}
	q.Learn(dist, 900*MB, true)
	q.Ask(dist, nil)
	q.mu.Lock()
	share = q.shareFor(check)
	q.mu.Unlock()
	if share != 1 {
		t.Errorf("beside make dist: share %v, want 1", share)
	}
}

// While the lead's check runs, or at CautiousCommit, nothing is optimistic.
func TestNothingIsOptimisticWhileTheChecksRunsOrCommitIsHigh(t *testing.T) {
	q, c := optimisticQueue(t, 12000)
	q.mu.Lock()
	if !q.optimisticLocked() {
		t.Fatal("an idle board: not optimistic")
	}
	q.mu.Unlock()
	s := idle(c.t, 12000)
	s.Commit = 75
	q.Observe(s)
	q.mu.Lock()
	high := q.optimisticLocked()
	q.mu.Unlock()
	if high {
		t.Error("commit 75 %: optimistic")
	}
	q.Observe(idle(c.t, 12000))
	q.Ask(Request{Agent: "Zeus", Class: Heavy, Item: "merge", Lead: true, Worktree: "kiri-wt/train", Command: "make -k check"}, nil)
	q.mu.Lock()
	during := q.optimisticLocked()
	q.mu.Unlock()
	if during {
		t.Error("the lead's check running: optimistic")
	}
}

func TestOptimisticKillsSooner(t *testing.T) {
	r := DefaultRules()
	if r.killFor() != r.KillFor {
		t.Errorf("cautious: %s", r.killFor())
	}
	r.GrowthShare = 0.25
	if r.killFor() != 30*time.Second || !strings.Contains(r.lowWhy(), "30s") {
		t.Errorf("optimistic: %s %q", r.killFor(), r.lowWhy())
	}
}

// slots.largestShare below 1 lets a two-run board in (Zeus's 19:29): only
// when every heavy run going may run again and the commit limit holds the
// whole growth uncounted (Iris #30416).
func TestTheLargestGrowthAtHalfNeedsRerunnableRunsAndCommitRoom(t *testing.T) {
	board := func(running Request, commitFree uint64) (Ticket, string) {
		q, c := optimisticQueue(t, 9400)
		q.SetLargestShare(0.5)
		q.Learn(running, 4300*MB, true)
		g, _ := q.Ask(running, nil)
		q.Measure(g.ID, 60*MB)
		check := Request{Agent: "Hestia", Class: Heavy, Item: "#951", Worktree: "kiri-wt/hestia-x", Command: "make -k check"}
		q.Learn(check, 3500*MB, true)
		c.add(time.Minute)
		s := idle(c.t, 9400)
		s.CommitFree = commitFree
		q.Observe(s)
		return q.Ask(check, nil)
	}
	chain := Request{Agent: "Boreas", Class: Heavy, Item: "#917", Worktree: "kiri-wt/boreas-actions", Command: "./build.cmd clang && make tidy-changed"}
	if got, why := board(chain, 20000*MB); got.State != Granted || !got.Optimistic {
		t.Errorf("a rerunnable chain, room in the commit limit: %s optimistic %v %q", got.State, got.Optimistic, why)
	}
	if got, _ := board(chain, 8000*MB); got.State != Queued {
		t.Errorf("the commit limit can't hold the whole growth: %s", got.State)
	}
	dist := Request{Agent: "Apollo", Class: Heavy, Item: "#959", Worktree: "kiri-wt/v006", Command: "make dist ZIP=1"}
	if got, _ := board(dist, 20000*MB); got.State != Queued {
		t.Errorf("beside make dist: %s", got.State)
	}
}

func TestWhichCommandsMayRunAgain(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"set -o pipefail; ./build.cmd release > build/r.log 2>&1; echo r=$?; (cd build/release/bin && ./kiri-tests-app.exe | grep ERROR)", true},
		{"git log --oneline -1; make tidy-changed && make format-check", true},
		{"make -k check", true},
		{"go test ./internal/slots/ && go vet ./...", true},
		{"make dist ZIP=1", false},
		{"git commit -am x && make check", false},
		{"./build.cmd release && rm -rf build/x", false},
		{"$B/run.sh", false},
		{"python tools/dist.py build/release/bin build/dist", false},
		{"zig build install", false},
		{"bash -c \"rm -rf build/x && make check\"", false}, // Iris on baf4e36
		{"cmd //c \"del /q out\\* && build.cmd release\"", false},
		{"bash -c \"make check\"", true},
		{"cmake -E remove_directory build/x", false},
		{"cmake --install build/release", false},
		{"cmake --build build/release && build/release/bin/kiri-tests-app.exe", true},
		{"x=$(git rev-parse HEAD); ./build.cmd release", true},
		{"x=$(git stash); ./build.cmd release", false},
		{"cd ../other-wt && ./build.cmd release > build.log", false}, // Hestia #30472
		{"cd /c/Users/x/kiri && make check", false},
		{"cd build/release/bin && ./kiri-tests-app.exe", true},
		{"./build.cmd release 2>&1 | tee build/r.log", true},
		{"./build.cmd release 2>&1 | tee ../r.log", false},
		{"sed -i 's/a/b/' ../kiri/x.txt && make check", false},
		{"pushd C:\\Users\\x && ./build.cmd release", false},
		{"cd && ./build.cmd release", false},
		{"cd - && make check", false},
		{"sed --in-place=.bak 's/a/b/' /c/x.txt && make check", false},
	} {
		if got := Rerunnable(c.cmd); got != c.want {
			t.Errorf("Rerunnable(%q) = %v, want %v", c.cmd, got, c.want)
		}
	}
}
