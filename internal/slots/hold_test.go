package slots

import (
	"strings"
	"testing"
)

// Before a restart the lead holds the queue: new runs queue, saying why, the
// ones running go on, and on release the queued ones start in their order
// (Mike #4984, TODO #206).
func TestAHeldQueueStartsNothingUntilReleased(t *testing.T) {
	q, _ := etaQueue(t)
	var started []string
	running, _ := q.Ask(run("Athena", "cargo build -p neiro-app", Heavy), nil)
	q.Hold(true)
	if n, held := q.Held(); !held || n != 1 {
		t.Errorf("held = %v with %d running; want held, 1 running", held, n)
	}
	light, why := q.Ask(run("Eos", "go test ./...", Light), func(t Ticket) { started = append(started, t.Agent) })
	if light.State != Queued || !strings.Contains(why, "held for a server restart") {
		t.Fatalf("a light run while held: %s %q", light.State, why)
	}
	if q.Expect(light.ID) != "" {
		t.Errorf("a held run expects %q", q.Expect(light.ID))
	}
	q.Release(running.ID) // the running one finishes
	heavy, why := q.Ask(run("Boreas", "cargo build --release -p sayumi", Heavy), func(t Ticket) { started = append(started, t.Agent) })
	if heavy.State != Queued || !strings.Contains(why, "held for a server restart") || len(started) != 0 {
		t.Fatalf("with nothing running, still held: %s %q, started %v", heavy.State, why, started)
	}
	q.Hold(false)
	if strings.Join(started, " ") != "Eos Boreas" {
		t.Errorf("started on release: %v; want both, in their order", started)
	}
	if _, held := q.Held(); held {
		t.Error("still held after the release")
	}
}
