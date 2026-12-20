package slots

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// clock is a test's time, moved by hand.
type clock struct{ t time.Time }

func (c *clock) now() time.Time              { return c.t }
func (c *clock) add(d time.Duration)         { c.t = c.t.Add(d) }
func (c *clock) sample(freeMB uint64) Sample { return machine(c.t, freeMB) }

// machine is a 16 GB machine with freeMB free, commit 50%, C: 100 GB free.
func machine(at time.Time, freeMB uint64) Sample {
	return Sample{At: at, Free: freeMB * MB, Total: 16000 * MB, Commit: 50, CPU: -1,
		SystemDisk: Disk{Name: "C:", Free: 100 * GB, Total: 256 * GB}}
}

// newTestQueue is a queue under the default rules with no grant gap, on a
// machine with 12000 MB free, but two heavy runs and a third with room, as
// the rules were before TODO #155: the limits' logic is tested on them.
func newTestQueue(t *testing.T) (*Queue, *clock, *[]string) {
	t.Helper()
	c := &clock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	rules := DefaultRules()
	rules.GrantGap = 0
	rules.MaxHeavy, rules.ThirdHeavyFree = 2, 8000*MB
	rules.SmallHeavyPeak = 0  // no small run beside them (TODO #195)
	rules.SecondHeavyLeft = 0 // nor any by its peak (TODO #308)
	q := NewQueue(rules, c.now)
	q.Observe(c.sample(12000))
	return q, c, nil
}

func ask(q *Queue, agent string, class Class, started *[]string) Ticket {
	t, _ := q.Ask(Request{Agent: agent, Class: class, Item: "#1"}, func(t Ticket) { *started = append(*started, t.Agent) })
	return t
}

func TestTwoHeavyRunsAtOnceAndAThirdOnlyWithRoom(t *testing.T) {
	q, c, _ := newTestQueue(t)
	var started []string
	a, b := ask(q, "Athena", Heavy, &started), ask(q, "Boreas", Heavy, &started)
	if a.State != Granted || b.State != Granted {
		t.Fatalf("two heavy runs: %s %s", a.State, b.State)
	}
	q.Observe(c.sample(7000))
	third, why := q.Ask(Request{Agent: "Circe", Class: Heavy}, nil)
	if third.State != Queued || !strings.Contains(why, "2 heavy runs hold the slots") {
		t.Fatalf("a third heavy run with 7000 MB free: %s (%s)", third.State, why)
	}
	q.Learn(Request{Class: Heavy}, 1000*MB, true) // the command's peak is known (TODO #109)
	if events := q.Observe(c.sample(9000)); len(events) != 1 || events[0].Ticket.Agent != "Circe" {
		t.Fatalf("with 9000 MB free the third should be granted: %+v", events)
	}
	fourth, _ := q.Ask(Request{Agent: "Demeter", Class: Heavy}, nil)
	if fourth.State != Queued {
		t.Error("a fourth heavy run was granted")
	}
	if len(started) != 2 || started[0] != "Athena" || started[1] != "Boreas" {
		t.Errorf("started %v", started)
	}
}

// Builds outside the queue hold heavy slots' places: the machine carries
// them all the same (Circe).
func TestUnclaimedBuildsCountAgainstTheLimits(t *testing.T) {
	q, c, _ := newTestQueue(t)
	q.Observe(c.sample(7000))
	q.SetUnclaimed(1)
	var started []string
	ask(q, "Athena", Heavy, &started)
	second, why := q.Ask(Request{Agent: "Boreas", Class: Heavy}, nil)
	if second.State != Queued || !strings.Contains(why, "2 heavy runs hold the slots (1 of them unclaimed") {
		t.Fatalf("with one unclaimed build, a second heavy grant: %s %q", second.State, why)
	}
	q.SetUnclaimed(0)
	q.Observe(c.sample(7000))
	if got, _ := q.Ticket(second.ID); got.State != Granted {
		t.Error("the slot was not granted once the unclaimed build ended")
	}
}

