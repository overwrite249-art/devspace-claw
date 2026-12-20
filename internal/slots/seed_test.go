package slots

import (
	"strings"
	"testing"
)

// A seed rebuild (a warm build folder) is last in the queue and never runs
// beside: Athena's heavy ask made the running seed yield, but the freed slot
// went to the other seed, queued before her, and she waited behind a seed
// (#4985, TODO #207).
func TestASeedIsLastInTheQueueAndNeverBeside(t *testing.T) {
	q, _, gate, _, _ := besideQueue(t)
	neiro := Request{Agent: "server:seed", Class: Heavy, Worktree: "neiro-wt/seed", Command: "cargo build --release -p neiro-app", Seed: true}
	sayumi := Request{Agent: "server:seed", Class: Heavy, Worktree: "sayumi-wt/seed", Command: "cargo clippy --workspace --release", Seed: true}
	q.Learn(sayumi, 2000*MB, true) // small, and still never beside
	seed, _ := q.Ask(neiro, nil)
	if seed.State != Granted {
		t.Fatalf("a seed with the machine free: %+v", seed)
	}
	other, _ := q.Ask(sayumi, nil)
	athena := gate
	athena.Agent = "Athena"
	asked, _ := q.Ask(athena, nil)
	if waiting := q.Tickets(); len(waiting) != 3 || waiting[1].ID != asked.ID || waiting[2].ID != other.ID {
		t.Errorf("the queue: %+v; want Athena's run ahead of the seed asked before it", waiting)
	}
	q.Release(seed.ID) // it yielded to her
	if got, _ := q.Ticket(asked.ID); got.State != Granted {
		t.Fatalf("Athena's run after the seed yielded: %+v (%q)", got, q.Why(asked.ID))
	}
	if got, _ := q.Ticket(other.ID); got.State != Queued || !strings.Contains(q.Why(other.ID), "1 heavy run holds the slot") {
		t.Errorf("the small seed ran beside her: %+v (%q)", got, q.Why(other.ID))
	}
}
