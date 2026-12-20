package slots

import "testing"

func TestWhichCommandsFollowTheSlotsJobCount(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"set -o pipefail; ./build.cmd release > build/r.log 2>&1; echo release=$?", true},
		{"cmd //c build.cmd debug && cmake --build build/x", true},
		{"go test ./internal/slots/ && go vet ./...", true},
		{"cargo build --release -p neiro-app", true},
		{"./build.cmd release && make tidy-changed", false}, // run-clang-tidy picks its own -j (Hestia)
		{"./build.cmd release && cd build/release/bin && ./kiri-tests-app.exe", false},
		{"zig build test", false},
		{"zig build -j$SLOT_JOBS test", true},
		{"make -k check", false},
		{"./build.cmd release > log; grep error log", true},
		{"./build.cmd release; B=build/release/bin; for p in avx2 scalar; do $B/kiri-tests-ui.exe --cpu=$p | tail -3; done", false},
		{"set -o pipefail; ./build.cmd release > build/r.log 2>&1; cd build/release/bin && ( r=\"$(./kiri-tests-ui.exe --cpu=$p 2>&1)\"; echo \"$r\" )", false},
		{"git log --oneline -1; ./build.cmd release && make format-check", true},
		{"git status", false},
	} {
		if got := FollowsSlotJobs(c.cmd); got != c.want {
			t.Errorf("FollowsSlotJobs(%q) = %v, want %v", c.cmd, got, c.want)
		}
	}
}

func following(wt string) Request {
	r := warmBuild(wt)
	r.JobsFollow = true
	return r
}

// A run at half the jobs learns under its kind's half key only, and a run
// that would go beside counts at its half runs once learned, at its full
// ones before (Mike #29544, TODO #963).
func TestARunBesideCountsAtItsHalfJobsPeak(t *testing.T) {
	q, _ := warmQueue(t, 9000)
	learnWarm(q, 3500, "a", "b")
	b := following("b")
	if peak, _, _ := q.besideWhyLocked(besideReq(b), true); peak != 3500*MB {
		t.Fatalf("no half runs yet: %d MB, want its full 3500", peak/MB)
	}
	half := besideReq(b)
	q.Learn(half, 2000*MB, true)
	here, _ := kindKeys(b, "build.cmd release")
	if full := q.kindPeaks[here]; len(full) != 3 || full[2] != 3500*MB {
		t.Errorf("a half run reached the full key: %v", full)
	}
	if peak, how, _ := q.besideWhyLocked(besideReq(b), true); peak != 2000*MB {
		t.Errorf("beside, with a half run: %d MB (%s), want 2000", peak/MB, how)
	}
	if peak, _, _ := q.besideWhyLocked(b, true); peak != 3500*MB {
		t.Errorf("alone (all the jobs): %d MB, want 3500", peak/MB)
	}
	notFollowing := warmBuild("b")
	if peak, _, _ := q.besideWhyLocked(besideReq(notFollowing), true); peak != 3500*MB {
		t.Errorf("a command that sets its own count, beside: %d MB, want its full 3500", peak/MB)
	}
}

// A run granted beside gets half the jobs only when its command follows the
// slot's count; then it counts, and learns, as a half run.
func TestOnlyAFollowingRunGrantedBesideIsAHalfRun(t *testing.T) {
	q, _ := warmQueue(t, 12000)
	learnWarm(q, 3500, "a", "b", "c")
	q.Learn(besideReq(following("b")), 2000*MB, true)
	if a, _ := q.Ask(following("a"), nil); a.State != Granted || a.HalfJobs {
		t.Fatalf("the first: %s half %v", a.State, a.HalfJobs)
	}
	b, why := q.Ask(following("b"), nil)
	if b.State != Granted || !b.Beside || !b.HalfJobs {
		t.Fatalf("a following run beside: %s beside %v half %v %q", b.State, b.Beside, b.HalfJobs, why)
	}
	q.mu.Lock()
	count := q.runningCountLocked(q.tickets[b.ID])
	q.mu.Unlock()
	if count != 2000*MB {
		t.Errorf("the half run going counts at %d MB, want 2000", count/MB)
	}
	q.Release(b.ID)
	c, _ := q.Ask(warmBuild("c"), nil) // its command sets its own count, or a step does not follow
	if c.State != Granted || !c.Beside || c.HalfJobs {
		t.Errorf("a non-following run beside: %s beside %v half %v", c.State, c.Beside, c.HalfJobs)
	}
}
