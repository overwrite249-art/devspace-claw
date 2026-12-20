//go:build windows

package tools

import (
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"mcp_coder/internal/slots"
)

// TestAJobHoldsWhatMSYSBashStartsPastABrokenLink: MSYS bash runs a
// pipeline's commands through a fork and exec whose middle process ends, so
// the sleep's parent is gone, but its job lists it (TODO #229). The sleep
// has a length of its own: other agents' MSYS sleeps (a probe-lock wait loop)
// run with their parent gone too, in their own jobs (TODO #710).
func TestAJobHoldsWhatMSYSBashStartsPastABrokenLink(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	tree := newJobTree(windowsJobs{}, true)
	const length = "4.731"
	cmd := exec.Command(bash, "-c", "bash -c 'sleep "+length+"; echo x' | cat")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := tree.attach(cmd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tree.kill(cmd); _ = cmd.Wait() })
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		procs, err := slots.ListProcesses()
		if err != nil {
			t.Fatal(err)
		}
		alive := map[int]bool{}
		for _, p := range procs {
			alive[p.PID] = true
		}
		members, ok := tree.pids(cmd)
		if !ok {
			t.Fatal("the job's processes could not be read")
		}
		for _, p := range procs {
			if p.Name == "sleep" && !alive[p.PPID] && strings.Contains(slots.ProcessCommandLine(p.PID), length) {
				if !slices.Contains(members, p.PID) {
					t.Fatalf("the sleep (%d, its parent %d gone) is not among the job's %v", p.PID, p.PPID, members)
				}
				if !slices.Contains(members, cmd.Process.Pid) {
					t.Errorf("the shell (%d) is not among the job's %v", cmd.Process.Pid, members)
				}
				return
			}
		}
	}
	t.Skip("no sleep with a gone parent showed: this bash keeps its links")
}

// TestJobKillEndsEveryProcessOfTheJob: job_kill ends the whole tree, also
// what MSYS bash starts past a broken parent link and what a shell that
// already exited left running: before job objects, a killed job's MSYS
// children outlived it (Zeus on #249, #6036). Each member the job listed
// while it ran is gone once the kill returns (TODO #249).
func TestJobKillEndsEveryProcessOfTheJob(t *testing.T) {
	// The bash tool's shell here, Git's MSYS bash, not the default
	// PowerShell, whose sleep and cat are its own commands.
	SetShell("bash")
	t.Cleanup(func() { SetShell("auto") })
	if sel := currentShell(); sel.err != nil || sel.shell.ID != "bash" {
		t.Skip("no Git bash")
	}
	if !processTrees.enabled() {
		t.Skip("job objects are off (MCP_CODER_JOBOBJECTS)")
	}
	for _, command := range []string{
		"sleep 60 | cat",
		"bash -c 'sleep 60; echo x' | cat",
		"sleep 60 & echo started",
	} {
		t.Run(command, func(t *testing.T) {
			out := startTestJob(t, command)
			j, ok := backgroundJobs.lookup(out.JobID)
			if !ok {
				t.Fatal("job not registered")
			}
			var members []int
			for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
				members = jobMembers(j.cmd)
				if slices.ContainsFunc(members, func(pid int) bool { return processName(t, pid) == "sleep" }) {
					break
				}
			}
			if !slices.ContainsFunc(members, func(pid int) bool { return processName(t, pid) == "sleep" }) {
				t.Fatalf("setup: no sleep among the job's %v", members)
			}
			if !j.kill() {
				t.Fatal("the job had ended before the kill")
			}
			select {
			case <-j.done:
			case <-time.After(10 * time.Second):
				t.Fatal("the job did not end after the kill")
			}
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
				var left []string
				for _, pid := range members {
					if name := processName(t, pid); name != "" {
						left = append(left, fmt.Sprintf("%d %s", pid, name))
					}
				}
				if len(left) == 0 {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("still running after job_kill: %v (the job had %v)", left, members)
				}
			}
		})
	}
}

// processName is the running process pid's name, empty when none runs.
func processName(t *testing.T, pid int) string {
	t.Helper()
	procs, err := slots.ListProcesses()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range procs {
		if p.PID == pid {
			return p.Name
		}
	}
	return ""
}

// TestAJobDoesNotKillOnClose: closing a job's handle must not end what an
// agent started on purpose, or a server restart takes a dev server down that
// Unix keeps (TODO #79).
func TestAJobDoesNotKillOnClose(t *testing.T) {
	job, err := windowsJobs{}.create()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = windowsJobs{}.close(job) }()
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if err := windows.QueryInformationJobObject(windows.Handle(job), windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		t.Fatal(err)
	}
	if info.BasicLimitInformation.LimitFlags&windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE != 0 {
		t.Error("the job kills its processes when its handle closes")
	}
	if info.BasicLimitInformation.LimitFlags&(windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK|windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK) != 0 {
		t.Error("the job lets children break away: MSYS bash's all do (TODO #229)")
	}
}

// A job's commit peak counts its processes after they ended: the job object
// keeps it (PeakJobMemoryUsed), so a linker's short spike is learned even
// when no sample saw it (Iris q1 on TODO #1378).
func TestAJobKeepsItsCommitPeakPastItsProcesses(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	tree := newJobTree(windowsJobs{}, true)
	// a child that commits 200 MB for a moment and ends: no sample sees it
	ps, err := exec.LookPath("powershell")
	if err != nil {
		t.Skip("no powershell")
	}
	_ = bash
	cmd := exec.Command(ps, "-NoProfile", "-Command", "$a = New-Object byte[] (200MB); $a[0] = 1")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// attach puts it in its job, then resumes it (started suspended, Iris n3)
	if err := tree.attach(cmd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tree.kill(cmd) })
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	peak, ok := tree.peakCommit(cmd)
	if !ok || peak < 200<<20 {
		t.Fatalf("the ended job's commit peak: %d MB, %v; want its child's 200 MB or more", peak>>20, ok)
	}
}
