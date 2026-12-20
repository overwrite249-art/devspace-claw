//go:build windows

package slots

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// x/sys does not wrap these two.
var (
	kernel32                 = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemoryStatusEx = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetSystemTimes       = kernel32.NewProc("GetSystemTimes")
)

// memoryStatusEx is MEMORYSTATUSEX.
type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

// othersEvery is how often the drives other than the system one are read.
const othersEvery = time.Minute

// SystemSampler reads this machine.
type SystemSampler struct {
	mu          sync.Mutex
	idle, busy  uint64
	haveTimes   bool
	systemDrive string
	// folders name the other drives to read (the roots', the state
	// folder's), once a minute rather than on every sample: a USB disk
	// counts as fixed, and a query every 8 s kept it from sleeping; drives
	// nothing of the server's is on are not read at all (TODO #88).
	folders    func() []string
	others     []Disk
	othersRead time.Time
}

// NewSystemSampler reads memory, commit, CPU, the system drive and, once a
// minute, the drives folders name (nil: none).
func NewSystemSampler(folders func() []string) *SystemSampler {
	drive := strings.ToUpper(strings.TrimSpace(os.Getenv("SystemDrive")))
	if drive == "" {
		drive = "C:"
	}
	return &SystemSampler{systemDrive: drive, folders: folders}
}

// Sample reads the machine now.
func (s *SystemSampler) Sample() (Sample, error) {
	out := Sample{At: time.Now(), CPU: -1}
	mem := memoryStatusEx{Length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	if ok, _, err := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&mem))); ok == 0 {
		return out, fmt.Errorf("read memory: %w", err)
	}
	out.Free, out.Total = mem.AvailPhys, mem.TotalPhys
	// The page file fields are the commit limit and what is left of it.
	if mem.TotalPageFile > 0 {
		out.Commit = 100 * float64(mem.TotalPageFile-mem.AvailPageFile) / float64(mem.TotalPageFile)
		out.CommitFree, out.CommitKnown = mem.AvailPageFile, true
	}
	out.CPU = s.cpu()
	if d, ok := diskSpace(s.systemDrive); ok {
		out.SystemDisk = d
		out.Disks = append(out.Disks, d)
	}
	out.Disks = append(out.Disks, s.otherDisks(out.At)...)
	return out, nil
}

// otherDisks are the drives of the folders, other than the system one, read
// at most once a minute.
func (s *SystemSampler) otherDisks(now time.Time) []Disk {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.folders == nil || (!s.othersRead.IsZero() && now.Sub(s.othersRead) < othersEvery) {
		return s.others
	}
	s.othersRead = now
	s.others = nil
	for _, name := range driveNames(s.folders(), s.systemDrive) {
		if d, ok := diskSpace(name); ok {
			s.others = append(s.others, d)
		}
	}
	return s.others
}

// driveNames are the drive letters (C:) of folders, each once, without
// skip; a share (\\host\x) is not a drive.
func driveNames(folders []string, skip string) []string {
	seen := map[string]bool{strings.ToUpper(skip): true}
	var out []string
	for _, f := range folders {
		v := strings.ToUpper(filepath.VolumeName(f))
		if len(v) != 2 || v[1] != ':' || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// diskSpace reads one drive's free space.
func diskSpace(name string) (Disk, bool) {
	root, err := windows.UTF16PtrFromString(name + "\\")
	if err != nil {
		return Disk{}, false
	}
	var avail, total, free uint64
	if windows.GetDiskFreeSpaceEx(root, &avail, &total, &free) != nil {
		return Disk{}, false
	}
	return Disk{Name: name, Free: avail, Total: total}, true
}

// cpu is the busy share since the previous call, from the system's idle,
// kernel (which includes idle) and user times.
func (s *SystemSampler) cpu() float64 {
	var idle, kernel, user windows.Filetime
	if ok, _, _ := procGetSystemTimes.Call(uintptr(unsafe.Pointer(&idle)), uintptr(unsafe.Pointer(&kernel)), uintptr(unsafe.Pointer(&user))); ok == 0 {
		return -1
	}
	ticks := func(f windows.Filetime) uint64 { return uint64(f.HighDateTime)<<32 | uint64(f.LowDateTime) }
	i, total := ticks(idle), ticks(kernel)+ticks(user)
	s.mu.Lock()
	defer s.mu.Unlock()
	prevIdle, prevBusy, had := s.idle, s.busy, s.haveTimes
	s.idle, s.busy, s.haveTimes = i, total, true
	if !had || total <= prevBusy {
		return -1
	}
	span := total - prevBusy
	return 100 * (1 - float64(i-prevIdle)/float64(span))
}
