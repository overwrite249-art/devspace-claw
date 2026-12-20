package slots

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// estimateQueue is secondQueue's: Zeus's 7000 MB Neiro gate holds the first
// heavy place at its learned peak.
func estimateQueue(t *testing.T, freeMB uint64) (*Queue, *clock) {
	t.Helper()
	q, c, _ := secondQueue(t, freeMB)
	return q, c
}

func infinity(agent, command string) Request {
	return Request{Agent: agent, Class: Heavy, Item: "#768", Worktree: "infinity-wt/" + agent, Command: command}
}

const zones = `cmd //c "build\\scratch-p21\\zones.cmd"`

// A new command line of a script with a learned peak counts at that peak,
// not at 8000 MB: Gaia's zones build (2800 MB) beside the 7000 MB gate with
// 9400 MB free (Mike #18029, TODO #768).
func TestAHeavyCommandIsEstimatedFromItsScriptsLearnedPeak(t *testing.T) {
	q, c := estimateQueue(t, 10999)
	q.Observe(c.sample(5000))
	q.Learn(infinity("Demeter", "./build/scratch-p21/zones.cmd > build/z.txt 2>&1"), 2800*MB, true)
	gaia := infinity("Gaia", "set -o pipefail; "+zones+" > build/zones-b2.txt 2>&1 && tail -5 build/zones-b2.txt")
	if _, ok := q.Peak(gaia); ok {
		t.Fatal("the test needs a command line with no learned peak of its own")
	}
	s, why := q.Ask(gaia, nil)
	if s.State != Queued || !strings.Contains(why, "a second would take 2800 MB more at the peaks (2800 of it its own, estimated from zones.cmd's last runs in infinity-wt (2800 MB)), leaving under 3000 of 5000 MB free") {
		t.Fatalf("5000 MB free: %s %q", s.State, why)
	}
	if events := q.Observe(c.sample(9400)); len(events) != 1 || events[0].Ticket.ID != s.ID {
		t.Errorf("2800 + 3000 of 9400 MB: %+v (%q)", events, q.Why(s.ID))
	}
}

// A script's peak in this -wt folder beats a bigger one in another; with
// none here, another folder's counts and the reason names it.
func TestAScriptEstimatePrefersItsOwnFolder(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	q.Learn(Request{Class: Heavy, Worktree: "solar-wt/a", Command: "bash scripts/build.sh -Preset release"}, 6000*MB, true)
	q.Learn(Request{Class: Heavy, Worktree: "neiro-wt/b", Command: "bash scripts/build.sh"}, 2500*MB, true)
	cases := []struct{ wt, want string }{
		{"neiro-wt/c", "build.sh's learned peak (2500 MB)"},
		{"lockstep-wt/d", "build.sh's learned peak in solar-wt (6000 MB)"},
	}
	for _, tc := range cases {
		r := Request{Class: Heavy, Worktree: tc.wt, Command: "bash scripts/build.sh -Preset release -Test"}
		_, how, ok := q.estimateLocked(r)
		if !ok || how != tc.want {
			t.Errorf("%s: %q %v; want %q", tc.wt, how, ok, tc.want)
		}
	}
}

// Every step counts: two scripts take the most of both; a step that runs a
// bare program (its arguments say what it takes) sends the run to the
// worktree's last heavy runs, the most of them (Iris on TODO #768).
func TestEveryBuildStepCountsAndABareProgramIsNoScript(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	q.Learn(infinity("Demeter", zones), 2800*MB, true)
	q.Learn(infinity("Theseus", "bash build/check756.sh"), 6200*MB, true)
	q.Learn(infinity("Gaia", "./build.cmd release"), 3100*MB, true)
	q.Learn(infinity("Gaia", "./build.cmd debug"), 2700*MB, true)
	cases := []struct {
		cmd  string
		peak uint64
		how  string
	}{
		{zones + " clean && bash build/check756.sh --fast", 6200, "check756.sh's runs in infinity-wt (median 6200 MB)"}, // both kinds known: the most
		// zones.cmd's kind is known (2800 MB), infinity-gen's not: the most of
		// that and the older levels (TODO #894).
		{zones + " && build/scratch-p21/zones/bin/infinity-gen.exe --seed 1 --cell-km 25", 3100, "this worktree's last heavy runs (3100 MB)"},
		{"build/fast/bin/infinity-gen.exe --radius-km 63710", 3100, "this worktree's last heavy runs (3100 MB)"},
	}
	for _, tc := range cases {
		peak, how, ok := q.estimateLocked(infinity("Gaia", tc.cmd))
		if !ok || peak != tc.peak*MB || how != tc.how {
			t.Errorf("%s: %d MB %q %v; want %d MB %q", tc.cmd, peak/MB, how, ok, tc.peak, tc.how)
		}
	}
}

