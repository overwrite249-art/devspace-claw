package tools

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mcp_coder/internal/slots"
)

// Freeze before kill (Hestia #30360, TODO #973): the memory guard suspends
// the run it picked (StopForMemory's choice) instead of killing it, and
// pushes its pages out, so free memory comes back now and no work is lost;
// the queue holds new grants meanwhile and says when to resume it or kill it
// after all. The processes are the slot job's own (its job object's members,
// read again on every look so one started since is frozen too, Iris), never
// a server other builds share (mspdbsrv, vctip, sccache, conhost: Hestia), on
// a freeze as on a kill. A run frozen twice in freezeWindow is killed the
// third time; at most maxFrozen are frozen at once.

const (
	freezeWindow = 30 * time.Minute
	freezeMost   = 2 // freezes in freezeWindow before a kill instead
	maxFrozen    = 2
	stallFor     = 30 * time.Second
)

// sharedServers are processes other builds share, which a job may hold
// because it started them first: never frozen or killed with it.
var sharedServers = map[string]bool{"mspdbsrv.exe": true, "vctip.exe": true, "sccache.exe": true,
	"conhost.exe": true, "mspdbsrv": true, "sccache": true}

// procOps are the process calls a freeze needs (freeze_windows.go,
// freeze_unix.go; a fake in the tests).
type procOps interface {
	members(j *job) []int // the job's processes now; nil: the whole group (Unix)
	image(pid int) string // its executable's file name, lower case
	suspend(j *job, pid int) error
	resume(j *job, pid int) error
	trim(pid int)                                  // push its pages out (EmptyWorkingSet)
	cpu(j *job) (time.Duration, bool)              // the job's CPU time so far
	killSparing(j *job, spare func(int) bool) bool // end its processes but those
}

var procs procOps = platformProcs()

// freezeOff turns the freeze off (slots.freeze = off): the guard kills as
// before (TODO #973).
var freezeOff atomic.Bool

// SetFreeze turns freezing on or off (the server's live slots.freeze).
func SetFreeze(on bool) { freezeOff.Store(!on) }

// FreezeOn reports whether the guard freezes before it kills.
func FreezeOn() bool { return !freezeOff.Load() }

var frozenJobs = struct {
	sync.Mutex
	at    map[*job]time.Time    // frozen since
	pids  map[*job]map[int]bool // the processes frozen
	times map[string][]time.Time
	cpu   map[*job]cpuMark // the other runs' CPU, for the stall check
}{at: map[*job]time.Time{}, pids: map[*job]map[int]bool{}, times: map[string][]time.Time{}, cpu: map[*job]cpuMark{}}

type cpuMark struct {
	cpu   time.Duration
	since time.Time
}

// spareShared reports whether pid is a shared server.
func spareShared(pid int) bool { return sharedServers[procs.image(pid)] }

// isFrozen reports whether the job is frozen now.
func (j *job) frozenSince() (time.Time, bool) {
	frozenJobs.Lock()
	defer frozenJobs.Unlock()
	at, ok := frozenJobs.at[j]
	return at, ok
}

// FreezeForMemory is the guard's answer to low memory: the run
// StopForMemory would stop is frozen instead, unless it was frozen
// freezeMost times in freezeWindow or maxFrozen are frozen already (then the
// oldest frozen one is killed); what it did, said for the room. False when
// there was nothing to do.
func FreezeForMemory(isLead func(owner string) bool) (string, bool) {
	q := slotQueue.Load()
	if q == nil {
		return "", false
	}
	if ids := q.Frozen(); len(ids) >= maxFrozen {
		return KillFrozen(ids[0], fmt.Sprintf("memory still low with %d runs frozen", len(ids)))
	}
	victim, forCheck := pickVictim(q, isLead)
	if victim == nil {
		return "", false
	}
	victim.mu.Lock()
	owner, command, id, mem := victim.owner, victim.command, victim.slot, victim.mem
	victim.mu.Unlock()
	key := owner + "\x00" + command
	frozenJobs.Lock()
	var recent []time.Time
	for _, at := range frozenJobs.times[key] {
		if time.Since(at) < freezeWindow {
			recent = append(recent, at)
		}
	}
	again := len(recent) >= freezeMost
	if !again {
		frozenJobs.times[key] = append(recent, time.Now())
	}
	frozenJobs.Unlock()
	if again || id == 0 {
		summary, requeue, ok := stopVictim(victim, forCheck)
		return stoppedLine(summary, requeue, "frozen twice in 30 min already"), ok
	}
	freezeJob(victim)
	q.Freeze(id, mem)
	return fmt.Sprintf("froze %s's %s (%d MB, in %s: %s)%s: its processes are paused and paged out, nothing new starts until it resumes (free memory back, two samples), and it is stopped after %s frozen",
		slotName(owner), jobWhat(victim), mem/slots.MB, codeSpan(shortFolder(victim.cwd)), codeSpan(clipCommand(command)), checkCause(forCheck), q.Rules().FreezeFor), true
}

