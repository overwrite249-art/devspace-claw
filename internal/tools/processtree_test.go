package tools

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// fakeJobs records the job object calls the tree makes, so the Windows flow
// is checked on every system.
type fakeJobs struct {
	calls                  []string
	failCreate, failAssign bool
	failResume             bool
	stillRunning           int
	next                   uintptr
}

func (f *fakeJobs) log(s string) { f.calls = append(f.calls, s) }

func (f *fakeJobs) create() (uintptr, error) {
	if f.failCreate {
		f.log("create failed")
		return 0, errors.New("no job")
	}
	f.next++
	f.log("create")
	return f.next, nil
}
func (f *fakeJobs) assign(uintptr, int) error {
	if f.failAssign {
		f.log("assign failed")
		return errors.New("access denied")
	}
	f.log("assign")
	return nil
}
func (f *fakeJobs) resume(int) error {
	if f.failResume {
		f.log("resume failed")
		return errors.New("no thread")
	}
	f.log("resume")
	return nil
}
func (f *fakeJobs) terminate(uintptr) error            { f.log("terminate"); return nil }
func (f *fakeJobs) active(uintptr) (int, error)        { f.log("active"); return f.stillRunning, nil }
func (f *fakeJobs) pids(uintptr) ([]int, error)        { f.log("pids"); return []int{7, 8}, nil }
func (f *fakeJobs) close(uintptr) error                { f.log("close"); return nil }
func (f *fakeJobs) cpu(uintptr) (time.Duration, error) { return 0, nil }
func (f *fakeJobs) peakCommit(uintptr) (uint64, error) { return 0, nil }

// startedCmd is a real command that has started: this test binary, running
// no test, so the Kill a failed resume makes reaches only it. A hand-made
// &os.Process{Pid: …} served before, but since Go 1.23 a Process carries a
// handle mode, and Kill on one without it panics (TODO #51).
func startedCmd(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start a throwaway process: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd
}

func TestJobTreeFlow(t *testing.T) {
	tests := []struct {
		name    string
		jobs    fakeJobs
		then    func(tree *jobTree, cmd *exec.Cmd) bool // returns what kill reported
		want    string
		wantErr bool
		killed  bool
	}{
		{name: "a kill ends the job", then: func(tr *jobTree, c *exec.Cmd) bool { return tr.kill(c) },
			want: "create assign resume terminate close", killed: true},
		{name: "no job: resumed anyway, kill falls back", jobs: fakeJobs{failCreate: true}, then: func(tr *jobTree, c *exec.Cmd) bool { return tr.kill(c) },
			want: "create failed resume"},
		{name: "not assigned: the job is closed, resumed anyway", jobs: fakeJobs{failAssign: true}, then: func(tr *jobTree, c *exec.Cmd) bool { return tr.kill(c) },
			want: "create assign failed close resume"},
		{name: "not resumed: the job is ended", jobs: fakeJobs{failResume: true}, want: "create assign resume failed terminate close", wantErr: true},
		{name: "an empty job is closed once waited for", then: func(tr *jobTree, c *exec.Cmd) bool { tr.release(c); return tr.kill(c) },
			want: "create assign resume active close"},
		{name: "a job with a background child is kept for a later kill", jobs: fakeJobs{stillRunning: 1}, then: func(tr *jobTree, c *exec.Cmd) bool { tr.release(c); return tr.kill(c) },
			want: "create assign resume active terminate close", killed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			jobs := tt.jobs
			tree := newJobTree(&jobs, true)
			cmd := startedCmd(t)
			err := tree.attach(cmd)
			if (err != nil) != tt.wantErr {
				t.Fatalf("attach error = %v, want error %v", err, tt.wantErr)
			}
			killed := false
			if tt.then != nil {
				killed = tt.then(tree, cmd)
			}
			if got := strings.Join(jobs.calls, " "); got != tt.want {
				t.Errorf("calls = %q, want %q", got, tt.want)
			}
			if killed != tt.killed {
				t.Errorf("kill reported a job = %v, want %v", killed, tt.killed)
			}
		})
	}
}

