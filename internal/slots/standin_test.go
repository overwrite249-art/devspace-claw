package slots

import (
	"strings"
	"testing"
	"time"
)

// Hermes #29872 (TODO #965): a running chain whose test kind has no runs
// anywhere (a chain's peak goes to its build) has no count of its own, and
// held the third heavy place for its whole run. Declared, it counts at its
// declaration and its kinds' runs; undeclared it still holds the third.
func TestADeclaredFirstRunNoLongerHoldsTheThird(t *testing.T) {
	for _, declared := range []bool{false, true} {
		q, c := warmQueue(t, 14000)
		learnWarm(q, 4000, "a")
		learnWarm(q, 900, "c")
		chain := Request{Agent: "Hestia", Class: Heavy, Item: "#951", Worktree: "kiri-wt/hestia-colour",
			Command: "./build.cmd release && build/release/bin/kiri-tests-ui.exe --cpu=scalar"}
		if declared {
			chain.Declared = &Declared{Path: "kiri/.mcp/slots.toml", Cold: 3000 * MB, Warm: 1000 * MB}
		}
		if a, _ := q.Ask(warmBuild("a"), nil); a.State != Granted {
			t.Fatalf("the first: %s", a.State)
		}
		if b, why := q.Ask(chain, nil); b.State != Granted {
			t.Fatalf("the chain beside: %s %q", b.State, why)
		}
		c.add(46 * time.Second)
		q.Observe(idle(c.t, 7800))
		third, why := q.Ask(warmBuild("c"), nil)
		blocked := third.State == Queued && strings.Contains(why, "has no learned peak yet")
		if declared == blocked {
			t.Errorf("declared %v: the third %s %q", declared, third.State, why)
		}
		if declared {
			// The same chain declared where no kind of it has runs yet: none.
			bare := NewQueue(DefaultRules(), nil)
			bare.mu.Lock()
			if _, ok := bare.standInLocked(&Ticket{Request: chain}); ok {
				t.Error("a stand-in from the declaration alone")
			}
			bare.mu.Unlock()
			q.mu.Lock()
			peak, ok := q.standInLocked(q.tickets[2])
			q.mu.Unlock()
			if !ok || peak != 4000*MB {
				t.Errorf("the chain's stand-in: %d MB %v, want its build's folder runs (4000) over its 3000 declared", peak/MB, ok)
			}
		}
	}
}