// A new worktree with a bare program counts at the most of its folder's
// heavy commands; light runs say nothing of a heavy one; nothing known in
// the folder is 8000 MB as before; a light request is never estimated.
func TestANewWorktreeCountsAtItsFoldersHeavyPeaks(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	q.Learn(infinity("Demeter", zones), 2800*MB, true)
	q.Learn(infinity("Theseus", "bash build/check756.sh"), 6200*MB, true)
	q.Learn(Request{Class: Light, Worktree: "infinity-wt/Athena", Command: "build/release/bin/infinity-tests.exe"}, 9000*MB, true)
	peak, how, ok := q.estimateLocked(infinity("Artemis", "build/release/bin/infinity-gen.exe --seed 2"))
	if !ok || peak != 6200*MB || how != "the median of infinity-wt's heavy commands (6200 MB)" {
		t.Errorf("a new infinity worktree: %d MB %q %v", peak/MB, how, ok)
	}
	if _, how, ok := q.estimateLocked(Request{Class: Heavy, Worktree: "wtop-wt/x", Command: "cargo build"}); ok {
		t.Errorf("nothing known in wtop-wt: estimated from %q", how)
	}
	if _, how, ok := q.estimateLocked(Request{Class: Light, Worktree: "infinity-wt/Gaia", Command: zones}); ok {
		t.Errorf("a light request: estimated from %q", how)
	}
}

// A granted heavy run with no learned peak counts at its estimate from the
// start (8000 before), or at its own top and a quarter once higher.
func TestAGrantedHeavyRunCountsAtItsEstimate(t *testing.T) {
	c := &clock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	rules := DefaultRules()
	rules.OwnHeavyLeft = 0 // written for one margin (TODO #939)
	rules.GrantGap = 0
	q := NewQueue(rules, c.now)
	q.Observe(c.sample(9000))
	q.Learn(infinity("Demeter", zones), 2800*MB, true)
	first, _ := q.Ask(infinity("Gaia", zones+" > build/b3.txt && tail build/b3.txt"), nil)
	if first.State != Granted {
		t.Fatalf("the first heavy run: %+v", first)
	}
	q.Measure(first.ID, 1000*MB)
	q.Observe(c.sample(7000))
	big := neiroTests("Nike")
	q.Learn(big, 3500*MB, true) // past SmallHeavyPeak
	second, why := q.Ask(big, nil)
	if second.State != Queued || !strings.Contains(why, "a second would take 5300 MB more at the peaks (3500 of it its own), leaving under 3000 of 7000 MB free") {
		t.Fatalf("beside a zones build estimated at 2800 (1800 to come): %s %q", second.State, why)
	}
	g, _ := q.Ticket(first.ID)
	g.Top = 4000 * MB
	if got := q.unknownPeakLocked(&g); got != 5000*MB {
		t.Errorf("top 4000 MB over a 2800 MB estimate counts at %d MB, want 5000", got/MB)
	}
}