// TestJobObjectsAreOnUnlessTurnedOff: job objects hold what MSYS bash
// starts past a broken parent link (TODO #229), so they are on unless
// MCP_CODER_JOBOBJECTS turns them off (they were opt-in, TODO #77).
func TestJobObjectsAreOnUnlessTurnedOff(t *testing.T) {
	for value, want := range map[string]bool{
		"": true, "on": true, "1": true, "yes": true, "maybe": true,
		"off": false, "0": false, "no": false, "false": false, " OFF ": false,
	} {
		if got := jobObjectsWanted(value); got != want {
			t.Errorf("jobObjectsWanted(%q) = %v, want %v", value, got, want)
		}
	}
	if newJobTree(&fakeJobs{}, false).enabled() {
		t.Error("a tree made off reports itself on")
	}
}

// TestAResumeFailureTurnsJobObjectsOff: one command lost to a resume that
// failed is one too many; the rest start the plain way.
func TestAResumeFailureTurnsJobObjectsOff(t *testing.T) {
	jobs := fakeJobs{failResume: true}
	tree := newJobTree(&jobs, true)
	if err := tree.attach(startedCmd(t)); err == nil {
		t.Fatal("a failed resume was not reported")
	}
	if tree.enabled() {
		t.Error("job objects stayed on after a resume failed")
	}
}

// TestAKeptJobIsClosedOnceItsLastProcessEnds: a job kept at release because a
// backgrounded child still ran was never looked at again, so its handle and
// the command (with its output buffer) stayed for the server's life (TODO #78).
func TestAKeptJobIsClosedOnceItsLastProcessEnds(t *testing.T) {
	jobs := fakeJobs{stillRunning: 1}
	tree := newJobTree(&jobs, true)
	first := startedCmd(t)
	if err := tree.attach(first); err != nil {
		t.Fatal(err)
	}
	tree.release(first)
	if len(tree.jobs) != 1 {
		t.Fatalf("the job with a running child was not kept: %d jobs", len(tree.jobs))
	}

	jobs.stillRunning = 0 // the backgrounded child exits
	second := startedCmd(t)
	if err := tree.attach(second); err != nil {
		t.Fatal(err)
	}
	if _, kept := tree.jobs[first]; kept {
		t.Error("the finished job is still held after the next command started")
	}
	if _, ok := tree.jobs[second]; !ok {
		t.Error("the running command's job was closed by the sweep")
	}
}

// TestAPlainCopyRunsTheSameCommand: after a failed resume the command starts
// again the plain way, but only one writing to writers (not a pipe the caller
// already holds) and reading no input can.
func TestAPlainCopyRunsTheSameCommand(t *testing.T) {
	var out strings.Builder
	cmd := exec.Command("echo", "hi")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"A=1"}
	cmd.Stdout, cmd.Stderr = &out, &out
	configureProcessGroup(cmd)
	fresh, ok := plainCopy(cmd)
	if !ok {
		t.Fatal("a command writing to a writer could not be copied")
	}
	if fresh.Path != cmd.Path || strings.Join(fresh.Args, " ") != "echo hi" || fresh.Dir != cmd.Dir || len(fresh.Env) != 1 || fresh.Stdout != cmd.Stdout {
		t.Errorf("the copy differs: %+v", fresh)
	}
	if cmd.SysProcAttr != nil && fresh.SysProcAttr == cmd.SysProcAttr {
		t.Error("the copy shares the original's SysProcAttr, so clearing a flag on it would change both")
	}

	piped := exec.Command("echo", "hi")
	if _, err := piped.StdoutPipe(); err != nil {
		t.Fatal(err)
	}
	if _, ok := plainCopy(piped); ok {
		t.Error("a command whose output is the caller's pipe was copied")
	}
	fed := exec.Command("cat")
	fed.Stdin = strings.NewReader("x")
	if _, ok := plainCopy(fed); ok {
		t.Error("a command reading input was copied")
	}
}
