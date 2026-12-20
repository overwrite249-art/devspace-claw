//go:build linux

package slots

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// SystemSampler reads this machine.
type SystemSampler struct {
	mu         sync.Mutex
	idle, busy uint64
	haveTimes  bool
}

// NewSystemSampler reads memory, commit, CPU and the root file system;
// folders is not used here (one file system holds them, as a rule).
func NewSystemSampler(func() []string) *SystemSampler { return &SystemSampler{} }

// Sample reads the machine now.
func (s *SystemSampler) Sample() (Sample, error) {
	out := Sample{At: time.Now(), CPU: -1}
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return out, fmt.Errorf("read memory: %w", err)
	}
	kb := parseMeminfo(data)
	out.Free, out.Total = kb["MemAvailable"]<<10, kb["MemTotal"]<<10
	if limit := kb["CommitLimit"]; limit > 0 {
		out.Commit = 100 * float64(kb["Committed_AS"]) / float64(limit)
		out.CommitKnown = true
		if used := kb["Committed_AS"]; used < limit {
			out.CommitFree = (limit - used) << 10
		}
	}
	out.CPU = s.cpu()
	var fs syscall.Statfs_t
	if syscall.Statfs("/", &fs) == nil {
		out.SystemDisk = Disk{Name: "/", Free: fs.Bavail * uint64(fs.Bsize), Total: fs.Blocks * uint64(fs.Bsize)}
		out.Disks = []Disk{out.SystemDisk}
	}
	return out, nil
}

// parseMeminfo reads /proc/meminfo's "Name:   123 kB" lines.
func parseMeminfo(data []byte) map[string]uint64 {
	out := map[string]uint64{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			continue
		}
		if n, err := strconv.ParseUint(fields[0], 10, 64); err == nil {
			out[name] = n
		}
	}
	return out
}

// cpu is the busy share since the previous call, from /proc/stat's first line.
func (s *SystemSampler) cpu() float64 {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return -1
	}
	line, _, _ := strings.Cut(string(data), "\n")
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return -1
	}
	var total, idle uint64
	for i, f := range fields[1:] {
		n, _ := strconv.ParseUint(f, 10, 64)
		total += n
		if i == 3 || i == 4 { // idle, iowait
			idle += n
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prevIdle, prevTotal, had := s.idle, s.busy, s.haveTimes
	s.idle, s.busy, s.haveTimes = idle, total, true
	if !had || total <= prevTotal {
		return -1
	}
	return 100 * (1 - float64(idle-prevIdle)/float64(total-prevTotal))
}
