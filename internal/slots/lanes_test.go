package slots

import (
	"strings"
	"testing"
	"time"
)

// lanesQueue is warmQueue in lanes mode (TODO #980).
func lanesQueue(t *testing.T, freeMB uint64) (*Queue, *clock) {
	t.Helper()
	q, c := warmQueue(t, freeMB)
	q.SetMode(ModeLanes)
	return q, c
}

func laneBuild(wt string) Request {
	r := warmBuild(wt)
	r.JobsFollow = true
	return r
}

func mergeCheck() Request {
	return Request{Agent: "Zeus", Class: Heavy, Item: "merge", Lead: true, ByLead: true, Worktree: "kiri", Command: "make check"}
}

// Two builds take the two build lanes and the merge check its own, whatever
// their learned peaks say: 8 GB each on 4 GB free (Mike #30784, #30793).
func TestLanesAdmitTwoBuildsAndTheMergeCheckWhateverTheirPeaks(t *testing.T) {
	q, _ := lanesQueue(t, 4000)
	learnWarm(q, 8000, "a", "b", "c")
	q.Learn(mergeCheck(), 8000*MB, true)
	a, why := q.Ask(laneBuild("a"), nil)
	if a.State != Granted || a.Beside || a.HalfJobs {
		t.Fatalf("the first build alone: %s beside %v half %v %q", a.State, a.Beside, a.HalfJobs, why)
	}
	b, why := q.Ask(laneBuild("b"), nil)
	if b.State != Granted || !b.Beside || !b.HalfJobs || b.Small {
		t.Fatalf("the second build: %s beside %v half %v small %v %q; want granted with half the cores", b.State, b.Beside, b.HalfJobs, b.Small, why)
	}
	c, why := q.Ask(laneBuild("c"), nil)
	if c.State != Queued || !strings.Contains(why, "both build lanes are busy (a #939, b #939)") {
		t.Fatalf("a third build: %s %q", c.State, why)
	}
	m, why := q.Ask(mergeCheck(), nil)
	if m.State != Granted || m.Beside {
		t.Fatalf("the merge check beside two builds: %s beside %v %q", m.State, m.Beside, why)
	}
	q.Measure(m.ID, 9200*MB) // at its padded peak: it reserves nothing more (TODO #1375)
	m2, why := q.Ask(mergeCheck(), nil)
	if m2.State != Queued || !strings.Contains(why, "the kiri merge lane is busy") { // its repository's (TODO #1287)
		t.Fatalf("a second merge check: %s %q", m2.State, why)
	}
	// A build ends: the waiting one takes its lane, the merge check waiting
	// for its own lane does not hold it.
	q.Release(a.ID)
	if got, _ := q.Ticket(c.ID); got.State != Granted || !got.Beside {
		t.Fatalf("c after a: %s beside %v (%q)", got.State, got.Beside, q.Why(c.ID))
	}
	if got, _ := q.Ticket(m2.ID); got.State != Queued {
		t.Fatalf("the second merge check took a build lane: %s", got.State)
	}
}

// A build granted alone while another waits gets half the cores too: the
// other one is about to join it.
func TestABuildWithAnotherWaitingGetsHalfTheCores(t *testing.T) {
	q, _ := lanesQueue(t, 1000) // under LaneFree: both wait
	a, _ := q.Ask(laneBuild("a"), nil)
	b, _ := q.Ask(laneBuild("b"), nil)
	if a.State != Queued || b.State != Queued {
		t.Fatalf("with 1000 MB free: %s %s", a.State, b.State)
	}
	q.Observe(idle(q.now(), 9000))
	ga, _ := q.Ticket(a.ID)
	gb, _ := q.Ticket(b.ID)
	if ga.State != Granted || gb.State != Granted || !ga.Beside || !gb.Beside {
		t.Fatalf("both on 9000 MB: %+v %+v", ga, gb)
	}
}

// The floors still hold every lane: free memory, commit headroom, the commit
// charge (Iris #30808).
func TestTheLaneFloorsHold(t *testing.T) {
	q, c := lanesQueue(t, 1500)
	a, why := q.Ask(laneBuild("a"), nil)
	if a.State != Queued || !strings.Contains(why, "free memory is 1500 MB; a run starts in a lane with 2000 MB free") {
		t.Fatalf("1500 MB free: %s %q", a.State, why)
	}
	s := idle(c.t, 9000)
	s.CommitFree, s.CommitKnown = 5000*MB, true
	q.Observe(s)
	if why := q.Why(a.ID); !strings.Contains(why, "5000 MB is left of the commit limit; a run starts in a lane with 6000 MB left") {
		t.Fatalf("5000 MB of commit left: %q", why)
	}
	s.CommitFree, s.Commit = 9000*MB, 90
	q.Observe(s)
	if why := q.Why(a.ID); !strings.Contains(why, "commit charge is 90%") {
		t.Fatalf("commit 90%%: %q", why)
	}
	s.Commit = 50
	q.Observe(s)
	if got, _ := q.Ticket(a.ID); got.State != Granted {
		t.Fatalf("with the floors met: %s %q", got.State, q.Why(a.ID))
	}
}

