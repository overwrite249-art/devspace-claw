//go:build windows

package tools

import (
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

// x/sys does not wrap GetProcessMemoryInfo; psapi.dll has it on every
// supported Windows.
var procGetProcessMemoryInfo = windows.NewLazySystemDLL("psapi.dll").NewProc("GetProcessMemoryInfo")

// processMemoryCounters is PROCESS_MEMORY_COUNTERS.
type processMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

// jobMemory sums the working sets of the job's processes: those in its job
// object, or without one the shell and every process descended from it,
// found by the parent links of a process snapshot. Parent links break under
// MSYS bash (a fork and exec's middle process ends), and a running build
// read as 10 MB (TODO #229); the job object holds them all. False when the
// shell has ended or cannot be read.
func jobMemory(cmd *exec.Cmd) (uint64, bool) {
	if cmd == nil || cmd.Process == nil || procGetProcessMemoryInfo.Find() != nil {
		return 0, false
	}
	if members := jobMembers(cmd); len(members) > 0 {
		return membersMemory(cmd.Process.Pid, members, windowsProcess)
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return 0, false
	}
	defer func() { _ = windows.CloseHandle(snapshot) }()
	children := map[int][]int{}
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		parent, pid := int(entry.ParentProcessID), int(entry.ProcessID)
		if pid != parent { // the idle process is its own parent
			children[parent] = append(children[parent], pid)
		}
	}
	return treeMemory(cmd.Process.Pid, children, windowsProcess)
}

// jobCommit is the job's commit charge now and at most: the private bytes of
// the processes in its job object (PROCESS_MEMORY_COUNTERS.PagefileUsage is
// a process's commit charge, not its use of the page file: Iris q2 on TODO
// #1378), and the job's own peak, which counts processes that already ended;
// false without a job object.
func jobCommit(cmd *exec.Cmd) (now, peak uint64, ok bool) {
	if cmd == nil || cmd.Process == nil || procGetProcessMemoryInfo.Find() != nil {
		return 0, 0, false
	}
	members := jobMembers(cmd)
	peak, inJob := processTrees.peakCommit(cmd)
	if len(members) == 0 && !inJob {
		return 0, 0, false
	}
	for _, pid := range members {
		if c, read := processCommit(pid); read {
			now += c
		}
	}
	return now, max(peak, now), true
}

// jobCommitPeak is the job object's commit peak (ended processes included);
// false without one.
func jobCommitPeak(cmd *exec.Cmd) (uint64, bool) {
	if cmd == nil {
		return 0, false
	}
	return processTrees.peakCommit(cmd)
}

// processCommit reads one process's commit charge (private bytes).
func processCommit(pid int) (uint64, bool) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0, false
	}
	defer func() { _ = windows.CloseHandle(process) }()
	counters := processMemoryCounters{CB: uint32(unsafe.Sizeof(processMemoryCounters{}))}
	if ok, _, _ := procGetProcessMemoryInfo.Call(uintptr(process), uintptr(unsafe.Pointer(&counters)), uintptr(counters.CB)); ok == 0 {
		return 0, false
	}
	return uint64(counters.PagefileUsage), true
}

// readProcessInfo reads one process for a build cache's compilers (TODO #133).
func readProcessInfo(pid int) (int64, uint64, bool) {
	if procGetProcessMemoryInfo.Find() != nil {
		return 0, 0, false
	}
	return windowsProcess(pid)
}

// windowsProcess reads a process's creation time and working set.
func windowsProcess(pid int) (int64, uint64, bool) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0, 0, false
	}
	defer func() { _ = windows.CloseHandle(process) }()
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(process, &created, &exited, &kernel, &user) != nil {
		return 0, 0, false
	}
	counters := processMemoryCounters{CB: uint32(unsafe.Sizeof(processMemoryCounters{}))}
	if ok, _, _ := procGetProcessMemoryInfo.Call(uintptr(process), uintptr(unsafe.Pointer(&counters)), uintptr(counters.CB)); ok == 0 {
		return 0, 0, false
	}
	return created.Nanoseconds(), uint64(counters.WorkingSetSize), true
}
