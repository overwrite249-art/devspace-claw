package slots

import (
	"strings"
	"testing"
)

func testsChain(wt string) Request {
	return Request{Agent: "Hestia", Class: Heavy, Item: "#951", Worktree: "kiri-wt/" + wt,
		Command: "./build.cmd release && build/release/bin/kiri-tests-ui.exe --cpu=scalar"}
}

// Hestia #29913 (TODO #966): a build+tests chain has no count for the
// second place either, its test kind never getting runs. Declared, with its
// build kind learned, it counts at the most of the two (and keeps the 3000
// margin); undeclared, or with no kind learned, it has none as before.
func TestABuildAndTestsChainCountsAtItsStandIn(t *testing.T) {
	q, _ := warmQueue(t, 9000)
	learnWarm(q, 4000, "a")
	chain := testsChain("new")
	if _, _, src := q.besideWhyLocked(chain, true); src != besideNone {
		t.Fatalf("undeclared: %v, want none", src)
	}
	chain.Declared = &Declared{Path: "kiri/.mcp/slots.toml", Cold: 3000 * MB}
	peak, how, src := q.besideWhyLocked(chain, true)
	if src != besideDeclared || peak != 4000*MB || !strings.Contains(how, "declaration") {
		t.Fatalf("declared: %d MB %q %v, want 4000 by its build's folder runs", peak/MB, how, src)
	}
	if _, _, src := q.besideWhyLocked(chain, false); src != besideNone {
		t.Errorf("own runs only (the small rule): %v, want none", src)
	}
	bare := NewQueue(DefaultRules(), nil)
	if _, _, src := bare.besideWhyLocked(chain, true); src != besideNone {
		t.Errorf("declared, no kind learned anywhere: %v, want none", src)
	}
	// Beside a run of 4000 with 9000 free: 4000 + 0 + 3000 fits; the reason
	// names the stand-in when it doesn't.
	if a, _ := q.Ask(warmBuild("a"), nil); a.State != Granted {
		t.Fatalf("the first: %s", a.State)
	}
	q.Observe(idle(q.now(), 6500))
	got, why := q.Ask(chain, nil)
	if got.State != Queued || !strings.Contains(why, "estimated from its kinds' runs and its declaration") || !strings.Contains(why, "leaving under 3000") {
		t.Errorf("beside with 6500 free: %s %q", got.State, why)
	}
}
