package slots

import (
	"strings"
	"testing"
)

// One merge lane per repository (TODO #1287, Zeus #42779, Mike #42797): a
// kiri train's long check no longer holds a Calx one back.

func repoCheck(worktree string) Request {
	r := mergeCheck()
	r.Worktree = worktree
	r.JobsFollow = true
	return r
}

func TestRepoOfNamesAWorktreesRepository(t *testing.T) {
	for _, c := range []struct{ wt, want string }{
		{"Calx-wt/train", "Calx"}, {"Zig/Calx", "Calx"}, {"kiri-wt/circe-app", "kiri"},
		{"devspace-go-wt/apollo-x", "devspace-go"}, {`C:\Users\A\Projects\Zig\Calx-wt\train`, "Calx"},
		{"kiri", "kiri"}, {"", ""}, {"-wt/x", "x"}, // a bare "-wt" names no repository
	} {
		if got := RepoOf(c.wt); got != c.want {
			t.Errorf("RepoOf(%q) = %q, want %q", c.wt, got, c.want)
		}
	}
}

// The bug: kiri's check waiting behind Calx's running one starts at once, in
// its own lane, with half the cores; the first keeps the cores it started
// with (a running make can't shrink).
func TestAKiriCheckStartsBesideARunningCalxCheck(t *testing.T) {
	q, _ := lanesQueue(t, 9000)
	calx, why := q.Ask(repoCheck("Calx-wt/train"), nil)
	if calx.State != Granted || calx.Beside || calx.HalfJobs {
		t.Fatalf("Calx's check alone: %s beside %v half %v %q; want every core", calx.State, calx.Beside, calx.HalfJobs, why)
	}
	kiri, why := q.Ask(repoCheck("kiri-wt/train"), nil)
	if kiri.State != Granted || !kiri.Beside || !kiri.HalfJobs || kiri.Lane != "merge" {
		t.Fatalf("kiri's check beside Calx's: %s beside %v half %v lane %q %q; want granted with half the cores", kiri.State, kiri.Beside, kiri.HalfJobs, kiri.Lane, why)
	}
	if line := q.LanesLine(); !strings.Contains(line, "merge Calx: Zeus Calx-wt/train") || !strings.Contains(line, "merge kiri: Zeus kiri-wt/train") {
		t.Fatalf("the board: %q", line)
	}
	// a second Calx check still waits for Calx's lane, not kiri's
	again, why := q.Ask(repoCheck("Calx-wt/train"), nil)
	if again.State != Queued || !strings.Contains(why, "the Calx merge lane is busy") {
		t.Fatalf("a second Calx check: %s %q", again.State, why)
	}
	q.Release(kiri.ID)
	if got, _ := q.Ticket(again.ID); got.State != Queued {
		t.Fatalf("kiri's lane freed Calx's waiting check: %s", got.State)
	}
	q.Release(calx.ID)
	if got, _ := q.Ticket(again.ID); got.State != Granted || got.Beside {
		t.Fatalf("after Calx's check: %s beside %v (%q)", got.State, got.Beside, q.Why(again.ID))
	}
}

// One repository whatever the case of its path (Iris m1): 'Calx-wt\train'
// and 'calx-wt/train' share Calx's lane; the board keeps the name as typed.
func TestARepositorysLaneIgnoresCase(t *testing.T) {
	q, _ := lanesQueue(t, 9000)
	a, _ := q.Ask(repoCheck(`C:\Projects\Calx-wt\train`), nil)
	b, why := q.Ask(repoCheck("calx-wt/train"), nil)
	if a.State != Granted || b.State != Queued || !strings.Contains(why, "the calx merge lane is busy") {
		t.Fatalf("one repository in two cases: %s %s %q", a.State, b.State, why)
	}
	if line := q.LanesLine(); !strings.Contains(line, "merge Calx: ") {
		t.Fatalf("the board: %q", line)
	}
}

