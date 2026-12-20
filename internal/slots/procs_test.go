package slots

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The compilers an sccache server runs, outside every job, go to the job
// whose folder their command line names (the deepest), or else are shared
// by the jobs with an sccache client; compilers in a job's own tree, and a
// server's child whose pid is older than the server, are not handed out
// (Circe, TODO #133).
func TestACacheServersCompilersGoToTheirJobs(t *testing.T) {
	base := t.TempDir()
	a, b := filepath.Join(base, "neiro-wt", "a"), filepath.Join(base, "neiro-wt", "b")
	at := func(min int) time.Time { return time.Date(2026, 12, 8, 10, min, 0, 0, time.UTC) }
	compile := func(folder string) string {
		return "rustc --crate-name neiro_app --out-dir " + filepath.Join(folder, "target", "release", "deps") + " -L dependency=" + filepath.Join(folder, "target", "release", "deps")
	}
	procs := []Proc{
		{PID: 1, PPID: 0, Name: "explorer", Start: at(0)},
		{PID: 10, PPID: 1, Name: "bash", Start: at(1)}, // job A's shell, in a
		{PID: 11, PPID: 10, Name: "cargo", Start: at(2)},
		{PID: 12, PPID: 11, Name: "sccache", Start: at(3)}, // a client
		{PID: 13, PPID: 11, Name: "rustc", Start: at(3), Command: compile(a)},
		{PID: 20, PPID: 1, Name: "bash", Start: at(1)}, // job B's shell, in b
		{PID: 21, PPID: 20, Name: "cargo", Start: at(2)},
		{PID: 22, PPID: 21, Name: "sccache", Start: at(3)},
		{PID: 30, PPID: 99, Name: "sccache", Start: at(1)}, // the server, its starter gone
		{PID: 31, PPID: 30, Name: "rustc", Start: at(4), Command: compile(a)},
		{PID: 32, PPID: 30, Name: "rustc", Start: at(4), Command: compile(b)},
		{PID: 33, PPID: 30, Name: "clippy-driver", Start: at(4), Command: "clippy-driver - --crate-name probe"},
		{PID: 34, PPID: 30, Name: "rustc", Start: at(0), Command: compile(a)}, // older than the server
		{PID: 35, PPID: 30, Name: "conhost", Start: at(4)},
	}
	got := CacheCompilers(procs, map[int]string{10: a, 20: b, 40: base})
	want := map[int][]Share{10: {{31, 1}, {33, 0.5}}, 20: {{32, 1}, {33, 0.5}}}
	if len(got) != len(want) {
		t.Fatalf("shares %+v; want %+v", got, want)
	}
	for job, shares := range want {
		if fmt.Sprint(got[job]) != fmt.Sprint(shares) {
			t.Errorf("job %d: %+v; want %+v", job, got[job], shares)
		}
	}
}

