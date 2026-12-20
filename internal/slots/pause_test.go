package slots

import (
	"strings"
	"testing"
	"time"
)

// A paused queue starts only what the pause lets through: quiet runs, the
// lead's, and the agents, items and runs it names; light runs wait too, told
// how to pass; resume starts the rest in their order (Mike #43424, TODO #1308).
func TestAPausedQueueStartsOnlyTheRunsItLetsThrough(t *testing.T) {
	q, _ := etaQueue(t)
	var started []string
	note := func(t Ticket) { started = append(started, t.Agent+" "+t.Item) }
	p, err := ParsePass("demeter, #1297")
	if err != nil {
		t.Fatal(err)
	}
	q.Pause("Zeus", p, time.Time{})
	eos, why := q.Ask(Request{Agent: "Eos", Class: Light, Item: "#5", Command: "go test ./..."}, note)
	if eos.State != Queued || !strings.Contains(why, "paused by Zeus: it lets through quiet runs, the lead's, demeter and #1297") || !strings.Contains(why, "ask Zeus to let it through") {
		t.Fatalf("a light run while paused: %s %q", eos.State, why)
	}
	gaia, _ := q.Ask(Request{Agent: "Gaia", Class: Heavy, Item: "#6", Command: "zig build check"}, note)
	if gaia.State != Queued {
		t.Fatalf("a heavy run while paused: %s", gaia.State)
	}
	dem, why := q.Ask(Request{Agent: "Demeter", Class: Light, Item: "#1197", Command: "zig build timings"}, note)
	if dem.State != Granted {
		t.Fatalf("the agent it names (another case) waits: %s %q", dem.State, why)
	}
	apo, why := q.Ask(Request{Agent: "Apollo", Class: Light, Item: "#1297", Command: "zig build test-num"}, note)
	if apo.State != Granted {
		t.Fatalf("the item it names waits: %s %q", apo.State, why)
	}
	lead, why := q.Ask(Request{Agent: "Zeus", Class: Light, ByLead: true, Command: "git status"}, note)
	if lead.State != Granted {
		t.Fatalf("the lead's run waits: %s %q", lead.State, why)
	}
	if st := q.Paused(); !st.On || st.By != "Zeus" || st.HeldBack != 2 {
		t.Errorf("paused = %+v; want on, by Zeus, 2 held back", st)
	}
	if q.Expect(gaia.ID) != "" {
		t.Errorf("a run the pause holds expects %q", q.Expect(gaia.ID))
	}
	// A second pause replaces the pass: Gaia's run by its slot id.
	p, _ = ParsePass("slot_" + itoa(gaia.ID))
	q.Pause("Zeus", p, time.Time{})
	if strings.Join(started, ", ") != "Demeter #1197, Apollo #1297, Zeus , Gaia #6" {
		t.Errorf("started %q; Gaia's waits: %s", started, q.Why(gaia.ID))
	}
	q.Resume()
	if st := q.Paused(); st.On {
		t.Error("still paused after Resume")
	}
	if got, _ := q.Ticket(eos.ID); got.State != Granted && strings.Contains(q.Why(eos.ID), "paused") {
		t.Errorf("after resume Eos's run still waits for the pause: %q", q.Why(eos.ID))
	}
}

func itoa(n int) string {
	var b []byte
	for {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
		if n == 0 {
			return string(b)
		}
	}
}

// A run let through passes the runs the pause holds back, but a hold for a
// restart still stops it, and says the hold.
func TestAHoldStopsWhatAPauseLetsThrough(t *testing.T) {
	q, _ := etaQueue(t)
	p, _ := ParsePass("Demeter")
	q.Pause("Zeus", p, time.Time{})
	q.Hold(true)
	dem, why := q.Ask(Request{Agent: "Demeter", Class: Light, Item: "#1", Command: "go vet ./..."}, nil)
	if dem.State != Queued || !strings.Contains(why, "held for a server restart") {
		t.Fatalf("held and paused: %s %q", dem.State, why)
	}
	q.Hold(false)
	if st := q.Paused(); !st.On {
		t.Error("the release ended the pause")
	}
}

// A quiet run asked while paused starts once the machine empties, and the
// wait before the pause does not count towards giving it up.
func TestAQuietRunStartsOnceAPausedMachineEmpties(t *testing.T) {
	q, c := etaQueue(t)
	var started []string
	note := func(t Ticket) { started = append(started, t.Agent) }
	gate, _ := q.Ask(Request{Agent: "Eos", Class: Heavy, Item: "#2", Command: "cargo build"}, note)
	quiet, _ := q.Ask(Request{Agent: "Hestia", Class: Quiet, Item: "#626", Command: "zig build bench"}, note)
	c.add(q.Rules().QuietWait - time.Minute)
	q.Pause("Zeus", Pass{}, time.Time{})
	c.add(2 * time.Minute)     // past QuietWait from its ask, not from the pause
	q.Observe(c.sample(15000)) // gives up the quiet runs past QuietWait
	if _, ok := q.Ticket(quiet.ID); !ok {
		t.Fatal("the quiet run was given up for the wait before the pause")
	}
	// nor at the resume: its wait counts from the pause (Iris n1)
	q.Resume()
	q.Observe(c.sample(15000))
	if _, ok := q.Ticket(quiet.ID); !ok {
		t.Fatal("the quiet run was given up at the resume")
	}
	q.Pause("Zeus", Pass{}, time.Time{})
	later, _ := q.Ask(Request{Agent: "Gaia", Class: Light, Item: "#3", Command: "go test"}, note)
	if later.State != Queued {
		t.Fatalf("a light run while paused: %s", later.State)
	}
	q.Release(gate.ID)
	if strings.Join(started, " ") != "Eos Hestia" {
		t.Errorf("started %v; want the quiet run once the machine is empty", started)
	}
}

// The pause ends by itself at its end.
func TestAPauseForMinutesEndsByItself(t *testing.T) {
	q, c := etaQueue(t)
	q.Pause("Zeus", Pass{}, c.now().Add(30*time.Minute))
	eos, _ := q.Ask(Request{Agent: "Eos", Class: Light, Item: "#5"}, nil)
	if q.ResumeIfDue() {
		t.Fatal("resumed before its time")
	}
	c.add(30 * time.Minute)
	if !q.ResumeIfDue() || q.Paused().On {
		t.Fatal("not resumed at its time")
	}
	if got, _ := q.Ticket(eos.ID); got.State != Granted {
		t.Errorf("the waiting run after the end: %s", got.State)
	}
}

// The pass is read once, when the pause is asked: a word of no known form
// is refused with the reason (Iris p3).
func TestAPassRefusesWordsOfNoKnownForm(t *testing.T) {
	p, err := ParsePass("Demeter #1297, 1300 slot_57 JOB_12 2h")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(p.Agents, ",") != "Demeter" || strings.Join(p.Items, ",") != "#1297,#1300" || strings.Join(p.Runs, ",") != "slot_57,job_12" || p.For != 2*time.Hour {
		t.Errorf("pass %+v", p)
	}
	for _, bad := range []string{"#12x", "slot_x", "job_", "a/b", "#", "0m", "25h", "off Demeter", "Demeter on"} {
		if _, err := ParsePass(bad); err == nil {
			t.Errorf("%q passed", bad)
		}
	}
	if s := (Pass{}).String(); s != "quiet runs and the lead's" {
		t.Errorf("empty pass says %q", s)
	}
}