// The build lanes go shortest first: a short run asked after a long one
// takes the next free lane (TODO #977 inside the lanes).
func TestTheBuildLanesGoShortestFirst(t *testing.T) {
	q, _ := lanesQueue(t, 9000)
	for _, r := range []struct {
		wt   string
		took time.Duration
	}{{"a", 5 * time.Minute}, {"b", 5 * time.Minute}, {"h", 20 * time.Minute}, {"s", 2 * time.Minute}} {
		for range 2 {
			q.Learn(laneBuild(r.wt), 3000*MB, true)
			q.Ran(laneBuild(r.wt), r.took)
		}
	}
	a, _ := q.Ask(laneBuild("a"), nil)
	q.Ask(laneBuild("b"), nil)
	h, _ := q.Ask(laneBuild("h"), nil)
	s, _ := q.Ask(laneBuild("s"), nil)
	if h.State != Queued || s.State != Queued {
		t.Fatalf("h, s with both lanes busy: %s %s", h.State, s.State)
	}
	q.Release(a.ID)
	gs, _ := q.Ticket(s.ID)
	gh, _ := q.Ticket(h.ID)
	if gs.State != Granted || gh.State != Queued {
		t.Fatalf("the freed lane: s %s, h %s; want s (2 min) before h (20 min)", gs.State, gh.State)
	}
}

// slots.mode switches live: the same two 8 GB builds on 9 GB free wait in
// the estimate mode and run in lanes.
func TestTheModeSwitchesLive(t *testing.T) {
	q, _ := warmQueue(t, 9000)
	learnWarm(q, 8000, "a", "b")
	a, _ := q.Ask(laneBuild("a"), nil)
	q.Measure(a.ID, 1000*MB)
	b, why := q.Ask(laneBuild("b"), nil)
	if a.State != Granted || b.State != Queued {
		t.Fatalf("estimate mode: a %s, b %s %q", a.State, b.State, why)
	}
	q.SetMode(ModeLanes)
	if got, _ := q.Ticket(b.ID); got.State != Granted {
		t.Fatalf("after slots.mode lanes: %s %q", got.State, q.Why(b.ID))
	}
	if ModeOf("") != ModeLanes || ModeOf(" Estimate ") != ModeEstimate || ModeOf("x") != ModeLanes {
		t.Error("ModeOf")
	}
}

// A light run in lanes mode needs its own peak and LaneFree, not the heavy
// runs' growth (Iris on TODO #980).
func TestALightRunInLanesCountsNoHeavyGrowth(t *testing.T) {
	q, _ := lanesQueue(t, 3000)
	learnWarm(q, 8000, "a")
	a, _ := q.Ask(laneBuild("a"), nil)
	q.Measure(a.ID, 500*MB)
	light := Request{Agent: "Iris", Class: Light, Worktree: "devspace-go-wt/iris", Command: "go test ./internal/slots/"}
	for range 3 {
		q.Learn(light, 900*MB, true)
	}
	l, why := q.Ask(light, nil)
	if l.State != Granted {
		t.Fatalf("a 900 MB light run on 3000 MB free beside an 8 GB build: %s %q", l.State, why)
	}
	q.Observe(idle(q.now(), 2800))
	l2, why := q.Ask(light, nil)
	if l2.State != Queued || !strings.Contains(why, "needs 2900") {
		t.Fatalf("900 + LaneFree 2000 on 2800 MB: %s %q", l2.State, why)
	}
}

// A seed takes a build lane only when both are free.
func TestASeedWaitsForBothBuildLanes(t *testing.T) {
	q, _ := lanesQueue(t, 9000)
	a, _ := q.Ask(laneBuild("a"), nil)
	seed := laneBuild("seed")
	seed.Seed = true
	s, why := q.Ask(seed, nil)
	if s.State != Queued || !strings.Contains(why, "a seed never runs beside") {
		t.Fatalf("a seed beside a build: %s %q", s.State, why)
	}
	q.Release(a.ID)
	if got, _ := q.Ticket(s.ID); got.State != Granted {
		t.Fatalf("the seed with the lanes free: %s %q", got.State, q.Why(s.ID))
	}
}
