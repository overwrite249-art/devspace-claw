package slots

import (
	"fmt"
	"time"
)

// Sample is the machine at one moment.
type Sample struct {
	At time.Time
	// Free is the memory programs can have now without paging (available
	// physical memory); Total is all of it.
	Free, Total uint64
	// Commit is the commit charge, percent of the commit limit: past about
	// 95% allocations start failing whatever Free says.
	Commit float64
	// CommitFree is what is left of the commit limit, bytes (RAM and the page
	// file): what an optimistic count must still fit in (TODO #972); 0
	// unread.
	CommitFree uint64
	// CommitKnown says the commit limit was read, so CommitFree 0 is none
	// left, not unread (Iris on TODO #980, #983).
	CommitKnown bool
	// CPU is the busy share of all cores since the previous sample, percent
	// (negative: not measured yet).
	CPU float64
	// SystemDisk is the drive holding the temp folder and, here, every
	// worktree; Disks are all fixed drives.
	SystemDisk Disk
	Disks      []Disk
}

// Disk is one drive's space.
type Disk struct {
	Name        string
	Free, Total uint64
}

// Board is a one-line summary for tool replies and the chat.
func (s Sample) Board() string {
	line := fmt.Sprintf("free %.1f of %.1f GB, commit %.0f%%", float64(s.Free)/GB, float64(s.Total)/GB, s.Commit)
	if s.CPU >= 0 {
		line += fmt.Sprintf(", CPU %.0f%%", s.CPU)
	}
	if s.SystemDisk.Total > 0 {
		line += fmt.Sprintf(", %s %.0f GB free", s.SystemDisk.Name, float64(s.SystemDisk.Free)/GB)
	}
	return line
}

// Sampler reads the machine.
type Sampler interface {
	Sample() (Sample, error)
}

// History keeps the latest samples, for the page's sparkline.
type History struct {
	keep    time.Duration
	samples []Sample
}

// NewHistory keeps samples for keep.
func NewHistory(keep time.Duration) *History { return &History{keep: keep} }

// Add records s and drops what is older than keep.
func (h *History) Add(s Sample) {
	h.samples = append(h.samples, s)
	cut := 0
	for cut < len(h.samples) && s.At.Sub(h.samples[cut].At) > h.keep {
		cut++
	}
	h.samples = append(h.samples[:0], h.samples[cut:]...)
}

// Samples is a copy of what is kept, oldest first.
func (h *History) Samples() []Sample { return append([]Sample(nil), h.samples...) }
