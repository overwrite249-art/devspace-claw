package slots

import (
	"strings"
	"testing"
	"time"
)

// lightQueue is a queue under the default rules, no grant gap, freeMB free.
func lightQueue(freeMB uint64) (*Queue, *clock) {
	c := &clock{t: time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)}
	rules := DefaultRules()
	rules.GrantGap = 0
	q := NewQueue(rules, c.now)
	q.Observe(c.sample(freeMB))
	return q, c
}

func askLight(q *Queue, agent, command string) Ticket {
	t, _ := q.Ask(Request{Agent: agent, Class: Light, Worktree: "sayumi-wt/" + agent, Command: command}, nil)
	return t
}

// Three light runs go on memory's LightFree alone; a fourth, up to six,
// when it at its learned peak and the running ones at theirs (2000 MB for
// one with none) leave LightFree free: three Sayumi builds held the slots
// while half the memory sat idle (TODO #231).
func TestLightRunsPastThreeNeedRoomForTheirPeaks(t *testing.T) {
	q, c := lightQueue(12000)
	var running []Ticket
	for _, who := range []string{"Athena", "Boreas", "Circe"} {
		g := askLight(q, who, "cargo build --release -p "+who)
		if g.State != Granted {
			t.Fatalf("light run %d: %s", len(running)+1, g.State)
		}
		running = append(running, g)
		q.Measure(g.ID, 1000*MB) // no learned peak: 2000 MB, 1000 still to come
	}
	q.Learn(Request{Class: Light, Worktree: "sayumi-wt/x", Command: "cargo test --release -p sayumi"}, 2500*MB, true)
	q.Observe(c.sample(8000))
	fourth, why := q.Ask(Request{Agent: "Demeter", Class: Light, Worktree: "sayumi-wt/d", Command: "cargo test --release -p sayumi"}, nil)
	if fourth.State != Queued || !strings.Contains(why, "one more would take 5500 MB at the peaks (2500 of it its own), leaving under 3000 of 8000 MB free") {
		t.Fatalf("a fourth light run with 8000 MB free: %s %q", fourth.State, why)
	}
	c.add(2 * time.Minute)
	if events := q.Observe(c.sample(9000)); len(events) != 1 || events[0].Ticket.ID != fourth.ID {
		t.Fatalf("with 9000 MB free the fourth fits (8500 MB): %+v", events)
	}
	if got, _ := q.Ticket(fourth.ID); got.Waited() != 2*time.Minute {
		t.Errorf("it waited %s, want 2m0s", got.Waited())
	}
	q.Observe(c.sample(60000))
	for _, who := range []string{"Eos", "Gaia"} {
		if g := askLight(q, who, "cargo check -p "+who); g.State != Granted {
			t.Fatalf("%s's light run with room: %s", who, g.State)
		}
	}
	if seventh, why := q.Ask(Request{Agent: "Hera", Class: Light}, nil); seventh.State != Queued || !strings.Contains(why, "6 light runs hold the slots") {
		t.Errorf("a seventh light run: %s %q", seventh.State, why)
	}
}

// A short light run (learned under 30 s and 500 MB: go vet, gofmt) takes no
// light place and passes the light runs waiting (TODO #231).
func TestAShortRunPassesTheLightPlaces(t *testing.T) {
	q, _ := lightQueue(4000)
	for _, who := range []string{"Athena", "Boreas", "Circe"} {
		askLight(q, who, "cargo build --release -p "+who)
	}
	long := askLight(q, "Demeter", "cargo test --release -p sayumi")
	if long.State != Queued {
		t.Fatalf("a fourth light run with 4000 MB free: %s", long.State)
	}
	vet := Request{Agent: "Hermes", Class: Light, Worktree: "devspace-wt/a", Command: "go vet ./internal/slots"}
	if first, _ := q.Ask(vet, nil); first.State != Queued || first.Short {
		t.Fatalf("a run with nothing learned is no short one: %s short %v", first.State, first.Short)
	} else {
		q.Release(first.ID)
	}
	q.Learn(vet, 200*MB, true)
	q.Ran(vet, 4*time.Second)
	short, why := q.Ask(vet, nil)
	if short.State != Granted || !short.Short {
		t.Fatalf("a short run behind three light ones and a waiting one: %s short %v %q", short.State, short.Short, why)
	}
	if _, light := q.countsLocked(); light != 3 {
		t.Errorf("the short run took a light place: %d light", light)
	}
	if got, _ := q.Ticket(long.ID); got.State != Queued {
		t.Error("the long run waiting was granted by the short one's grant")
	}
	q.Ran(vet, 2*time.Minute)
	q.Ran(vet, 2*time.Minute)
	if again, _ := q.Ask(vet, nil); again.State != Queued {
		t.Error("a run whose last runs took 2 min is still short")
	}
}

