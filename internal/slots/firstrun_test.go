package slots

import "testing"

func tidyChain(wt string) Request {
	return Request{Agent: "Hestia", Class: Heavy, Item: "#969", Worktree: "kiri-wt/" + wt,
		Command:  "./build.cmd release && build/release/bin/kiri-tests-agent.exe && make tidy-changed && make format-check",
		Declared: &Declared{Path: "kiri/.mcp/slots.toml", Cold: 4300 * MB, Warm: 3500 * MB}}
}

// Hestia #30262 (TODO #971): a kind that only runs in chains (make
// tidy-changed, a test binary) never became the chain's heaviest, so never
// learned, and its declaration (4300 MB) counted though the chain peaked at
// 2.2 GB. A whole run's peak is now the first run of each kind with none.
func TestAChainsPeakIsTheFirstRunOfItsUnlearnedKinds(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	learnWarm(q, 1800, "a") // build.cmd release has runs in the folder
	r := tidyChain("hestia")
	if peak, _, src := q.besideWhyLocked(r, true); src != besideDeclared || peak != 4300*MB {
		t.Fatalf("before: %d MB %v, want the declaration's 4300", peak/MB, src)
	}
	q.Learn(r, 2200*MB, true)
	peak, how, src := q.besideWhyLocked(r, true)
	if src != besideWorktree || peak != 2200*MB {
		t.Errorf("after a whole run at 2200: %d MB (%s) %v, want 2200 by its own runs", peak/MB, how, src)
	}
	for _, kind := range []string{"kiri-tests-agent", "make tidy-changed"} {
		here, folder := kindKeys(r, kind)
		if runs := q.kindPeaks[here]; len(runs) != 1 || runs[0] != 2200*MB || len(q.kindPeaks[folder]) != 1 {
			t.Errorf("%s: here %v folder %v, want the chain's 2200 once", kind, runs, q.kindPeaks[folder])
		}
	}
	// A kind with runs keeps its own: build.cmd release learned 2200 here as
	// the heaviest, and its folder runs from "a" stay.
	_, folder := kindKeys(r, "build.cmd release")
	if runs := q.kindPeaks[folder]; len(runs) != 4 {
		t.Errorf("build.cmd release's folder runs: %v, want a's three and this one", runs)
	}
}

// A failed or held run's peak is only a floor: it seeds no other kind.
func TestAFailedChainSeedsNoKind(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	r := tidyChain("x")
	q.Learn(r, 300*MB, false)
	here, _ := kindKeys(r, "make tidy-changed")
	if runs := q.kindPeaks[here]; len(runs) != 0 {
		t.Errorf("a failed run seeded tidy: %v", runs)
	}
}