// A slot job's build whose parent links broke (a process between them
// ended) is still the job's: it started after the job, in the job's
// worktree or, before a compiler shows, with the job's command words. A
// cargo by hand elsewhere, or one older than the job, is unclaimed (Circe,
// TODO #135).
func TestABuildWhoseParentEndedIsStillItsSlotJobs(t *testing.T) {
	base := t.TempDir()
	repo := func(name string) string {
		dir := filepath.Join(base, "neiro-wt", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	a, b, c := repo("a"), repo("b"), repo("c")
	at := func(min int) time.Time { return time.Date(2026, 12, 8, 10, min, 0, 0, time.UTC) }
	rustc := func(dir string) string { return "rustc --out-dir " + filepath.Join(dir, "target", "release", "deps") }
	jobs := []SlotJob{
		{Root: 10, Start: at(1), Command: "bash scripts/package-windows.sh", Folder: a},
		{Root: 20, Start: at(1), Command: "export CARGO_BUILD_JOBS=4 && cargo test -p neiro-app 2>&1 | tail -30", Folder: b},
	}
	procs := []Proc{
		{PID: 1, PPID: 0, Name: "explorer", Start: at(0)},
		{PID: 10, PPID: 1, Name: "bash", Start: at(1)},
		{PID: 20, PPID: 1, Name: "bash", Start: at(1)},
		{PID: 40, PPID: 41, Name: "bash", Start: at(2)}, // its parent, under job 10, ended
		{PID: 42, PPID: 40, Name: "cargo", Start: at(3), Command: "cargo build --release"},
		{PID: 43, PPID: 42, Name: "rustc", Start: at(3), Command: rustc(a)},
		{PID: 50, PPID: 51, Name: "cargo", Start: at(3), Command: "cargo.exe test -p neiro-app"}, // no compiler yet
		{PID: 60, PPID: 1, Name: "cargo", Start: at(4), Command: "cargo build"},                  // by hand, in c
		{PID: 61, PPID: 60, Name: "rustc", Start: at(4), Command: rustc(c)},
		{PID: 70, PPID: 1, Name: "cargo", Start: at(0), Command: "cargo check"}, // older than the jobs, in a
		{PID: 71, PPID: 70, Name: "rustc", Start: at(0), Command: rustc(a)},
	}
	got := FindUnclaimed(procs, jobs, []string{base})
	if len(got) != 2 || got[0].PID != 70 || got[1].PID != 60 {
		t.Fatalf("unclaimed %+v; want only the cargo older than the jobs (70) and the one by hand in c (60)", got)
	}
}

// What a stopped job left because its parent links broke is found by the
// top of each orphaned chain of shells and build drivers; a chain under a
// living program (a terminal), a build in another job's tree, and one
// another running job in the same worktree may own are left alone (Eos,
// TODO #139).
func TestAStoppedJobsOrphanedBuildsAreFoundByTheirTop(t *testing.T) {
	base := t.TempDir()
	repo := func(name string) string {
		dir := filepath.Join(base, "neiro-wt", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	a, b := repo("a"), repo("b")
	at := func(min int) time.Time { return time.Date(2026, 12, 8, 10, min, 0, 0, time.UTC) }
	rustc := func(dir string) string { return "rustc --out-dir " + filepath.Join(dir, "target", "deps") }
	job := SlotJob{Root: 10, Start: at(1), Command: "bash scripts/package-windows.sh", Folder: a} // its shell already stopped
	other := SlotJob{Root: 80, Start: at(1), Command: "cargo build", Folder: b}
	procs := []Proc{
		{PID: 1, PPID: 0, Name: "explorer", Start: at(0)},
		{PID: 40, PPID: 41, Name: "bash", Start: at(2)}, // its parent (under the job) ended
		{PID: 42, PPID: 40, Name: "cargo", Start: at(3), Command: "cargo build --release"},
		{PID: 43, PPID: 42, Name: "rustc", Start: at(3), Command: rustc(a)},
		{PID: 50, PPID: 1, Name: "mintty", Start: at(2)}, // a terminal: a living program
		{PID: 51, PPID: 50, Name: "bash", Start: at(2)},
		{PID: 52, PPID: 51, Name: "cargo", Start: at(3), Command: "cargo build"},
		{PID: 53, PPID: 52, Name: "rustc", Start: at(3), Command: rustc(a)},
		{PID: 80, PPID: 1, Name: "bash", Start: at(1)}, // another running job
		{PID: 81, PPID: 80, Name: "cargo", Start: at(3), Command: "cargo build"},
		{PID: 82, PPID: 81, Name: "rustc", Start: at(3), Command: rustc(b)},
	}
	if got := Strays(procs, job, []SlotJob{other}, []string{base}); len(got) != 1 || got[0] != 40 {
		t.Fatalf("strays %v; want the orphaned bash (40) alone", got)
	}
	other.Folder = a // another job in the same worktree may own it
	if got := Strays(procs, job, []SlotJob{other}, []string{base}); len(got) != 0 {
		t.Errorf("strays %v; want none while another running job may own the build", got)
	}
}

// TestBuildsOutsideTheJobsAreUnclaimed: a cargo outside every job's tree is
// listed once per run (its own cargo children are part of it), with the
// repository its compilers work in; one inside a job, or under a parent
// whose pid was reused after it started, is told apart.
func TestBuildsOutsideTheJobsAreUnclaimed(t *testing.T) {
	repo := filepath.Join(t.TempDir(), "neiro-wt", "cue")
	if err := os.MkdirAll(filepath.Join(repo, "crates", "lib", "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".git"), []byte("gitdir: x"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := func(min int) time.Time { return time.Date(2026, 12, 8, 10, min, 0, 0, time.UTC) }
	src := filepath.Join(repo, "crates", "lib", "src", "lib.rs")
	procs := []Proc{
		{PID: 1, PPID: 0, Name: "explorer", Start: at(0)},
		{PID: 10, PPID: 1, Name: "bash", Start: at(1)},                               // a job's shell
		{PID: 11, PPID: 10, Name: "cargo", Start: at(2), Command: "cargo test"},      // inside the job
		{PID: 20, PPID: 1, Name: "cargo", Start: at(3), Command: "cargo build -j 4"}, // by hand
		{PID: 21, PPID: 20, Name: "cargo", Start: at(3), Command: "cargo.exe build"}, // the proxy's child
		{PID: 22, PPID: 21, Name: "rustc", Start: at(4), Command: "rustc --edition=2024 " + src},
		{PID: 30, PPID: 31, Name: "cargo", Start: at(5), Command: "cargo clippy"},
		{PID: 31, PPID: 1, Name: "bash", Start: at(6)}, // started after 30: not its parent
	}
	got := FindUnclaimed(procs, []SlotJob{{Root: 10}}, []string{filepath.Dir(filepath.Dir(repo))})
	if len(got) != 2 || got[0].PID != 20 || got[1].PID != 30 {
		t.Fatalf("unclaimed %+v; want the cargo by hand (20) and the orphan (30)", got)
	}
	if got[0].Worktree != repo || got[1].Worktree != "" {
		t.Errorf("worktrees %q, %q; want %q from the rustc's path", got[0].Worktree, got[1].Worktree, repo)
	}
	if got[0].Command != "cargo build -j 4" {
		t.Errorf("command %q", got[0].Command)
	}
	for in, want := range map[string]string{
		`"C:\Users\me\.rustup\toolchains\stable\bin\cargo.exe" nextest run -p app`: "cargo nextest run -p app",
		`/usr/bin/cargo build`: "cargo build",
		`cargo`:                "cargo",
	} {
		if got := shortCommand(in); got != want {
			t.Errorf("shortCommand(%q) = %q, want %q", in, got, want)
		}
	}
}

// A slot job's gate under MSYS bash (Artemis #5556, TODO #229): bash
// target/gate-b.sh runs bash scripts/check.sh through a fork and exec whose
// middle process ended, so the parent walk stops short of the job's shell;
// rustc reads its arguments from an argfile, so no path names the worktree,
// and the job's command holds none of cargo's words. The job object's
// members still hold it. And cargo clippy runs cargo-clippy, which runs
// cargo check through rustup's proxy: one build, not two.
func TestAJobObjectsBuildUnderBrokenLinksIsTheJobs(t *testing.T) {
	at := func(min int) time.Time { return time.Date(2026, 12, 9, 8, min, 0, 0, time.UTC) }
	argfile := `rustc.exe @C:\Users\ADMINI~1\AppData\Local\Temp\cargo-argfile.ThYTPC`
	procs := []Proc{
		{PID: 1, PPID: 0, Name: "mcp-coder", Start: at(0)},
		{PID: 6888, PPID: 1, Name: "bash", Start: at(33)},        // the job's shell
		{PID: 12804, PPID: 13200, Name: "bash", Start: at(33)},   // its parent ended
		{PID: 11168, PPID: 12804, Name: "rustup", Start: at(33)}, // the cargo proxy
		{PID: 9600, PPID: 11168, Name: "cargo", Start: at(33), Command: "cargo clippy --workspace --all-targets -- -D warnings"},
		{PID: 5456, PPID: 9600, Name: "cargo-clippy", Start: at(33)},
		{PID: 5248, PPID: 5456, Name: "rustup", Start: at(33)},
		{PID: 3512, PPID: 5248, Name: "cargo", Start: at(33), Command: "cargo check --workspace --all-targets"},
		{PID: 3513, PPID: 3512, Name: "rustc", Start: at(34), Command: argfile},
	}
	job := SlotJob{Root: 6888, Start: at(33), Command: "bash target/gate-b.sh > target/gate-b.log 2>&1", Folder: t.TempDir()}
	got := FindUnclaimed(procs, []SlotJob{job}, nil)
	if len(got) != 1 || got[0].PID != 9600 {
		t.Fatalf("without the job object: %+v; want the clippy run once (9600), its cargo check inside it", got)
	}
	job.Members = []int{6888, 12804, 11168, 9600, 5456, 5248, 3512, 3513}
	if got := FindUnclaimed(procs, []SlotJob{job}, nil); len(got) != 0 {
		t.Errorf("with the job object's members: %+v; want none", got)
	}
}

// An editor's cargo metadata on every save is no build (Dionysus F15).
func TestCargoThatBuildsNothingIsNotABuild(t *testing.T) {
	procs := []Proc{
		{PID: 1, Name: "explorer"},
		{PID: 2, PPID: 1, Name: "cargo", Command: `"C:\bin\cargo.exe" metadata --format-version 1`},
		{PID: 3, PPID: 1, Name: "cargo", Command: "cargo +stable locate-project"},
		{PID: 4, PPID: 1, Name: "cargo", Command: "cargo -q check --workspace"},
	}
	if got := FindUnclaimed(procs, nil, nil); len(got) != 1 || got[0].PID != 4 {
		t.Errorf("unclaimed %+v; only the cargo check builds", got)
	}
}

func TestTheProcessTableIsRead(t *testing.T) {
	procs, err := ListProcesses()
	if err != nil {
		t.Skip(err)
	}
	self := os.Getpid()
	for _, p := range procs {
		if p.PID == self {
			if p.PPID == 0 || p.Name == "" {
				t.Errorf("this process: %+v", p)
			}
			return
		}
	}
	t.Errorf("this process (%d) is not among %d", self, len(procs))
}

// TestTheWorktreeIsLookedForOnlyUnderTheRoots: a path on a share (or a
// device) in a build's command line is never touched: looking for .git
// there opened an SMB connection to that host, with this user's credentials,
// and a dead host stalled the scan (Demeter F1, TODO #87). Paths outside the
// roots are not looked at either.
func TestTheWorktreeIsLookedForOnlyUnderTheRoots(t *testing.T) {
	root := t.TempDir()
	var looked []string
	lstat = func(name string) (os.FileInfo, error) {
		looked = append(looked, name)
		return os.Lstat(name)
	}
	t.Cleanup(func() { lstat = os.Lstat })
	outside := t.TempDir()
	for _, command := range []string{
		`cargo build --manifest-path \\192.0.2.1\share\x\Cargo.toml`,
		`cargo build --manifest-path \\?\UNC\192.0.2.1\share\Cargo.toml`,
		`cargo build --manifest-path \\.\pipe\x`,
		"cargo build --manifest-path " + filepath.Join(outside, "Cargo.toml"),
	} {
		if got := repositoryIn(command, []string{root}); got != "" {
			t.Errorf("repositoryIn(%q) = %q", command, got)
		}
	}
	if len(looked) != 0 {
		t.Errorf("looked at %q; nothing outside the roots should be touched", looked)
	}
}