func TestMemoryCommitAndDiskHoldAGrant(t *testing.T) {
	q, c, _ := newTestQueue(t)
	var started []string
	q.Observe(c.sample(5000))
	heavy, why := q.Ask(Request{Agent: "Athena", Class: Heavy}, func(t Ticket) { started = append(started, t.Agent) })
	if heavy.State != Queued || !strings.Contains(why, "free memory is 5000 MB, a heavy run needs 6000") {
		t.Fatalf("heavy with 5000 MB free: %s %q", heavy.State, why)
	}
	if light := ask(q, "Eos", Light, &started); light.State != Granted {
		t.Error("a light run waits behind a heavy one; classes queue apart")
	}
	q.Observe(c.sample(6500))
	if len(started) != 2 || started[1] != "Athena" {
		t.Fatalf("started %v; Athena once memory freed up", started)
	}

	s := c.sample(12000)
	s.Commit = 90
	q.Observe(s)
	gaia, why := q.Ask(Request{Agent: "Gaia", Class: Light}, nil)
	if !strings.Contains(why, "commit charge is 90%") {
		t.Errorf("commit: %q", why)
	}
	q.Release(gaia.ID)
	s.Commit, s.SystemDisk.Free = 50, 15*GB
	q.Observe(s)
	if _, why := q.Ask(Request{Agent: "Iris", Class: Light}, nil); !strings.Contains(why, "C: has 15.0 GB free") {
		t.Errorf("disk: %q", why)
	}
}

func TestTheQueueIsFirstInFirstOutPerClassAndTheLeadGoesFirst(t *testing.T) {
	q, c, _ := newTestQueue(t)
	q.Observe(c.sample(7000)) // room for two heavy runs, not a third
	var started []string
	ask(q, "Athena", Heavy, &started)
	ask(q, "Boreas", Heavy, &started)
	c.add(time.Second)
	ask(q, "Demeter", Heavy, &started)
	c.add(time.Second)
	ask(q, "Eos", Heavy, &started)
	c.add(time.Second)
	lead, _ := q.Ask(Request{Agent: "Zeus", Class: Heavy, Lead: true}, func(t Ticket) { started = append(started, t.Agent) })
	if lead.State != Queued {
		t.Fatal("the lead's run passed the class limit")
	}
	if why := q.Why(lead.ID); !strings.Contains(why, "heavy runs hold the slots") {
		t.Errorf("the lead waits for a slot, not behind others: %q", why)
	}
	first := q.Tickets()[0]
	q.Release(first.ID)
	q.Release(q.Tickets()[0].ID)
	if strings.Join(started, " ") != "Athena Boreas Zeus Demeter" {
		t.Fatalf("grant order %v; want the lead first, then by ask time", started)
	}
	waiting := q.Tickets()
	if last := waiting[len(waiting)-1]; last.Agent != "Eos" || last.State != Queued {
		t.Errorf("Eos should still wait: %+v", waiting)
	}
	if !q.Release(last(waiting).ID) || q.Release(last(waiting).ID) {
		t.Error("a queued ticket is cancelled once")
	}
}

func last(ts []Ticket) Ticket { return ts[len(ts)-1] }

// One heavy run at a time: it runs at full power and the rest queue (Mike,
// TODO #155), but for a small one beside it (TODO #195) or one whose peak
// fits with 3000 MB to spare (TODO #308): here both at 5000 MB leave too
// little of 12999.
func TestOneHeavyRunAtATimeByDefault(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	q := NewQueue(DefaultRules(), c.now)
	q.Observe(c.sample(12999))
	var started []string
	ask(q, "Athena", Heavy, &started)
	c.add(time.Minute)
	q.Learn(Request{Class: Heavy}, 5000*MB, true) // not a small one (TODO #195)
	second, why := q.Ask(Request{Agent: "Boreas", Class: Heavy}, nil)
	// One run, one slot: said so, not "1 heavy runs hold the slots"
	// (Dionysus on TODO #155).
	if second.State != Queued || !strings.Contains(why, "1 heavy run holds the slot") || strings.Contains(why, "the slots") {
		t.Errorf("a second heavy run with 12999 MB free: %s %q", second.State, why)
	}
	if light := ask(q, "Eos", Light, &started); light.State != Granted {
		t.Error("a light run waited for the heavy one")
	}
}

