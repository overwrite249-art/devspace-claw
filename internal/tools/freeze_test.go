package tools

import (
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeProcs records a freeze's process calls.
type fakeProcs struct {
	mu                 sync.Mutex
	members            map[*job][]int
	images             map[int]string
	suspended, resumed []int
	trimmed            []int
	cpuOf              map[*job]time.Duration
	spared             bool
}

func (f *fakeProcs) list(j *job) []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.members[j])
}
func (f *fakeProcs) image(pid int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.images[pid]
}
func (f *fakeProcs) suspend(_ *job, pid int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.suspended = append(f.suspended, pid)
	return nil
}
func (f *fakeProcs) resume(_ *job, pid int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resumed = append(f.resumed, pid)
	return nil
}
func (f *fakeProcs) trim(pid int) { f.mu.Lock(); f.trimmed = append(f.trimmed, pid); f.mu.Unlock() }
func (f *fakeProcs) cpu(j *job) (time.Duration, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.cpuOf[j]
	return d, ok
}
func (f *fakeProcs) killSparing(j *job, spare func(int) bool) bool {
	for _, pid := range f.list(j) {
		if spare(pid) {
			f.mu.Lock()
			f.spared = true
			f.mu.Unlock()
			return true
		}
	}
	return false
}

type fakeMembers struct{ *fakeProcs }

func (f fakeMembers) members(j *job) []int { return f.list(j) }

// onlyHungry makes j the one job holding memory, so the guard picks it
// whatever other tests left running.
func onlyHungry(t *testing.T, j *job) {
	t.Helper()
	jobMemoryOf = func(cmd *exec.Cmd) (uint64, bool) {
		if cmd == j.cmd {
			return 1 << 30, true
		}
		return 0, true
	}
	t.Cleanup(func() { jobMemoryOf = jobMemory })
}

func withFakeProcs(t *testing.T) *fakeProcs {
	t.Helper()
	f := &fakeProcs{members: map[*job][]int{}, images: map[int]string{}, cpuOf: map[*job]time.Duration{}}
	old := procs
	procs = fakeMembers{f}
	t.Cleanup(func() {
		procs = old
		frozenJobs.Lock()
		clear(frozenJobs.at)
		clear(frozenJobs.pids)
		clear(frozenJobs.times)
		clear(frozenJobs.cpu)
		frozenJobs.Unlock()
	})
	return f
}

// The freeze pauses the job's own processes but a shared server, trims them,
// freezes one that joined since, and the thaw resumes them all and gives the
// timeout the time back (Hestia, Iris on TODO #973).
func TestAFreezePausesTheJobButItsSharedServers(t *testing.T) {
	q, _ := withSlots(t)
	f := withFakeProcs(t)
	out := slotBash(t, "Athena", "sleep 20", "heavy")
	j, _ := backgroundJobs.lookup(out.JobID)
	t.Cleanup(func() { j.kill(); <-j.done })
	onlyHungry(t, j)
	f.members[j] = []int{100, 101, 102}
	f.images = map[int]string{100: "ninja.exe", 101: "mspdbsrv.exe", 102: "cl.exe"}
	line, ok := FreezeForMemory(nil)
	if !ok || !strings.Contains(line, "froze Athena's") {
		t.Fatalf("FreezeForMemory: %q %v", line, ok)
	}
	if !slices.Equal(f.suspended, []int{100, 102}) || !slices.Equal(f.trimmed, []int{100, 102}) {
		t.Errorf("suspended %v trimmed %v, want 100 and 102: never mspdbsrv", f.suspended, f.trimmed)
	}
	if ids := q.Frozen(); len(ids) != 1 {
		t.Fatalf("the queue's frozen: %v", ids)
	}
	f.mu.Lock()
	f.members[j] = append(f.members[j], 103) // ninja started a cl since
	f.images[103] = "cl.exe"
	f.mu.Unlock()
	RefreezeFrozen()
	if !slices.Contains(f.suspended, 103) {
		t.Errorf("the newcomer 103 not frozen: %v", f.suspended)
	}
	id := q.Frozen()[0]
	if line := ThawFrozen(id, "memory back"); !strings.Contains(line, "resumed Athena's") {
		t.Errorf("thaw: %q", line)
	}
	slices.Sort(f.resumed)
	if !slices.Equal(f.resumed, []int{100, 102, 103}) {
		t.Errorf("resumed %v", f.resumed)
	}
	if len(q.Frozen()) != 0 {
		t.Error("still frozen in the queue")
	}
	// supervise takes the extension on its own goroutine: give it the time a
	// loaded machine needs (make check's race run flaked here, TODO #996).
	waitFor(t, "supervise to take the timeout's extension", func() bool { return len(j.extend) == 0 })
}

// A run frozen twice in 30 min is stopped the third time; a kill spares the
// shared server.
func TestTheThirdFreezeIsAKill(t *testing.T) {
	withSlots(t)
	f := withFakeProcs(t)
	out := slotBash(t, "Athena", "sleep 20", "heavy")
	j, _ := backgroundJobs.lookup(out.JobID)
	onlyHungry(t, j)
	f.members[j] = []int{100, 101}
	f.images = map[int]string{100: "cl.exe", 101: "mspdbsrv.exe"}
	for range 2 {
		if line, ok := FreezeForMemory(nil); !ok || !strings.Contains(line, "froze") {
			t.Fatalf("freeze: %q", line)
		}
		thawJob(j)
		slotQueue.Load().Thaw(slotQueue.Load().Frozen()[0])
	}
	line, ok := FreezeForMemory(nil)
	if !ok || !strings.Contains(line, "stopped Athena's") || !strings.Contains(line, "frozen twice in 30 min") {
		t.Fatalf("the third: %q %v", line, ok)
	}
	<-j.done
	if !f.spared {
		t.Error("the kill took the shared server's job down whole")
	}
}

// A frozen run that holds another up (no CPU for 30 s) is found.
func TestAFrozenRunThatStallsAnotherIsFound(t *testing.T) {
	q, _ := withSlots(t)
	f := withFakeProcs(t)
	frozen := slotBash(t, "Athena", "sleep 20", "heavy")
	fj, _ := backgroundJobs.lookup(frozen.JobID)
	other := startJobAs(t, "Boreas", "sleep 20")
	t.Cleanup(func() { fj.kill(); other.kill(); <-fj.done; <-other.done })
	onlyHungry(t, fj)
	f.members[fj] = []int{100}
	f.cpuOf[other] = time.Second
	if _, ok := FreezeForMemory(nil); !ok {
		t.Fatal("no freeze")
	}
	if id := FrozenStalled(); id != 0 {
		t.Fatalf("at once: %d", id)
	}
	frozenJobs.Lock()
	m := frozenJobs.cpu[other]
	m.since = m.since.Add(-31 * time.Second)
	frozenJobs.cpu[other] = m
	frozenJobs.Unlock()
	if id := FrozenStalled(); id != q.Frozen()[0] {
		t.Errorf("after 31 s without CPU: %d, want the frozen %v", id, q.Frozen())
	}
}