// freezeJob suspends the job's processes but the shared servers, and trims
// them; a process that joined since the last look is frozen too.
func freezeJob(j *job) {
	frozenJobs.Lock()
	if _, ok := frozenJobs.at[j]; !ok {
		frozenJobs.at[j] = time.Now()
		frozenJobs.pids[j] = map[int]bool{}
	}
	done := frozenJobs.pids[j]
	frozenJobs.Unlock()
	pids := procs.members(j)
	if pids == nil {
		pids = []int{0} // the whole group
	}
	for _, pid := range pids {
		if done[pid] || (pid != 0 && spareShared(pid)) {
			continue
		}
		if procs.suspend(j, pid) == nil {
			procs.trim(pid)
			frozenJobs.Lock()
			done[pid] = true
			frozenJobs.Unlock()
		}
	}
}

// RefreezeFrozen freezes what joined the frozen jobs since (ninja started a
// cl between the list and the suspend, Iris): every sample.
func RefreezeFrozen() {
	frozenJobs.Lock()
	var jobs []*job
	for j := range frozenJobs.at {
		jobs = append(jobs, j)
	}
	frozenJobs.Unlock()
	for _, j := range jobs {
		if j.running() {
			freezeJob(j)
		}
	}
}

// ThawFrozen resumes the frozen slot id's processes, gives its timeout the
// time it was frozen, and lets the queue grant again; for the room.
func ThawFrozen(id int, why string) string {
	j := slotJob(id)
	if q := slotQueue.Load(); q != nil {
		defer q.Thaw(id)
	}
	if j == nil {
		return ""
	}
	since := thawJob(j)
	return fmt.Sprintf("resumed %s's %s after %s frozen (%s)", slotName(j.owner), jobWhat(j), since.Round(time.Second), why)
}

// thawJob resumes the job's frozen processes and extends its timeout by the
// time it was frozen; how long that was.
func thawJob(j *job) time.Duration {
	frozenJobs.Lock()
	at, ok := frozenJobs.at[j]
	pids := frozenJobs.pids[j]
	delete(frozenJobs.at, j)
	delete(frozenJobs.pids, j)
	frozenJobs.Unlock()
	if !ok {
		return 0
	}
	for pid := range pids {
		_ = procs.resume(j, pid)
	}
	since := time.Since(at)
	select {
	case j.extend <- since:
	default:
	}
	return since
}

// KillFrozen ends the freeze of slot id the other way: the run is stopped
// (sparing the shared servers) and asked again when it may run twice; for
// the room.
func KillFrozen(id int, why string) (string, bool) {
	j := slotJob(id)
	if q := slotQueue.Load(); q != nil {
		defer q.Thaw(id)
	}
	if j == nil {
		return "", false
	}
	thawJob(j) // a frozen process can't take its kill on every system; and its pipes must drain
	summary, requeue, ok := stopVictim(j, false)
	return stoppedLine(summary, requeue, why), ok
}

// FrozenStalled is a frozen slot whose freeze holds another run up: one
// running, not frozen, with no CPU time for stallFor (a lock the frozen run
// holds: ccache's, git's index.lock, a test's session lock; Iris); 0 when
// none or none is frozen.
func FrozenStalled() int {
	q := slotQueue.Load()
	if q == nil {
		return 0
	}
	ids := q.Frozen()
	if len(ids) == 0 {
		frozenJobs.Lock()
		clear(frozenJobs.cpu)
		frozenJobs.Unlock()
		return 0
	}
	now := time.Now()
	stalled := false
	for _, j := range backgroundJobs.list() {
		if !j.running() {
			continue
		}
		if _, frozen := j.frozenSince(); frozen {
			continue
		}
		cpu, ok := procs.cpu(j)
		if !ok {
			continue
		}
		frozenJobs.Lock()
		mark, seen := frozenJobs.cpu[j]
		if !seen || cpu > mark.cpu {
			frozenJobs.cpu[j] = cpuMark{cpu: cpu, since: now}
		} else if now.Sub(mark.since) >= stallFor {
			stalled = true
		}
		frozenJobs.Unlock()
	}
	if !stalled {
		return 0
	}
	return ids[len(ids)-1] // the newest frozen: the likeliest to hold what the others wait for
}

// slotJob is the running job of slot id; nil when none.
func slotJob(id int) *job {
	for _, j := range backgroundJobs.list() {
		j.mu.Lock()
		slot := j.slot
		j.mu.Unlock()
		if slot == id && j.running() {
			return j
		}
	}
	return nil
}

func jobWhat(j *job) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return strings.TrimSpace(j.id + ", " + strings.TrimSpace(j.class+" "+j.item))
}

func checkCause(forCheck bool) string {
	if forCheck {
		return " to make room for the train's check, not for anything it did"
	}
	return ""
}

// stoppedLine says a stop for the room.
func stoppedLine(s JobSummary, requeue, why string) string {
	again := "it is not restarted; start it again with bash {slot} when it is safe to run again: it goes first in the queue"
	if requeue != "" {
		again = fmt.Sprintf("asked again as %s, first in its class (job_kill {\"jobId\":%q} drops it)", requeue, requeue)
	}
	return fmt.Sprintf("stopped %s's %s (%d MB, in %s: %s; %s): %s",
		slotName(s.Owner), s.JobID, s.MemoryBytes/slots.MB, codeSpan(s.Folder), codeSpan(clipCommand(s.Command)), why, again)
}