// A quiet run holds the whole machine: an agent asks one an hour at most,
// the lead any time (Zeus, Apollo F18; TODO #121).
func TestOneQuietRunAnHourPerAgent(t *testing.T) {
	q, c, _ := newTestQueue(t)
	if why := q.TakeQuietTurn("Artemis", false); why != "" {
		t.Fatalf("the first quiet ask: %q", why)
	}
	c.add(30 * time.Minute)
	if why := q.TakeQuietTurn("Artemis", false); !strings.Contains(why, "an agent asks one every 1h0m0s at most") {
		t.Errorf("a second quiet ask in the hour: %q", why)
	}
	if q.TakeQuietTurn("Eos", false) != "" || q.TakeQuietTurn("Zeus", true) != "" || q.TakeQuietTurn("Zeus", true) != "" {
		t.Error("another agent's or the lead's quiet ask was refused")
	}
	c.add(31 * time.Minute)
	if why := q.TakeQuietTurn("Artemis", false); why != "" {
		t.Errorf("a quiet ask an hour later: %q", why)
	}
}

// Cancel takes back a queued ticket only; a granted one stays its job's
// (TODO #119).
func TestCancelTakesBackOnlyAQueuedTicket(t *testing.T) {
	q, c, _ := newTestQueue(t)
	q.Observe(c.sample(7000))
	var started []string
	first := ask(q, "Athena", Heavy, &started)
	ask(q, "Boreas", Heavy, &started)
	third := ask(q, "Circe", Heavy, &started)
	if got, ok := q.Cancel(third.ID); !ok || got.Agent != "Circe" {
		t.Fatalf("a queued ticket was not cancelled: %+v %v", got, ok)
	}
	fourth := ask(q, "Demeter", Heavy, &started)
	q.Release(first.ID)
	if got, ok := q.Cancel(fourth.ID); ok || got.State != Granted {
		t.Fatalf("a granted ticket was cancelled: %+v %v", got, ok)
	}
	if _, held := q.Ticket(fourth.ID); !held {
		t.Error("the granted ticket left the queue")
	}
	if _, ok := q.Cancel(99); ok {
		t.Error("a missing ticket was cancelled")
	}
}

// A heavy grant waits for the last heavy one's memory to show; a light one
// does not wait for the gap (it is small), only for memory (TODO #106).
func TestAHeavyGrantWaitsForTheLastHeavyOnesMemoryToShow(t *testing.T) {
	q, c, _ := newTestQueue(t)
	q.rules.GrantGap = 20 * time.Second
	var started []string
	ask(q, "Athena", Heavy, &started)
	second, why := q.Ask(Request{Agent: "Boreas", Class: Heavy}, nil)
	if second.State != Queued || !strings.Contains(why, "for its memory to show") {
		t.Fatalf("a second heavy grant at once: %s %q", second.State, why)
	}
	if light, why := q.Ask(Request{Agent: "Eos", Class: Light}, nil); light.State != Granted {
		t.Errorf("a light run waited for the heavy gap: %s %q", light.State, why)
	}
	if light, _ := q.Ask(Request{Agent: "Gaia", Class: Light}, nil); light.State != Granted {
		t.Error("a light run waited for the last light grant")
	}
	c.add(21 * time.Second)
	if events := q.Observe(c.sample(12000)); len(events) != 1 || events[0].Ticket.Agent != "Boreas" {
		t.Fatalf("after the gap: %+v", events)
	}
}

