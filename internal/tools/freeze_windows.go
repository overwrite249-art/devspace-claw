//go:build windows

package tools

import (
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The process calls of a freeze on Windows (TODO #973): the slot job's job
// object members; NtSuspendProcess / NtResumeProcess (ntdll, no new dep);
// SetProcessWorkingSetSize(-1, -1), which empties the working set, so the
// pages go to the page file now; the job's CPU time from its accounting.

var (
	ntdll             = windows.NewLazySystemDLL("ntdll.dll")
	ntSuspendProcess  = ntdll.NewProc("NtSuspendProcess")
	ntResumeProcess   = ntdll.NewProc("NtResumeProcess")
	kernel32Freeze    = windows.NewLazySystemDLL("kernel32.dll")
	setWorkingSetSize = kernel32Freeze.NewProc("SetProcessWorkingSetSize")
)

type windowsProcs struct{}

func platformProcs() procOps { return windowsProcs{} }

func (windowsProcs) members(j *job) []int {
	pids, ok := processTrees.pids(j.cmd)
	if !ok {
		return []int{} // no job object: nothing to freeze by member
	}
	return pids
}

func (windowsProcs) image(pid int) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer func() { _ = windows.CloseHandle(h) }()
	buf := make([]uint16, windows.MAX_PATH)
	n := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &n); err != nil {
		return ""
	}
	return strings.ToLower(filepath.Base(windows.UTF16ToString(buf[:n])))
}

func ntCall(proc *windows.LazyProc, pid int, access uint32) error {
	h, err := windows.OpenProcess(access, false, uint32(pid))
	if err != nil {
		return err
	}
	defer func() { _ = windows.CloseHandle(h) }()
	if status, _, _ := proc.Call(uintptr(h)); status != 0 {
		return windows.NTStatus(status)
	}
	return nil
}

func (windowsProcs) suspend(_ *job, pid int) error {
	return ntCall(ntSuspendProcess, pid, windows.PROCESS_SUSPEND_RESUME)
}

func (windowsProcs) resume(_ *job, pid int) error {
	return ntCall(ntResumeProcess, pid, windows.PROCESS_SUSPEND_RESUME)
}

func (windowsProcs) trim(pid int) {
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_QUERY_INFORMATION, false, uint32(pid))
	if err != nil {
		return
	}
	defer func() { _ = windows.CloseHandle(h) }()
	none := ^uintptr(0) // (SIZE_T)-1 both: empty the working set
	_, _, _ = setWorkingSetSize.Call(uintptr(h), none, none)
}

func (windowsProcs) cpu(j *job) (time.Duration, bool) {
	return processTrees.cpu(j.cmd)
}

func (windowsProcs) killSparing(j *job, spare func(int) bool) bool {
	pids, ok := processTrees.pids(j.cmd)
	if !ok {
		return false
	}
	shared := false
	for _, pid := range pids {
		if spare(pid) {
			shared = true
		}
	}
	if !shared {
		return false // the whole job goes, as before
	}
	for _, pid := range pids {
		if spare(pid) {
			continue
		}
		if h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid)); err == nil {
			_ = windows.TerminateProcess(h, 1)
			_ = windows.CloseHandle(h)
		}
	}
	return true
}

// cpu is the job's user and kernel time (JOBOBJECT_BASIC_ACCOUNTING_INFORMATION,
// 100 ns units).
func (windowsJobs) cpu(job uintptr) (time.Duration, error) {
	var info basicAccounting
	if err := windows.QueryInformationJobObject(windows.Handle(job), windows.JobObjectBasicAccountingInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return 0, err
	}
	return time.Duration(info.TotalUserTime+info.TotalKernelTime) * 100, nil
}