// Past three light runs the queue also waits while the recent CPU (the mean
// of the last four samples) is 85% or more: memory had room while every
// core was busy (Iris, Zeus on TODO #250). One busy sample holds nothing.
func TestLightRunsPastThreeWaitWhileTheCPUIsBusy(t *testing.T) {
	q, c := lightQueue(30000)
	cpu := func(percent float64) []Event {
		s := c.sample(30000)
		s.CPU = percent
		c.add(8 * time.Second)
		return q.Observe(s)
	}
	for _, p := range []float64{40, 40, 40, 100} {
		cpu(p)
	}
	for _, who := range []string{"Athena", "Boreas", "Circe"} {
		askLight(q, who, "cargo build --release -p "+who)
	}
	if fourth := askLight(q, "Demeter", "cargo build -p d"); fourth.State != Granted {
		t.Fatalf("a fourth light run after one busy sample (mean 55%%): %s", fourth.State)
	}
	for range 4 {
		cpu(95)
	}
	fifth, why := q.Ask(Request{Agent: "Eos", Class: Light, Worktree: "sayumi-wt/e", Command: "cargo build -p e"}, nil)
	if fifth.State != Queued || !strings.Contains(why, "the CPU is busy (95% over the last samples, 85% or more holds them)") {
		t.Fatalf("a fifth light run at 95%% CPU: %s %q", fifth.State, why)
	}
	if events := cpu(40); len(events) != 1 || events[0].Ticket.ID != fifth.ID {
		t.Errorf("at a mean of 81%% it should start: %+v", events)
	}
}

// A running heavy run with no learned peak counts at 8000 MB for a light
// run past three, rather than holding them all (Zeus on TODO #250).
func TestAnUnknownHeavyRunCountsAtEightGigabytes(t *testing.T) {
	q, c := lightQueue(20000)
	heavy, _ := q.Ask(Request{Agent: "Nike", Class: Heavy, Worktree: "neiro-wt/n", Command: "bash scripts/check.sh"}, nil)
	if heavy.State != Granted {
		t.Fatalf("the heavy run: %s", heavy.State)
	}
	q.Measure(heavy.ID, 2000*MB)
	for _, who := range []string{"Athena", "Boreas", "Circe", "Demeter"} {
		q.Learn(Request{Class: Light, Worktree: "sayumi-wt/x", Command: "cargo check -p " + who}, 1000*MB, true)
	}
	for _, who := range []string{"Athena", "Boreas", "Circe"} {
		g := askLight(q, who, "cargo check -p "+who)
		q.Measure(g.ID, 1000*MB)
	}
	q.Observe(c.sample(9500))
	fourth, why := q.Ask(Request{Agent: "Demeter", Class: Light, Worktree: "sayumi-wt/d", Command: "cargo check -p Demeter"}, nil)
	if fourth.State != Queued || !strings.Contains(why, "one more would take 7000 MB at the peaks (1000 of it its own)") {
		t.Fatalf("a fourth light run beside an unknown heavy one, 9500 MB free: %s %q", fourth.State, why)
	}
	if events := q.Observe(c.sample(10500)); len(events) != 1 || events[0].Ticket.ID != fourth.ID {
		t.Errorf("with 10500 MB free it fits (10000 MB): %+v", events)
	}
}
