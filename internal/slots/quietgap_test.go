package slots

import (
	"strings"
	"testing"
	"time"
)

// shortVet is a go vet the queue has learned as short: under ShortRun and
// ShortPeak, so it takes no light place (TODO #231).
func shortVet(q *Queue) Request {
	r := Request{Agent: "Hermes", Class: Light, Worktree: "devspace-wt/hermes", Command: "go vet ./internal/slots"}
	q.Learn(r, 100*MB, true)
	q.Ran(r, 5*time.Second)
	return r
}

// A short run takes no place, but it runs: a quiet run, a timing probe, waits
// for it to end like any other (Apollo N1 on #710, TODO #730).
func TestAQuietRunWaitsForARunningShortRun(t *testing.T) {
	q, _, _ := newTestQueue(t)
	short, _ := q.Ask(shortVet(q), nil)
	if short.State != Granted || !short.Short {
		t.Fatalf("the short run: %s short %v", short.State, short.Short)
	}
	probe, why := q.Ask(Request{Agent: "Hestia", Class: Quiet, Item: "#626"}, nil)
	if probe.State != Queued || !strings.Contains(why, "still running 1 short") {
		t.Fatalf("a quiet run beside a short one: %s %q", probe.State, why)
	}
	if running, _ := q.Held(); running != 1 {
		t.Errorf("Held counts %d running, the short run not among them", running)
	}
	q.Release(short.ID)
	if got, _ := q.Ticket(probe.ID); got.State != Granted {
		t.Errorf("the quiet run did not start once the short one ended: %q", q.Why(probe.ID))
	}
}

// A quiet run that is next still lets short runs pass while longer runs go,
// but once only short ones run, no new one starts before it: a stream of
// them would keep it waiting (TODO #730).
func TestANextQuietRunStartsNoNewShortRunOnceOnlyShortOnesRun(t *testing.T) {
	q, c, _ := newTestQueue(t)
	vet := shortVet(q)
	first, _ := q.Ask(vet, nil)
	probe, _ := q.Ask(Request{Agent: "Hestia", Class: Quiet, Item: "#626"}, nil)
	c.add(q.Rules().QuietPass)
	if events := q.Observe(c.sample(12000)); len(events) != 1 || events[0].Kind != "next" || events[0].Why != "still running 1 short" {
		t.Fatalf("after %s: %+v", q.Rules().QuietPass, events)
	}
	second, _ := q.Ask(vet, nil)
	if second.State != Queued {
		t.Fatal("a new short run started while the next quiet run waited for short ones only")
	}
	q.Release(first.ID)
	if got, _ := q.Ticket(probe.ID); got.State != Granted {
		t.Fatalf("the quiet run did not start once the short run ended: %q", q.Why(probe.ID))
	}
	if got, _ := q.Ticket(second.ID); got.State != Queued {
		t.Fatal("a short run started beside the quiet one")
	}
	q.Release(probe.ID)
	if got, _ := q.Ticket(second.ID); got.State != Granted {
		t.Errorf("the short run did not start once the quiet one ended: %q", q.Why(second.ID))
	}
}

// The agents' quiet runs go one at a time, and the next may be asked
// QuietGap after the last one ended; the lead's any time, uncounted (Apollo
// N2 on #710: with an hour per agent a dozen agents kept the machine quiet
// much of the hour; TODO #730).
func TestTheAgentsQuietRunsGoOneAtATimeAndTenMinutesApart(t *testing.T) {
	q, c, _ := newTestQueue(t)
	if q.Rules().QuietGap != 10*time.Minute {
		t.Fatalf("default QuietGap %s", q.Rules().QuietGap)
	}
	if why := q.TakeQuietTurn("Artemis", false); why != "" {
		t.Fatalf("the first quiet ask: %q", why)
	}
	artemis, _ := q.Ask(Request{Agent: "Artemis", Class: Quiet, Item: "#1"}, nil)
	if artemis.State != Granted {
		t.Fatalf("Artemis's quiet run on an empty machine: %s", artemis.State)
	}
	if why := q.TakeQuietTurn("Eos", false); !strings.Contains(why, "Artemis's quiet run for #1 runs: the agents' quiet runs go one at a time, the next 10m0s after it ends") {
		t.Errorf("another agent's quiet ask while one runs: %q", why)
	}
	if why := q.TakeQuietTurn("Zeus", true); why != "" {
		t.Errorf("the lead's quiet ask: %q", why)
	}
	lead, _ := q.Ask(Request{Agent: "Zeus", Class: Quiet, ByLead: true}, nil)
	c.add(4 * time.Minute)
	q.Release(artemis.ID) // 10:04
	if got, _ := q.Ticket(lead.ID); got.State != Granted {
		t.Fatalf("the lead's quiet run after Artemis's: %q", q.Why(lead.ID))
	}
	if at := q.NextQuietAt(); !at.Equal(c.now().Add(10 * time.Minute)) {
		t.Errorf("the next agent's quiet run may be asked at %s", at)
	}
	if why := q.TakeQuietTurn("Eos", false); !strings.Contains(why, "Artemis's ended at 10:04, the next may be asked at 10:14 (the lead's any time)") {
		t.Errorf("an agent's quiet ask 0 min after the last one ended: %q", why)
	}
	c.add(time.Minute)
	q.Release(lead.ID) // the lead's end does not move the gap
	c.add(9 * time.Minute)
	if !q.NextQuietAt().IsZero() {
		t.Errorf("at 10:14 the gap still runs: %s", q.NextQuietAt())
	}
	// One that only waited and was taken back never held the machine: no gap after it.
	var started []string
	ask(q, "Athena", Heavy, &started)
	if why := q.TakeQuietTurn("Eos", false); why != "" {
		t.Fatalf("an agent's quiet ask 10 min after the last one ended: %q", why)
	}
	eos, _ := q.Ask(Request{Agent: "Eos", Class: Quiet}, nil)
	if eos.State != Queued {
		t.Fatalf("Eos's quiet run beside a heavy one: %s", eos.State)
	}
	q.Cancel(eos.ID)
	if !q.NextQuietAt().IsZero() {
		t.Errorf("a cancelled quiet run started the gap: %s", q.NextQuietAt())
	}

	rules := q.Rules()
	rules.QuietGap = 0
	off := NewQueue(rules, c.now)
	off.Ask(Request{Agent: "Artemis", Class: Quiet}, nil)
	if why := off.TakeQuietTurn("Eos", false); why != "" {
		t.Errorf("QuietGap 0 holds no agent back: %q", why)
	}
}

func TestRunningSaysWhatRuns(t *testing.T) {
	for _, c := range []struct {
		heavy, light, short int
		want                string
	}{
		{1, 0, 0, "1 heavy"}, {0, 2, 0, "2 light"}, {1, 1, 0, "1 heavy and 1 light"},
		{0, 2, 1, "2 light and 1 short"}, {1, 1, 1, "1 heavy, 1 light and 1 short"}, {0, 0, 0, "nothing"},
	} {
		if got := running(c.heavy, c.light, c.short); got != c.want {
			t.Errorf("running(%d, %d, %d) = %q, want %q", c.heavy, c.light, c.short, got, c.want)
		}
	}
}
