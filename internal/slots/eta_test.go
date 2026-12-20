package slots

import (
	"path/filepath"
	"testing"
	"time"
)

// etaQueue is the default rules with no grant gap and 15000 MB free.
func etaQueue(t *testing.T) (*Queue, *clock) {
	t.Helper()
	c := &clock{t: time.Date(2026, 12, 8, 21, 0, 0, 0, time.UTC)}
	rules := DefaultRules()
	rules.OwnHeavyLeft = 0 // the cases were written for one margin (TODO #939)
	rules.GrantGap = 0
	q := NewQueue(rules, c.now)
	q.Observe(c.sample(15000))
	return q, c
}

func run(agent, command string, class Class) Request {
	return Request{Agent: agent, Class: class, Item: "#202", Worktree: "neiro-wt/" + agent, Command: command}
}

// A queued slot says when it is expected to start, so its agent takes a side
// item that fits: the runs going end at their learned run times (the median
// of the last three that ended with exit 0), and the runs ahead of it in its
// class take theirs (Zeus #4812, TODO #202).
func TestAQueuedHeavySlotSaysWhenItIsExpected(t *testing.T) {
	q, c := etaQueue(t)
	gate, build, lint := run("Zeus", "cargo nextest run --workspace", Heavy), run("Eos", "cargo build --release -p neiro-app", Heavy), run("Gaia", "cargo clippy --workspace", Heavy)
	for _, took := range []time.Duration{9 * time.Minute, 30 * time.Minute, 10 * time.Minute} {
		q.Ran(gate, took)
	}
	q.Ran(build, 5*time.Minute)
	lint.Worktree = "sayumi-wt/Gaia" // another -wt folder: no estimate for the others (TODO #768)
	q.Learn(lint, 5000*MB, true)     // not small: it waits its turn
	q.Ran(lint, 3*time.Minute)
	if took, ok := q.Took(gate); !ok || took != 10*time.Minute {
		t.Fatalf("the gate's learned time: %s %v; want the median, 10 min", took, ok)
	}
	big, _ := q.Ask(gate, nil)
	if big.State != Granted {
		t.Fatalf("the gate: %+v", big)
	}
	c.add(4 * time.Minute)
	next, _ := q.Ask(build, nil)
	last, _ := q.Ask(lint, nil)
	// The 3 min lint, asked after the 5 min build, goes first: shortest
	// predicted first (TODO #894).
	if got := q.Expect(last.ID); got != "expected in about 6 min" {
		t.Errorf("the lint, next: %q; want the gate's 6 min left", got)
	}
	if got := q.Expect(next.ID); got != "expected in about 9 min" {
		t.Errorf("the build after it: %q; want 6 + 3 min", got)
	}
	c.add(20 * time.Minute)
	if got := q.Expect(last.ID); got != "expected in about 1 min" {
		t.Errorf("past the gate's learned time: %q; want any moment, said as 1 min", got)
	}
	if got := q.Expect(next.ID); got != "expected in about 4 min" {
		t.Errorf("the build past the gate's time: %q; want 1 + 3 min", got)
	}
	if got := q.Expect(big.ID); got != "" {
		t.Errorf("a granted run expects: %q", got)
	}
}

// Without a learned time for a run it waits for there is no estimate; with
// a slot free it waits for the machine, which its why says (TODO #202).
func TestAQueuedSlotWithoutLearnedTimesHasNoEstimate(t *testing.T) {
	q, c := etaQueue(t)
	q.Ask(run("Zeus", "cargo nextest run --workspace", Heavy), nil)
	known := run("Eos", "cargo build --release -p neiro-app", Heavy)
	q.Ran(known, 5*time.Minute)
	waits, _ := q.Ask(known, nil)
	if got := q.Expect(waits.ID); got != "no estimate yet" {
		t.Errorf("behind a run with no learned time: %q", got)
	}
	light := run("Athena", "go test ./...", Light)
	q.Observe(c.sample(1000))
	held, why := q.Ask(light, nil)
	if held.State != Queued || q.Expect(held.ID) != "" {
		t.Errorf("a light run held by memory with a slot free: %s %q, expects %q", held.State, why, q.Expect(held.ID))
	}
}

