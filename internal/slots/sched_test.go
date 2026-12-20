package slots

import (
	"reflect"
	"testing"
)

// A separator inside quotes splits nothing: Zeus's build was keyed and kinded
// by the word "warning:" of its grep pattern (Zeus F3, TODO #939).
func TestAQuotedSeparatorIsNoStep(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		want []string
	}{
		{"a && b || c; d | e\nf & g", []string{"a", "b", "c", "d", "e", "f", "g"}},
		{"grep -E 'error|warning C' x.log | head", []string{"grep -E 'error|warning C' x.log", "head"}},
		{"grep -E \"a|b;c\" x && y", []string{"grep -E \"a|b;c\" x", "y"}},
		{"make 2>&1 && tail &> f", []string{"make 2>&1", "tail &> f"}},
		{"echo a\\|b | c", []string{"echo a\\|b", "c"}},
		{"grep \"a\\\"|b\" x | c", []string{"grep \"a\\\"|b\" x", "c"}},
		{"x=$(git rev-parse HEAD | cut -c1-7) && ./build.cmd", []string{"x=$(git rev-parse HEAD | cut -c1-7)", "./build.cmd"}},
		{"v=\x60git log | head\x60; make", []string{"v=\x60git log | head\x60", "make"}},
		{"printf $'a\\'|b' | c", []string{"printf $'a\\'|b'", "c"}},
		// A quote left open: every separator, as before (never cheaper).
		{"grep 'a|b x && make", []string{"grep 'a", "b x", "make"}},
	} {
		if got := shellSteps(c.cmd); !reflect.DeepEqual(got, c.want) {
			t.Errorf("shellSteps(%q) = %q, want %q", c.cmd, got, c.want)
		}
	}
}

func TestAGrepOrALoopOfTheLogIsNoPartOfTheBuild(t *testing.T) {
	plain := "set -o pipefail; ./build.cmd release > build/r.log 2>&1; echo exit=$?"
	for _, extra := range []string{
		"; grep -E 'error|warning:' build/r.log | head -20",
		"; for p in avx2 scalar; do echo $p; done",
		"; if true; then echo ok; fi",
	} {
		cmd := plain + extra
		if a, b := peakKey(Request{Worktree: "kiri-wt/a", Command: plain}), peakKey(Request{Worktree: "kiri-wt/a", Command: cmd}); a != b {
			t.Errorf("%q changed the build's key: %q vs %q", extra, a, b)
		}
		if k := kindOf(cmd); k != kindOf(plain) {
			t.Errorf("%q changed the build's kind: %q vs %q", extra, k, kindOf(plain))
		}
	}
	loop := "cd build/release/bin; for p in avx2 scalar; do ./kiri-tests-app.exe --cpu=$p; done"
	if got := buildSteps(loop); len(got) != 1 || got[0][0] != "./kiri-tests-app.exe" {
		t.Errorf("the loop's build steps: %q", got)
	}
}

// A shell's or cmd's quoted command line is still read as a build (Iris on #939).
func TestAQuotedCommandLineIsStillABuild(t *testing.T) {
	want := buildSteps("./build.cmd debug")
	for _, cmd := range []string{"bash -c \"./build.cmd debug\"", "sh -ec './build.cmd debug'", "cmd //c \"./build.cmd debug\"",
		"bash -c \"cd x && ./build.cmd debug | tail\""} {
		if got := buildSteps(cmd); !reflect.DeepEqual(got, want) {
			t.Errorf("buildSteps(%q) = %q, want %q", cmd, got, want)
		}
	}
	if got := shellWords("make \"a b\" 'c d'e x\\ y"); !reflect.DeepEqual(got, []string{"make", "a b", "c de", "x y"}) {
		t.Errorf("shellWords: %q", got)
	}
	if got := shellWords("make 'open"); !reflect.DeepEqual(got, []string{"make", "open"}) {
		t.Errorf("shellWords with a quote left open: %q", got)
	}
}

// A helper's $(...) adds no step: the build keys and kinds as itself (Hestia
// on #939).
func TestAHelpersSubstitutionIsNoBuild(t *testing.T) {
	for _, c := range []struct{ cmd, as string }{
		{"D=$(sed -n 's|x|y|p' build/release/CMakeCache.txt); ./build.cmd release", "./build.cmd release"},
		{"TMP=$(cygpath -w $PWD/build) make check", "make check"},
		{"cd $(git rev-parse --show-toplevel) && J=$(nproc) && make -j$J check", "make check"},
		{"echo $(date +%s); ./build.cmd debug", "./build.cmd debug"},
	} {
		if a, b := peakKey(Request{Worktree: "kiri-wt/a", Command: c.cmd}), peakKey(Request{Worktree: "kiri-wt/a", Command: c.as}); a != b {
			t.Errorf("%q keys as %q, want %q", c.cmd, a, b)
		}
		if a, b := kindsOf(c.cmd), kindsOf(c.as); !reflect.DeepEqual(a, b) {
			t.Errorf("%q kinds %q, want %q", c.cmd, a, b)
		}
	}
}

// A build behind a wrapper and its flags is the build; command -v is a
// lookup (Iris on 17c3d6f).
func TestABuildBehindAWrapperIsStillTheBuild(t *testing.T) {
	want := buildSteps("make")
	for _, cmd := range []string{"nice -n 10 make", "time -p make", "env -u X make", "command -p make",
		"timeout 5m make", "timeout -s KILL 5m make", "nohup make", "A=1 env B=2 nice make", "stdbuf -oL make"} {
		if got := buildSteps(cmd); !reflect.DeepEqual(got, want) {
			t.Errorf("buildSteps(%q) = %q, want %q", cmd, got, want)
		}
	}
	if got := buildSteps("command -v clang-format"); len(got) != 0 {
		t.Errorf("command -v: %q", got)
	}
}

// A build inside a command substitution or a subshell is still the build
// (Iris n1, n2 and Hestia n1 on #939).
func TestABuildInASubstitutionOrASubshellCounts(t *testing.T) {
	want := buildSteps("./build.cmd release")
	for _, cmd := range []string{"x=$(./build.cmd release)", "(cd x && ./build.cmd release)", "v=$( (cd a && ./build.cmd release) )"} {
		got := buildSteps(cmd)
		if len(got) == 0 || !reflect.DeepEqual(got[len(got)-1], want[0]) {
			t.Errorf("buildSteps(%q) = %q, want it to end with %q", cmd, got, want)
		}
	}
	if got := shellSteps("v=$( (cd a && make) ) && b"); !reflect.DeepEqual(got, []string{"v=$( (cd a && make) )", "b"}) {
		t.Errorf("a ( inside $( ): %q", got)
	}
	steps := buildSteps("make check")
	_ = append(steps[0], "more")
	if again := buildSteps("make check"); len(again[0]) != 2 {
		t.Errorf("an append changed the memo: %q", again)
	}
}