// Two repositories' checks queued together start together, each with half
// the cores; a lone one gets every core.
func TestTwoRepositoriesChecksQueuedTogetherStartTogether(t *testing.T) {
	q, _ := lanesQueue(t, 1000) // under LaneFree: both wait
	a, _ := q.Ask(repoCheck("Calx-wt/train"), nil)
	b, _ := q.Ask(repoCheck("kiri-wt/train"), nil)
	if a.State != Queued || b.State != Queued {
		t.Fatalf("with 1000 MB free: %s %s", a.State, b.State)
	}
	q.Observe(idle(q.now(), 9000))
	ga, _ := q.Ticket(a.ID)
	gb, _ := q.Ticket(b.ID)
	if ga.State != Granted || gb.State != Granted || !ga.Beside || !gb.Beside || !ga.HalfJobs || !gb.HalfJobs {
		t.Fatalf("both on 9000 MB: %+v %+v", ga, gb)
	}
}

// The second check needs commit headroom for two (Iris p2): under twice
// LaneCommitFree it waits, saying so, while the first runs.
func TestASecondRepositorysCheckWaitsForCommitHeadroom(t *testing.T) {
	q, c := lanesQueue(t, 9000)
	calx, _ := q.Ask(repoCheck("Calx-wt/train"), nil)
	s := idle(c.t, 9000)
	s.CommitFree, s.CommitKnown = 8000*MB, true // over LaneCommitFree (6000), under twice it
	q.Observe(s)
	kiri, why := q.Ask(repoCheck("kiri-wt/train"), nil)
	if kiri.State != Queued || !strings.Contains(why, "another repository's merge check runs and 8000 MB is left of the commit limit; a second check starts with 12000 MB left") {
		t.Fatalf("kiri's check on 8000 MB of commit: %s %q", kiri.State, why)
	}
	s.CommitFree = 13000 * MB
	q.Observe(s)
	if got, _ := q.Ticket(kiri.ID); got.State != Granted || !got.Beside {
		t.Fatalf("with room for two: %s %q", got.State, q.Why(kiri.ID))
	}
	_ = calx
}

// A quiet run still waits for every run, both checks included; a build
// alone beside two checks keeps every core (the merge lanes are never lent
// and don't count in the build lanes' halves).
func TestQuietWaitsForBothChecksAndBuildsCountOnlyBuilds(t *testing.T) {
	q, _ := lanesQueue(t, 9000)
	cx, _ := q.Ask(repoCheck("Calx-wt/train"), nil)
	kx, _ := q.Ask(repoCheck("kiri-wt/train"), nil)
	q.Measure(cx.ID, 9200*MB) // both at their padded peaks: no reserve (TODO #1375)
	q.Measure(kx.ID, 9200*MB)
	b, why := q.Ask(laneBuild("a"), nil)
	if b.State != Granted || b.Beside {
		t.Fatalf("a build beside two checks: %s beside %v %q", b.State, b.Beside, why)
	}
	quiet, why := q.Ask(Request{Agent: "Hestia", Class: Quiet, Item: "#626"}, nil)
	if quiet.State != Queued {
		t.Fatalf("a quiet run beside two checks and a build: %s %q", quiet.State, why)
	}
}

// Held, no check starts in any lane; released, both start.
func TestHoldHoldsEveryMergeLane(t *testing.T) {
	q, _ := lanesQueue(t, 9000)
	q.Hold(true)
	a, _ := q.Ask(repoCheck("Calx-wt/train"), nil)
	b, _ := q.Ask(repoCheck("kiri-wt/train"), nil)
	if a.State != Queued || b.State != Queued {
		t.Fatalf("held: %s %s", a.State, b.State)
	}
	q.Hold(false)
	ga, _ := q.Ticket(a.ID)
	gb, _ := q.Ticket(b.ID)
	if ga.State != Granted || gb.State != Granted {
		t.Fatalf("released: %s %s (%q, %q)", ga.State, gb.State, q.Why(a.ID), q.Why(b.ID))
	}
}