// Three light slots: the next one starts when the first of the three runs
// going ends, the one after it when the next slot frees.
func TestAQueuedLightSlotWaitsForTheFirstFreeSlot(t *testing.T) {
	q, c := etaQueue(t)
	q.rules.MaxLight = 3 // three places, not more as memory allows (TODO #231)
	for i, took := range []time.Duration{2 * time.Minute, 5 * time.Minute, 8 * time.Minute} {
		r := run([]string{"Athena", "Boreas", "Circe"}[i], "go test ./internal/"+[]string{"a", "b", "c"}[i], Light)
		q.Ran(r, took)
		if g, _ := q.Ask(r, nil); g.State != Granted {
			t.Fatalf("light run %d: %+v", i, g)
		}
	}
	a, b := run("Demeter", "go test ./internal/d", Light), run("Eos", "go test ./internal/e", Light)
	q.Ran(a, 4*time.Minute)
	q.Ran(b, time.Minute)
	first, _ := q.Ask(a, nil)
	second, _ := q.Ask(b, nil)
	if got := q.Expect(first.ID); got != "expected in about 2 min" {
		t.Errorf("the first light run waiting: %q", got)
	}
	if got := q.Expect(second.ID); got != "expected in about 5 min" {
		t.Errorf("the second: %q; want the 5 min slot, before 2 + 4", got)
	}
	_ = c
}

// For an agent's heavy run a seed going counts nothing: it yields to the
// ask; and a small heavy run that may go beside the big one waits for
// memory, not for the slot (Dionysus on ebc8042, TODO #202).
func TestTheExpectedStartSkipsAYieldingSeedAndARunBeside(t *testing.T) {
	q, _ := etaQueue(t)
	seed := Request{Agent: "server:seed", Class: Heavy, Worktree: "neiro-wt/seed", Command: "cargo build --release -p neiro-app", Seed: true}
	q.Ran(seed, 30*time.Minute)
	if g, _ := q.Ask(seed, nil); g.State != Granted {
		t.Fatalf("the seed: %+v", g)
	}
	agent := run("Athena", "cargo nextest run --workspace", Heavy)
	q.Ran(agent, 10*time.Minute)
	waits, _ := q.Ask(agent, nil)
	if got := q.Expect(waits.ID); got != "" {
		t.Errorf("an agent's run behind a seed that yields to it: %q", got)
	}

	q2, c := etaQueue(t)
	big := run("Zeus", "cargo nextest run --workspace", Heavy)
	small := run("Eos", "cargo clippy --workspace", Heavy)
	q2.Ran(big, 10*time.Minute)
	q2.Learn(big, 7000*MB, true)
	q2.Learn(small, 2500*MB, true)
	q2.Ask(big, nil)
	q2.Observe(c.sample(6000)) // the big one may still take 7000
	beside, why := q2.Ask(small, nil)
	if beside.State != Queued || q2.Expect(beside.ID) != "" {
		t.Errorf("a small one waiting to go beside: %s %q, expects %q", beside.State, why, q2.Expect(beside.ID))
	}
}

// The learned times are kept with the peaks across restarts.
func TestTheLearnedTimesAreKeptWithThePeaks(t *testing.T) {
	file := filepath.Join(t.TempDir(), "slot-peaks.json")
	q, _ := etaQueue(t)
	if err := q.KeepPeaks(file, nil); err != nil {
		t.Fatal(err)
	}
	gate := run("Zeus", "cargo nextest run --workspace", Heavy)
	q.Ran(gate, 7*time.Minute)
	q.Learn(gate, 3000*MB, true)
	again, _ := etaQueue(t)
	if err := again.KeepPeaks(file, nil); err != nil {
		t.Fatal(err)
	}
	if took, ok := again.Took(gate); !ok || took != 7*time.Minute {
		t.Errorf("after a restart: %s %v; want 7 min", took, ok)
	}
	if peak, ok := again.Peak(gate); !ok || peak != 3000*MB {
		t.Errorf("the peak after a restart: %d MB %v", peak/MB, ok)
	}
}