// TestLowMemoryForAMinuteIsReported: the queue says when free memory stayed
// under the limit on every sample for a minute (the server then stops the
// hungriest job), not on a dip; the stopped run's agent asks again first.
func TestLowMemoryForAMinuteIsReported(t *testing.T) {
	q, c, _ := newTestQueue(t)
	low := func(n int, freeMB uint64) (events []Event) {
		for i := 0; i < n; i++ {
			c.add(8 * time.Second)
			for _, e := range q.Observe(c.sample(freeMB)) {
				if e.Kind == "low" {
					events = append(events, e)
				}
			}
		}
		return events
	}
	if got := low(5, 400); len(got) != 0 {
		t.Fatalf("a 40 s dip was reported: %+v", got)
	}
	low(1, 3000)
	got := low(9, 500)
	if len(got) != 1 || !strings.Contains(got[0].Why, "under 1000 MB or commit at 95% or more for 1m0s") {
		t.Fatalf("a minute under 1000 MB: %+v", got)
	}
	if again := low(3, 500); len(again) != 0 {
		t.Errorf("the next report needs a full minute again: %+v", again)
	}

	q.Observe(c.sample(7000))
	var started []string
	ask(q, "Athena", Heavy, &started)
	ask(q, "Gaia", Heavy, &started)
	c.add(time.Second)
	ask(q, "Demeter", Heavy, &started)
	q.Bump("Boreas")
	c.add(time.Second)
	boreas := ask(q, "Boreas", Heavy, &started)
	if why := q.Why(boreas.ID); !strings.Contains(why, "heavy runs hold the slots") {
		t.Errorf("a bumped ask waits behind someone: %q", why)
	}
	q.Release(q.Tickets()[0].ID)
	if started[len(started)-1] != "Boreas" {
		t.Errorf("started %v; the bumped agent goes first", started)
	}
}

// A third heavy run needs more than room now: the running heavy and light
// runs and it, at their learned peaks (the most of a command's last runs in
// a slot), must leave ThirdHeavyLeft free; a command with no learned peak
// gets no third place (Zeus, Circe, after the 12:16 incident: three
// neiro-app test links of 3.7 GB each beside a 2.1 GB light release build;
// TODO #109).
func TestAThirdHeavyNeedsTheLearnedPeaksToFit(t *testing.T) {
	q, c, _ := newTestQueue(t)
	build := func(agent, wt string) Request {
		return Request{Agent: agent, Class: Heavy, Item: "#1", Worktree: "neiro-wt/" + wt,
			Command: "cd C:/P/neiro-wt/" + wt + " && cargo test -p neiro-app"}
	}
	a, _ := q.Ask(build("Athena", "a"), nil)
	b, _ := q.Ask(build("Boreas", "b"), nil)
	gate := Request{Agent: "Eos", Class: Light, Worktree: "devspace-wt/x", Command: "go test ./..."}
	light, _ := q.Ask(gate, nil)
	q.Observe(c.sample(9000))
	third, why := q.Ask(build("Circe", "c"), nil)
	if third.State != Queued || !strings.Contains(why, "no learned peak") {
		t.Fatalf("a third heavy run of a command never measured: %s %q", third.State, why)
	}
	// An earlier run of the same command in another worktree; a stopped
	// run's lower peak does not lower what was learned.
	q.Learn(build("Gaia", "old"), 3700*MB, true)
	q.Learn(build("Gaia", "old"), 1000*MB, false)
	if peak, ok := q.Peak(build("Circe", "c")); !ok || peak != 3700*MB {
		t.Fatalf("learned peak %d MB, %v; want 3700 for the command in any worktree", peak/MB, ok)
	}
	q.Measure(a.ID, 1500*MB)
	q.Measure(b.ID, 1500*MB)
	q.Observe(c.sample(9000))
	if why := q.Why(third.ID); !strings.Contains(why, "Eos's running light run has no learned peak") {
		t.Fatalf("a running light run with no learned peak: %q", why)
	}
	q.Learn(gate, 1500*MB, true)
	q.Measure(light.ID, 500*MB)
	q.Observe(c.sample(9000))
	if why := q.Why(third.ID); !strings.Contains(why, "9100 MB more at their peaks") {
		t.Fatalf("the heavy runs still grow by 2 x 2200 MB, the light one by 1000, and the third takes 3700: %q", why)
	}
	q.Measure(a.ID, 3500*MB)
	q.Measure(b.ID, 3600*MB)
	if events := q.Observe(c.sample(9000)); len(events) != 1 || events[0].Ticket.ID != third.ID {
		t.Fatalf("5000 MB more at their peaks leaves 4000 of 9000 MB free: %+v (%q)", events, q.Why(third.ID))
	}
}

