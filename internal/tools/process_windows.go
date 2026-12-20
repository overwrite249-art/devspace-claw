//go:build windows

package tools

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"mcp_coder/internal/logger"
)

// processTrees holds the job object of every command started here (see
// processtree.go). MCP_CODER_JOBOBJECTS=off runs commands without them.
var processTrees = newJobTree(windowsJobs{}, jobObjectsWanted(os.Getenv("MCP_CODER_JOBOBJECTS")))

// configureProcessGroup starts the shell suspended when job objects are on,
// so startProcessTree can put it in a job before it runs a single
// instruction: a child it spawned before that would escape the job.
func configureProcessGroup(cmd *exec.Cmd) {
	if !processTrees.enabled() {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
}

// jobObjectsOff says once, in the log, that job objects were turned off.
var jobObjectsOff sync.Once

// startProcessTree starts cmd; one configured suspended is put in a job object
// and resumed. If the resume fails, the command never ran: job objects are
// turned off and the same command starts again the plain way where it can.
func startProcessTree(cmd *exec.Cmd) error {
	suspended := cmd.SysProcAttr != nil && cmd.SysProcAttr.CreationFlags&windows.CREATE_SUSPENDED != 0
	if err := cmd.Start(); err != nil || !suspended {
		return err
	}
	err := processTrees.attach(cmd)
	if err == nil {
		return nil
	}
	_ = cmd.Wait() // attach killed it; reap it, since the caller will not
	jobObjectsOff.Do(func() {
		logger.Default().Warn().Err(err).Msg("job objects turned off for this run: a command started in one could not be resumed; commands run without them, as with MCP_CODER_JOBOBJECTS off")
	})
	fresh, ok := plainCopy(cmd)
	if !ok {
		return err
	}
	fresh.SysProcAttr.CreationFlags &^= windows.CREATE_SUSPENDED
	*cmd = *fresh
	return cmd.Start()
}

// releaseProcessTree lets go of the job of a command that was waited for.
func releaseProcessTree(cmd *exec.Cmd) { processTrees.release(cmd) }

// killProcessTree stops the shell and everything it started.
//
// Killing only the shell left grandchildren alive holding the output pipe, so
// the read blocked long after the timeout had fired. The job object reaches
// them all, a backgrounded grandchild whose shell has already exited too,
// which taskkill /T (it follows parent links) did not. taskkill stays as the
// fallback for a command that could not be put in a job.
func killProcessTree(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	if !processTrees.kill(cmd) {
		kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
		_ = kill.Run()
	}
	_ = cmd.Process.Kill()
}

// jobMembers are the processes in the command's job object, whatever their
// parent links; nil without one.
func jobMembers(cmd *exec.Cmd) []int {
	pids, _ := processTrees.pids(cmd)
	return pids
}

// straysMatter: without job objects a kill follows parent links, so what
// a broken link hid is looked for (TODO #139).
func straysMatter() bool { return !processTrees.enabled() }

// killPIDTree stops a process and what descends from it by parent links.
func killPIDTree(pid int) error {
	return exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid)).Run()
}

// windowsJobs is the job object API (jobAPI) on Windows.
type windowsJobs struct{}

// create makes a job without JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE: with it, a
// dev server an agent started on purpose (Start-Process npm run dev) died when
// the MCP server restarted, while on Unix the same process, in its own group,
// lives on (TODO #79). Jobs are ended explicitly: job_kill, a timeout, and
// KillRunningJobs at shutdown.
//
// Nor does it allow breakaway (JOB_OBJECT_LIMIT_BREAKAWAY_OK), though a
// program that asks for CREATE_BREAKAWAY_FROM_JOB then cannot have it: MSYS
// bash asks it for every child when the job allows it, so with it a job held
// its shell alone, and the queue lost the builds again (measured, TODO #229).
func (windowsJobs) create() (uintptr, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create a job object: %w", err)
	}
	return uintptr(job), nil
}

func (windowsJobs) assign(job uintptr, pid int) error {
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("open process %d: %w", pid, err)
	}
	defer func() { _ = windows.CloseHandle(process) }()
	return windows.AssignProcessToJobObject(windows.Handle(job), process)
}

// resume resumes every thread of a process started suspended: a new process
// has one, but the snapshot is the documented way to find it.
func (windowsJobs) resume(pid int) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("list threads: %w", err)
	}
	defer func() { _ = windows.CloseHandle(snapshot) }()
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	resumed := 0
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != uint32(pid) {
			continue
		}
		thread, openErr := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if openErr != nil {
			return fmt.Errorf("open thread %d: %w", entry.ThreadID, openErr)
		}
		_, resumeErr := windows.ResumeThread(thread)
		_ = windows.CloseHandle(thread)
		if resumeErr != nil {
			return fmt.Errorf("resume thread %d: %w", entry.ThreadID, resumeErr)
		}
		resumed++
	}
	if resumed == 0 {
		return fmt.Errorf("process %d has no thread to resume", pid)
	}
	return nil
}

func (windowsJobs) terminate(job uintptr) error {
	return windows.TerminateJobObject(windows.Handle(job), 1)
}

// basicAccounting is JOBOBJECT_BASIC_ACCOUNTING_INFORMATION, which x/sys does
// not define.
type basicAccounting struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

func (windowsJobs) active(job uintptr) (int, error) {
	var info basicAccounting
	if err := windows.QueryInformationJobObject(windows.Handle(job), windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return 0, err
	}
	return int(info.ActiveProcesses), nil
}

// jobObjectBasicProcessIDList is JobObjectBasicProcessIdList, the
// information class that lists a job's processes.
const jobObjectBasicProcessIDList = 3

// pids lists the processes in the job (JOBOBJECT_BASIC_PROCESS_ID_LIST: two
// counts, then the ids), asking again with room for all when the first
// answer was cut short.
func (windowsJobs) pids(job uintptr) ([]int, error) {
	head := 8 / int(unsafe.Sizeof(uintptr(0))) // the two uint32 counts, in uintptrs
	room := 256
	for range 4 {
		buf := make([]uintptr, head+room)
		err := windows.QueryInformationJobObject(windows.Handle(job), jobObjectBasicProcessIDList,
			uintptr(unsafe.Pointer(&buf[0])), uint32(len(buf))*uint32(unsafe.Sizeof(buf[0])), nil)
		counts := (*[2]uint32)(unsafe.Pointer(&buf[0]))
		assigned, listed := int(counts[0]), int(counts[1])
		if err != nil && !errors.Is(err, windows.ERROR_MORE_DATA) {
			return nil, err
		}
		if err == nil && listed >= assigned {
			out := make([]int, 0, listed)
			for _, pid := range buf[head : head+min(listed, room)] {
				out = append(out, int(pid))
			}
			return out, nil
		}
		room = max(2*room, assigned+16)
	}
	return nil, fmt.Errorf("the job's process list kept growing")
}

// peakCommit reads JOBOBJECT_EXTENDED_LIMIT_INFORMATION's PeakJobMemoryUsed:
// the most the job's processes committed at once, those that ended included
// (TODO #1378).
func (windowsJobs) peakCommit(job uintptr) (uint64, error) {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if err := windows.QueryInformationJobObject(windows.Handle(job), windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return 0, err
	}
	return uint64(info.PeakJobMemoryUsed), nil
}

func (windowsJobs) close(job uintptr) error {
	return windows.CloseHandle(windows.Handle(job))
}