// The heavy flags and the worktrees' heavy peaks survive a restart; a peaks
// file from before them still loads.
func TestThePeaksFileKeepsWhatTheEstimatesUse(t *testing.T) {
	file := filepath.Join(t.TempDir(), "peaks.json")
	q := NewQueue(DefaultRules(), nil)
	if err := q.KeepPeaks(file, nil); err != nil {
		t.Fatal(err)
	}
	q.Learn(infinity("Gaia", "./build.cmd release"), 3100*MB, true)
	q.Learn(infinity("Theseus", "bash build/check756.sh"), 6200*MB, true)
	again := NewQueue(DefaultRules(), nil)
	if err := again.KeepPeaks(file, nil); err != nil {
		t.Fatal(err)
	}
	if peak, how, ok := again.estimateLocked(infinity("Gaia", "build/fast/bin/infinity-gen.exe")); !ok || peak != 3100*MB {
		t.Errorf("the worktree's heavy runs after a restart: %d MB %q %v", peak/MB, how, ok)
	}
	if peak, _, ok := again.estimateLocked(infinity("Hermes", "build/fast/bin/infinity-gen.exe")); !ok || peak != 6200*MB {
		t.Errorf("the folder's heavy commands after a restart: %d MB %v", peak/MB, ok)
	}
	old := filepath.Join(t.TempDir(), "old.json")
	if err := os.WriteFile(old, []byte(`{"peaks":[{"key":"neiro-wt\tcargo test","runs":[1048576000],"times":[60]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	before := NewQueue(DefaultRules(), nil)
	if err := before.KeepPeaks(old, nil); err != nil {
		t.Fatalf("an old peaks file: %v", err)
	}
	if peak, ok := before.Peak(Request{Worktree: "neiro-wt/x", Command: "cargo test"}); !ok || peak != 1000*MB {
		t.Errorf("an old file's peak: %d MB %v", peak/MB, ok)
	}
	if _, how, ok := before.estimateLocked(Request{Class: Heavy, Worktree: "neiro-wt/x", Command: "cargo build"}); ok {
		t.Errorf("an old file's peak is not known as heavy: estimated from %q", how)
	}
}

// A script is the program or an interpreter's first word past its flags,
// never one an argument names (Iris L1 on TODO #768).
func TestScriptOfTakesOnlyTheProgramOrTheInterpretersScript(t *testing.T) {
	cases := map[string]string{
		"./build.cmd release":                      "build.cmd",
		`cmd //c "build\\scratch-p21\\zones.cmd"`:  "zones.cmd",
		"bash -e scripts/build.sh -Preset release": "build.sh",
		"python -B tools/check_isa.py":             "check_isa.py",
		"powershell -NoProfile -File x.ps1":        "x.ps1",
		"git commit -m 'fix zones.cmd'":            "",
		"infinity-gen.exe --config x.py":           "",
		"bash -c make":                             "",
	}
	for cmd, want := range cases {
		steps := buildSteps(cmd)
		if len(steps) != 1 {
			t.Fatalf("%s: %d steps", cmd, len(steps))
		}
		if got := scriptOf(steps[0]); got != want {
			t.Errorf("%s: %q, want %q", cmd, got, want)
		}
	}
}

// A script's heavy runs say what it takes; its light runs count only when
// it has no heavy one (Iris L2 on TODO #768).
func TestAScriptEstimatePrefersHeavyRuns(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	light := Request{Class: Light, Worktree: "infinity-wt/a", Command: "bash build/check.sh --quick"}
	q.Learn(light, 2900*MB, true)
	r := infinity("Gaia", "bash build/check.sh --all")
	if peak, _, ok := q.estimateLocked(r); !ok || peak != 2900*MB {
		t.Errorf("only a light run: %d MB %v; want 2900", peak/MB, ok)
	}
	q.Learn(infinity("Boreas", "bash build/check.sh"), 4000*MB, true)
	q.Learn(Request{Class: Light, Worktree: "infinity-wt/b", Command: "bash build/check.sh --big"}, 6000*MB, true)
	if peak, _, ok := q.estimateLocked(r); !ok || peak != 4000*MB {
		t.Errorf("a heavy run too: %d MB %v; want its 4000", peak/MB, ok)
	}
}

// A run that peaked under 2000 MB says nothing of a build (Circe F1, TODO
// #771): my live probe, a 25 MB zones.cmd in devspace-wt, no longer stands
// for zones.cmd there; a worktree or a folder with only such runs falls
// through, and so does a real 1.5 GB heavy run alone (errs high, Iris).
func TestRunsUnderTheFloorDoNotCountForAnEstimate(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	q.Learn(infinity("Demeter", zones), 6407*MB, true)
	probe := Request{Class: Heavy, Worktree: "devspace-wt/circe-peaks", Command: `cmd //c "build\\probe\\zones.cmd"`}
	q.Learn(probe, 25*MB, true)
	peak, how, ok := q.estimateLocked(Request{Class: Heavy, Worktree: "devspace-wt/x", Command: `cmd //c "build\\probe\\zones.cmd" --second`})
	if want := "zones.cmd's learned peak in infinity-wt (6407 MB; its runs here peak under 2000 MB)"; !ok || peak != 6407*MB || how != want {
		t.Errorf("the probe's folder: %d MB %q %v; want 6407 %q", peak/MB, how, ok, want)
	}
	q.Learn(Request{Class: Heavy, Worktree: "devspace-wt/circe-peaks", Command: "bash build/probe/hold.sh"}, 25*MB, false)
	if _, how, ok := q.estimateLocked(Request{Class: Heavy, Worktree: "devspace-wt/circe-peaks", Command: "go build ./..."}); ok {
		t.Errorf("a worktree and folder with only tiny runs: estimated from %q; want none (8000)", how)
	}
	q.Learn(infinity("Gaia", "./build.cmd debug"), 1500*MB, true)
	q.Learn(infinity("Theseus", "bash build/check756.sh"), 6200*MB, true)
	peak, how, ok = q.estimateLocked(infinity("Gaia", "build/fast/bin/infinity-gen.exe"))
	if want := "the median of infinity-wt's heavy commands (6407 MB; this worktree's runs peak under 2000 MB)"; !ok || peak != 6407*MB || how != want {
		t.Errorf("a worktree with one 1.5 GB run: %d MB %q %v; want %q", peak/MB, how, ok, want)
	}
	q.Learn(infinity("Gaia", "./build.cmd release"), 2100*MB, true)
	if peak, _, ok := q.estimateLocked(infinity("Gaia", "build/fast/bin/infinity-gen.exe")); !ok || peak != 2100*MB {
		t.Errorf("a worktree with a 2.1 GB run: %d MB %v; want 2100", peak/MB, ok)
	}
}

// Today's case (Hestia on #894, Leto's slot_176): a command line of its own
// (a clang-format of two files, then the release build) in a worktree whose
// release builds peak under 2 GB counted at the folder's biggest heavy
// command, 4802 MB (the train's check), and waited 20 min beside a 600 MB
// build with 6289 MB free. Its kind's runs here say about 1 GB now.
func TestACommandOfItsOwnCountsAtItsKindsRunsNotTheFoldersMost(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	kiri := func(wt, cmd string) Request {
		return Request{Agent: "x", Class: Heavy, Item: "#902", Worktree: "kiri-wt/" + wt, Command: cmd}
	}
	q.Learn(kiri("train", "make -k check > 'C:/state/trains/kiri-check.log' 2>&1"), 4802*MB, true)
	q.Learn(kiri("athena-editor", "./build.cmd clang > build/athena-clang.log 2>&1; echo CLANG $?"), 2600*MB, true)
	q.Learn(kiri("leto-inplace", "./build.cmd release > build/leto-rel.log 2>&1; echo BUILD $?; tail -1 build/leto-rel.log"), 780*MB, true)
	q.Learn(kiri("leto-inplace", "./build.cmd release > build/leto-rel2.log 2>&1 && grep -c error build/leto-rel2.log"), 640*MB, true)
	leto := kiri("leto-inplace", `(CF=$(command -v clang-format); "$CF" -i src/ui/src/EditorSurface.cpp src/ui/src/Selector.cpp; ./build.cmd release > build/leto-tips.log 2>&1; echo BUILD $?)`)
	if kind := kindOf(leto.Command); kind != "build.cmd release" {
		t.Fatalf("Leto's kind: %q", kind)
	}
	peak, how, ok := q.estimateLocked(leto)
	if !ok || peak != kindFloor || how != "build.cmd release's last runs here (780 MB)" {
		t.Errorf("Leto's slot: %d MB %q %v", peak/MB, how, ok)
	}
	// A fresh worktree's release build: the kind's runs in kiri-wt that did
	// something (here none over the floor: the old levels, build.cmd's).
	fresh := kiri("gaia-encode", "./build.cmd release > gaia-rel.log 2>&1; echo BUILD $?")
	if peak, how, ok := q.estimateLocked(fresh); !ok || peak != 2600*MB || how != "build.cmd's learned peak (2600 MB)" {
		t.Errorf("a fresh worktree: %d MB %q %v", peak/MB, how, ok)
	}
	q.Learn(kiri("circe-layout", "./build.cmd release"), 2900*MB, true)
	if peak, how, ok := q.estimateLocked(fresh); !ok || peak != 2900*MB || how != "build.cmd release's runs in kiri-wt (median 2900 MB)" {
		t.Errorf("a fresh worktree, a cold release build known: %d MB %q %v", peak/MB, how, ok)
	}
}

func TestKindOfIsTheMainStep(t *testing.T) {
	for cmd, want := range map[string]string{
		"./build.cmd release > build/x.log 2>&1; echo BUILD $?":             "build.cmd release",
		"set -o pipefail; cmd //c build.cmd debug 2>&1 | grep -E 'error'":   "build.cmd debug",
		"make tidy-changed > build/tidy.log 2>&1; echo TIDY $?":             "make tidy-changed",
		"build/release/bin/kiri-tests-ui.exe --cpu=scalar -tc='ui editor*'": "kiri-tests-ui",
		"git commit -qam 'x' && ./build.cmd asan":                           "build.cmd asan",
		"echo hi": "",
	} {
		if got := kindOf(cmd); got != want {
			t.Errorf("%s: %q; want %q", cmd, got, want)
		}
	}
}

// The first start with kinds: a peaks file without them gives the folders'
// kinds from the commands that ran a script (their words are sorted).
func TestAPeaksFileWithoutKindsGivesTheFoldersKinds(t *testing.T) {
	file := filepath.Join(t.TempDir(), "peaks.json")
	data := `{"peaks":[{"key":"kiri-wt\t./build.cmd release","runs":[2900000000,3100000000],"times":[95],"heavy":true},` +
		`{"key":"kiri-wt\tcheck make","runs":[4800000000],"heavy":true}]}`
	if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	q := NewQueue(DefaultRules(), nil)
	if err := q.KeepPeaks(file, nil); err != nil {
		t.Fatal(err)
	}
	r := Request{Class: Heavy, Worktree: "kiri-wt/fresh", Command: "./build.cmd release > x.log 2>&1"}
	q.mu.Lock()
	peak, how, ok := q.estimateLocked(r)
	took, from, known := q.predictLocked(r)
	q.mu.Unlock()
	if !ok || peak != 3100000000 || how != "build.cmd release's runs in kiri-wt (median 2956 MB)" {
		t.Errorf("a fresh worktree's release build: %d %q %v", peak, how, ok)
	}
	if !known || took != 95*time.Second || from != "the command's last runs" {
		t.Errorf("its run time: %s %q %v", took, from, known)
	}
}

// One cold build does not set the count: the learned peak is the median of
// the last three runs, for the command and for its kind (Zeus #26393, TODO
// #894: Circe's debug build counted at 5.9 GB from one cold run while it
// held 0.3 GB).
func TestTheLearnedPeakIsTheMedianOfTheLastRuns(t *testing.T) {
	q := NewQueue(DefaultRules(), nil)
	r := Request{Class: Heavy, Worktree: "kiri-wt/circe-layout", Command: "./build.cmd debug > build/layout-dbg.log 2>&1"}
	for _, peak := range []uint64{5900 * MB, 1000 * MB, 1100 * MB} {
		q.Learn(r, peak, true)
	}
	if peak, ok := q.Peak(r); !ok || peak != 1100*MB {
		t.Errorf("the learned peak: %d MB %v; want the median, 1100 MB", peak/MB, ok)
	}
	other := Request{Class: Heavy, Worktree: "kiri-wt/circe-layout", Command: "git commit -qam x && ./build.cmd debug"}
	q.mu.Lock()
	peak, how, ok := q.estimateLocked(other)
	q.mu.Unlock()
	if !ok || peak != 1100*MB || how != "build.cmd debug's last runs here (1100 MB)" {
		t.Errorf("its kind: %d MB %q %v", peak/MB, how, ok)
	}
}