// A light run needs its 3000 MB beside what the running heavy runs may
// still take to reach their learned peaks (Circe: a light release build
// took 2.1 GB the heavy links were about to; TODO #109).
func TestALightRunLeavesTheHeavyRunsTheirPeaks(t *testing.T) {
	q, c, _ := newTestQueue(t)
	build := Request{Agent: "Athena", Class: Heavy, Worktree: "neiro-wt/a", Command: "cargo test -p neiro-app"}
	q.Learn(build, 3700*MB, true)
	a, _ := q.Ask(build, nil)
	q.Measure(a.ID, 1500*MB)
	q.Observe(c.sample(5000))
	light, why := q.Ask(Request{Agent: "Eos", Class: Light}, nil)
	if light.State != Queued || !strings.Contains(why, "a light run needs 3000 and the running heavy runs may still take 2200") {
		t.Fatalf("a light run beside a heavy one 2200 MB short of its peak, 5000 MB free: %s %q", light.State, why)
	}
	q.Measure(a.ID, 3000*MB)
	if events := q.Observe(c.sample(5000)); len(events) != 1 || events[0].Ticket.ID != light.ID {
		t.Fatalf("with 700 MB still to come, 5000 MB free fits a light run: %+v (%q)", events, q.Why(light.ID))
	}
}

// A command's peak is learned under the words that say what it builds, so
// the same build written another way (steps such as cd or echo, variables,
// job counts, output filters and redirections, word order) is one, and
// another build is not (Circe, TODO #109).
func TestThePeakKeyIsWhatTheCommandBuilds(t *testing.T) {
	key := peakKey(Request{Worktree: "neiro-wt/a", Command: "cd C:/P/neiro-wt/a && export CARGO_TARGET_DIR=$PWD/target CARGO_BUILD_JOBS=4 && cargo test -p neiro-app -j 4 2>&1 | tail -30"})
	for _, same := range []string{
		"cd C:/P/neiro-wt/b; echo start; CARGO_INCREMENTAL=0 cargo test -j4 -p neiro-app > target/log.txt",
		"cargo   test  -p neiro-app",
		"env RUSTFLAGS=-Dwarnings cargo -p neiro-app test --jobs=8 2> err.txt",
	} {
		if got := peakKey(Request{Worktree: "neiro-wt/b", Command: same}); got != key {
			t.Errorf("%q: key %q, want %q", same, got, key)
		}
	}
	for _, other := range []string{"cargo test -p neiro-core", "cargo build --release -p neiro-app", "cargo clippy -p neiro-app", "echo cargo test -p neiro-app"} {
		if peakKey(Request{Worktree: "neiro-wt/a", Command: other}) == key {
			t.Errorf("%q shares the key of cargo test -p neiro-app", other)
		}
	}
	if peakKey(Request{Worktree: "sayumi-wt/a", Command: "cargo test -p neiro-app"}) == key {
		t.Error("another repository's build shares the key")
	}
}

