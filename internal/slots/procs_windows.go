//go:build windows

package slots

import (
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// processCommandLineInformation asks NtQueryInformationProcess for a
// process's command line (Windows 8.1 and later).
const processCommandLineInformation = 60

var procNtQueryInformationProcess = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtQueryInformationProcess")

// ListProcesses reads the process table: every process, with its parent,
// start time and, where this user may read it, its command line.
func ListProcesses() ([]Proc, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = windows.CloseHandle(snapshot) }()
	var out []Proc
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		name := strings.ToLower(windows.UTF16ToString(entry.ExeFile[:]))
		p := Proc{PID: int(entry.ProcessID), PPID: int(entry.ParentProcessID), Name: strings.TrimSuffix(name, ".exe")}
		if builders[p.Name] || p.Name == "rustc" || p.Name == "clippy-driver" {
			p.Start, p.Command = processDetails(entry.ProcessID)
		} else {
			p.Start = processStartTime(entry.ProcessID)
		}
		out = append(out, p)
	}
	return out, nil
}

// processStartTime is when pid started; zero when it cannot be read.
func processStartTime(pid uint32) time.Time {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return time.Time{}
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return time.Time{}
	}
	return time.Unix(0, created.Nanoseconds())
}

// ProcessCommandLine is pid's command line, empty where this user may not
// read it: a test tells its own process from other agents' of the same name.
func ProcessCommandLine(pid int) string {
	_, command := processDetails(uint32(pid))
	return command
}

// processDetails is pid's start time and command line.
func processDetails(pid uint32) (time.Time, string) {
	if pid == 0 {
		return time.Time{}, ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return time.Time{}, ""
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var start time.Time
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) == nil {
		start = time.Unix(0, created.Nanoseconds())
	}
	buf := make([]byte, 8192)
	for {
		var n uint32
		status, _, _ := procNtQueryInformationProcess.Call(uintptr(h), processCommandLineInformation,
			uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&n)))
		const statusInfoLengthMismatch = 0xC0000004
		if status == statusInfoLengthMismatch && int(n) > len(buf) && n < 1<<20 {
			buf = make([]byte, n)
			continue
		}
		if status != 0 {
			return start, ""
		}
		// The answer is a UNICODE_STRING whose buffer follows it.
		us := (*windows.NTUnicodeString)(unsafe.Pointer(&buf[0]))
		return start, us.String()
	}
}