// The learned peaks outlive a restart: they are kept in a file in the state
// folder and read when the queue starts (Circe, TODO #109).
func TestTheLearnedPeaksAreKeptInTheStateFolder(t *testing.T) {
	file := filepath.Join(t.TempDir(), "slot-peaks.json")
	q, _, _ := newTestQueue(t)
	var protected []string
	if err := q.KeepPeaks(file, func(path string) error { protected = append(protected, path); return nil }); err != nil {
		t.Fatal(err)
	}
	q.Learn(Request{Worktree: "neiro-wt/a", Command: "cargo test -p neiro-app"}, 3700*MB, true)
	if len(protected) != 1 || protected[0] != file+".tmp" {
		t.Errorf("protected %v; want the new copy made the user's own before it replaces the file (TODO #121)", protected)
	}
	again, _, _ := newTestQueue(t)
	if err := again.KeepPeaks(file, nil); err != nil {
		t.Fatal(err)
	}
	if peak, ok := again.Peak(Request{Worktree: "neiro-wt/b", Command: "cargo test -p neiro-app"}); !ok || peak != 3700*MB {
		t.Errorf("after a restart: %d MB, %v; want 3700", peak/MB, ok)
	}
	if err := NewQueue(DefaultRules(), nil).KeepPeaks(filepath.Join(t.TempDir(), "none.json"), nil); err != nil {
		t.Errorf("a missing file: %v", err)
	}
	if err := os.WriteFile(file, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := NewQueue(DefaultRules(), nil).KeepPeaks(file, nil); err == nil {
		t.Error("a broken file was read without an error")
	}
}

// A quiet run (a timing probe) runs alone: it waits for every slot run to
// end, and nothing starts while it runs, not even the lead's (Zeus, for
// Artemis's #104 probe; TODO #108). A heavy run asked after a waiting one
// waits behind it; a light one passes it until it can start, and builds
// outside the queue, which it cannot end, do not hold it back (Circe,
// Dionysus F17; TODO #112).
func TestAQuietRunWaitsForEveryRunAndRunsAlone(t *testing.T) {
	q, c, _ := newTestQueue(t)
	var started []string
	athena := ask(q, "Athena", Heavy, &started)
	c.add(time.Second)
	eos := ask(q, "Eos", Light, &started)
	c.add(time.Second)
	probe, why := q.Ask(Request{Agent: "Artemis", Class: Quiet, Item: "#104"}, func(t Ticket) { started = append(started, t.Agent) })
	if probe.State != Queued || !strings.Contains(why, "waits for every run to end: still running 1 heavy and 1 light") {
		t.Fatalf("a quiet run beside others: %s %q", probe.State, why)
	}
	c.add(time.Second)
	gaia := ask(q, "Gaia", Heavy, &started)
	if gaia.State != Queued || !strings.Contains(q.Why(gaia.ID), "Artemis's quiet run for #104 waits ahead") {
		t.Fatalf("a heavy run passed a waiting quiet one: %s %q", gaia.State, q.Why(gaia.ID))
	}
	boreas := ask(q, "Boreas", Light, &started)
	if boreas.State != Granted {
		t.Fatalf("a light run waited behind a quiet one that cannot start yet: %q", q.Why(boreas.ID))
	}
	q.Release(athena.ID)
	q.Release(eos.ID)
	if got, _ := q.Ticket(probe.ID); got.State != Queued {
		t.Fatal("the quiet run started while a light run held a slot")
	}
	q.Release(boreas.ID)
	if got, _ := q.Ticket(probe.ID); got.State != Granted {
		t.Fatalf("the quiet run did not start once every run had ended: %q", q.Why(probe.ID))
	}
	lead, _ := q.Ask(Request{Agent: "Zeus", Class: Heavy, Lead: true}, nil)
	if lead.State != Queued || !strings.Contains(q.Why(lead.ID), "Artemis's quiet run for #104 holds the machine") {
		t.Fatalf("the lead's run beside a quiet one: %s %q", lead.State, q.Why(lead.ID))
	}
	if iris := ask(q, "Iris", Light, &started); iris.State != Queued {
		t.Error("a light run started beside the quiet one")
	}
	if again, _ := q.Ask(Request{Agent: "Eos", Class: Quiet}, nil); again.State != Queued {
		t.Error("a second quiet run started beside the first")
	}
	q.Release(probe.ID)
	if got, _ := q.Ticket(lead.ID); got.State != Granted {
		t.Errorf("the lead's run did not start once the quiet one ended: %q", q.Why(lead.ID))
	}
	if strings.Join(started, " ") != "Athena Eos Boreas Artemis Gaia Iris" {
		t.Errorf("started %v", started)
	}

	q2, _, _ := newTestQueue(t)
	q2.SetUnclaimed(1)
	if p, why := q2.Ask(Request{Agent: "Artemis", Class: Quiet}, nil); p.State != Granted {
		t.Errorf("a build outside the queue held a quiet run back: %s %q", p.State, why)
	}
}

// A quiet run waits at most QuietWait for the machine to empty; then it is
// given up, saying what still ran, and the heavy runs behind it go on
// (Dionysus F17; TODO #112).
func TestAQuietRunThatCannotStartIsGivenUp(t *testing.T) {
	q, c, _ := newTestQueue(t)
	var started []string
	ask(q, "Athena", Heavy, &started)
	c.add(time.Second)
	probe, _ := q.Ask(Request{Agent: "Artemis", Class: Quiet, Item: "#104"}, nil)
	c.add(time.Second)
	gaia := ask(q, "Gaia", Heavy, &started)
	if gaia.State != Queued {
		t.Fatal("a heavy run passed a waiting quiet one")
	}
	c.add(q.Rules().QuietWait)
	var got []string
	events := q.Observe(c.sample(12000))
	for _, e := range events {
		got = append(got, e.Kind+" "+e.Ticket.Agent)
	}
	if strings.Join(got, ", ") != "expired Artemis, granted Gaia" {
		t.Fatalf("after %s: %v", q.Rules().QuietWait, got)
	}
	if !strings.Contains(events[0].Why, "still running 1 heavy") {
		t.Errorf("the given-up run's why: %q", events[0].Why)
	}
	if _, ok := q.Ticket(probe.ID); ok {
		t.Error("the given-up quiet run is still in the queue")
	}
}

// A quiet run that has waited QuietPass is next: the light runs asked after
// it no longer start before it, or a stream of them keeps the machine from
// ever emptying for it (Hestia's slot_545 waited 5+ min at 20:05 until the
// lead held the queue; TODO #710). A short run still passes: it takes no
// place, so it never held one back. The room is told once.
func TestAQuietRunThatWaitedAMinuteIsNext(t *testing.T) {
	q, c, _ := newTestQueue(t)
	var started []string
	eos := ask(q, "Eos", Light, &started)
	c.add(time.Second)
	probe, _ := q.Ask(Request{Agent: "Hestia", Class: Quiet, Item: "#626"}, func(t Ticket) { started = append(started, t.Agent) })
	c.add(time.Second)
	boreas := ask(q, "Boreas", Light, &started)
	if boreas.State != Granted {
		t.Fatalf("a light run waited behind a quiet one in its first minute: %q", q.Why(boreas.ID))
	}
	c.add(q.Rules().QuietPass)
	events := q.Observe(c.sample(12000))
	if len(events) != 1 || events[0].Kind != "next" || events[0].Ticket.ID != probe.ID || events[0].Why != "still running 2 light" {
		t.Fatalf("after %s: %+v", q.Rules().QuietPass, events)
	}
	if why := q.Why(probe.ID); !strings.Contains(why, "still running 2 light; it is next") {
		t.Errorf("the next quiet run's why: %q", why)
	}
	iris := ask(q, "Iris", Light, &started)
	if iris.State != Queued || !strings.Contains(q.Why(iris.ID), "Hestia's quiet run for #626 is next: it has waited 1m1s") {
		t.Fatalf("a light run asked after the next quiet one: %s %q", iris.State, q.Why(iris.ID))
	}
	if e := q.Expect(iris.ID); e != "no estimate yet" {
		t.Errorf("behind the next quiet run: %q", e)
	}
	vet := Request{Agent: "Nike", Class: Light, Command: "go vet ./..."}
	q.Learn(vet, 100*MB, true)
	q.Ran(vet, 5*time.Second)
	nike, _ := q.Ask(vet, func(t Ticket) { started = append(started, t.Agent) })
	if nike.State != Granted {
		t.Errorf("a short run waited behind the next quiet run: %q", q.Why(nike.ID))
	}
	if again := q.Observe(c.sample(12000)); len(again) != 0 {
		t.Errorf("the room was told again: %+v", again)
	}
	q.Release(nike.ID)
	q.Release(eos.ID)
	q.Release(boreas.ID)
	if got, _ := q.Ticket(probe.ID); got.State != Granted {
		t.Fatalf("the quiet run did not start once the runs going had ended: %q", q.Why(probe.ID))
	}
	if got, _ := q.Ticket(iris.ID); got.State != Queued {
		t.Fatal("a light run started beside the quiet one")
	}
	q.Release(probe.ID)
	if got, _ := q.Ticket(iris.ID); got.State != Granted {
		t.Errorf("the light run did not start once the quiet one ended: %q", q.Why(iris.ID))
	}
	if strings.Join(started, " ") != "Eos Boreas Nike Hestia Iris" {
		t.Errorf("started %v", started)
	}

	q2, c2, _ := newTestQueue(t)
	rules := q2.Rules()
	if rules.QuietPass != time.Minute {
		t.Fatalf("default QuietPass %s", rules.QuietPass)
	}
	rules.QuietPass = 0
	q3 := NewQueue(rules, c2.now)
	q3.Observe(c2.sample(12000))
	ask(q3, "Eos", Light, &started)
	q3.Ask(Request{Agent: "Hestia", Class: Quiet}, nil)
	c2.add(time.Hour)
	if late := ask(q3, "Iris", Light, &started); late.State != Granted {
		t.Errorf("QuietPass 0: a light run waited behind a quiet one: %q", q3.Why(late.ID))
	}
}

// The low period ends only once free memory is well back, not on one sample
// just over the line: the 12:16 incident's samples (8 s apart, 0.2-1.1 GB
// free, commit 96-99% for two minutes) stopped nothing, as 1011 and 1093 MB
// started the minute over (Circe; TODO #110). A commit charge of 95% or more
// counts as low whatever is free.
func TestLowMemoryEndsOnlyOnceFreeIsWellBack(t *testing.T) {
	q, c, _ := newTestQueue(t)
	free := []uint64{5999, 2560, 2846, 1384, 476, 422, 241, 1011, 514, 349, 903, 922, 508, 436, 388, 860, 1093, 7412}
	commit := []float64{71, 87, 86, 92, 97, 96, 96, 98, 96, 98, 98, 98, 97, 98, 99, 96, 91, 56}
	observe := func(freeMB uint64, commit float64) bool {
		c.add(8 * time.Second)
		s := c.sample(freeMB)
		s.Commit = commit
		for _, e := range q.Observe(s) {
			if e.Kind == "low" {
				return true
			}
		}
		return false
	}
	var fired []int
	for i := range free {
		if observe(free[i], commit[i]) {
			fired = append(fired, i)
		}
	}
	if len(fired) != 1 || fired[0] != 12 {
		t.Fatalf("the incident's samples stopped a job at %v; want once, 64 s after the first under 1000 MB (sample 12)", fired)
	}

	for i := 0; i < 5; i++ {
		observe(4000, 97)
	}
	if observe(2500, 50) {
		t.Fatal("a sample well back fired")
	}
	for i := 0; i < 8; i++ { // 0 to 56 s
		if observe(4000, 97) {
			t.Fatalf("the period did not start over at 2500 MB free and 50%% commit (sample %d)", i)
		}
	}
	if !observe(4000, 97) {
		t.Error("a minute at 97% commit stopped nothing")
	}
}
