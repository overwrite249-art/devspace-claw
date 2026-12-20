package tools

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"mcp_coder/internal/slots"
)

// The memory guard with optimistic admission (TODO #972): in optimistic mode
// it stops the newest run that only the growth share let in (Iris, Hestia),
// else the hungriest as before; a stopped command that can run again with
// no harm is asked again by itself, at the front of its class (never past the
// lead's check), and not a third time within requeueWindow.

const (
	requeueWindow = 30 * time.Minute
	requeueMost   = 2
)

var requeued = struct {
	sync.Mutex
	at map[string][]time.Time
}{at: map[string][]time.Time{}}

// StopForMemory is the guard's stop: the job stopped and, when it was asked
// again, the slot it waits as ("" when not). False when no job could be
// chosen.
func StopForMemory(isLead func(owner string) bool) (JobSummary, string, bool) {
	victim, forCheck := pickVictim(slotQueue.Load(), isLead)
	if victim == nil {
		return JobSummary{}, "", false
	}
	return stopVictim(victim, forCheck)
}

// pickVictim is the run the guard stops or freezes: in optimistic mode the
// newest run the optimistic count let in, else the hungriest; a frozen one
// never. forCheck: it goes to make room for the train's check, which came in
// on the optimistic count.
func pickVictim(q *slots.Queue, isLead func(owner string) bool) (*job, bool) {
	if q != nil && q.Rules().Lanes() {
		// Lanes (TODO #980, Iris #30808): the newest build-lane run that may
		// run again; else the hungriest, frozen first by the guard, never
		// asked again; never the merge lane.
		if victim := newestRerunnableHeavy(isLead); victim != nil {
			return victim, false
		}
		return hungriest(isLead), false
	}
	if q != nil && q.Rules().GrowthShare < 1 {
		if victim := newestOptimistic(q, isLead); victim != nil {
			return victim, false
		}
		return hungriest(isLead), leadCheckOptimistic(q, isLead)
	}
	return hungriest(isLead), false
}

// stopVictim kills the run (sparing shared servers, job.kill) and asks it
// again when it may run twice.
func stopVictim(victim *job, forCheck bool) (JobSummary, string, bool) {
	victim.mu.Lock()
	if victim.status == JobRunning {
		victim.killedBy = "the low-memory rule"
		if forCheck {
			// Not its run's fault: the train's check came in on the optimistic count (Hestia #30394).
			victim.killedBy = "the low-memory rule, to make room for the train's check"
		}
	}
	q := victim.slotQueue
	victim.mu.Unlock()
	summary := victim.summary(true)
	if !victim.kill() {
		return JobSummary{}, "", false
	}
	if q == nil {
		q = slotQueue.Load()
	}
	if q != nil {
		q.Bump(victim.owner)
	}
	return summary, requeueStopped(victim), true
}

// leadCheckOptimistic reports whether the lead's merge check is running on
// an Optimistic grant.
func leadCheckOptimistic(q *slots.Queue, isLead func(owner string) bool) bool {
	for _, j := range backgroundJobs.list() {
		j.mu.Lock()
		running, id, owner, item := j.status == JobRunning, j.slot, j.owner, j.item
		j.mu.Unlock()
		if running && id != 0 && item == mergeItem && (isLead == nil || isLead(owner)) {
			if t, ok := q.Ticket(id); ok && t.Optimistic {
				return true
			}
		}
	}
	return false
}

// newestOptimistic is the newest running slot job whose grant was
// Optimistic, the lead's merge check never; nil when none.
func newestOptimistic(q *slots.Queue, isLead func(owner string) bool) *job {
	var victim *job
	var newest time.Time
	for _, j := range backgroundJobs.list() {
		j.mu.Lock()
		running, id, owner, item, started := j.status == JobRunning, j.slot, j.owner, j.item, j.startedAt
		j.mu.Unlock()
		if !running || id == 0 || (item == mergeItem && (isLead == nil || isLead(owner))) {
			continue
		}
		if _, frozen := j.frozenSince(); frozen {
			continue
		}
		if t, ok := q.Ticket(id); ok && t.Optimistic && (victim == nil || started.After(newest)) {
			victim, newest = j, started
		}
	}
	return victim
}

// newestRerunnableHeavy is the newest running heavy slot job that is not the
// lead's merge check nor frozen and may run again with no harm (as
// requeueStopped asks it again); nil when none.
func newestRerunnableHeavy(isLead func(owner string) bool) *job {
	var victim *job
	var newest time.Time
	for _, j := range backgroundJobs.list() {
		j.mu.Lock()
		running, id, owner, item, started, class, cwd, command := j.status == JobRunning, j.slot, j.owner, j.item, j.startedAt, j.class, j.cwd, j.command
		j.mu.Unlock()
		if !running || id == 0 || class != string(slots.Heavy) || (item == mergeItem && (isLead == nil || isLead(owner))) {
			continue
		}
		if _, frozen := j.frozenSince(); frozen || !slots.Rerunnable(command) || !redirectsInside(command, cwd) {
			continue
		}
		if victim == nil || started.After(newest) {
			victim, newest = j, started
		}
	}
	return victim
}

// requeueStopped asks a stopped slot job's command again when it may run
// twice (slots.Rerunnable, its redirects inside its folder) and it hasn't
// been re-queued requeueMost times in requeueWindow; the slot's or job's id,
// "" when not.
func requeueStopped(j *job) string {
	if j == nil {
		return ""
	}
	j.mu.Lock()
	owner, cwd, command, timeout, class, item := j.owner, j.cwd, j.command, j.timeout, j.class, j.item
	j.mu.Unlock()
	if class == "" || item == mergeItem || !slots.Rerunnable(command) || !redirectsInside(command, cwd) {
		return ""
	}
	key := owner + "\x00" + cwd + "\x00" + command
	requeued.Lock()
	var recent []time.Time
	for _, at := range requeued.at[key] {
		if time.Since(at) < requeueWindow {
			recent = append(recent, at)
		}
	}
	if len(recent) >= requeueMost {
		requeued.at[key] = recent
		requeued.Unlock()
		return ""
	}
	requeued.at[key] = append(recent, time.Now())
	requeued.Unlock()
	res, out, err := startSlotBash(context.Background(), owner, cwd, currentShell(),
		BashInput{Command: command, Slot: class, Item: item, Timeout: timeout}, slots.Class(class))
	if err != nil || (res != nil && res.IsError) {
		return ""
	}
	return out.JobID
}

// redirectTarget finds a command's output redirections' files (> f, 2>> f).
var redirectTarget = regexp.MustCompile(`\d?>>?\s*("[^"]*"|'[^']*'|[^\s;|&()]+)`)

// redirectsInside reports whether every file the command redirects to is
// inside cwd (or a null device): a re-run must not write elsewhere (Hestia).
func redirectsInside(command, cwd string) bool {
	root := filepath.Clean(cwd)
	for _, m := range redirectTarget.FindAllStringSubmatch(command, -1) {
		target := strings.Trim(m[1], `"'`)
		switch low := strings.ToLower(target); {
		case target == "" || strings.HasPrefix(target, "&"):
			continue // >&2
		case low == "/dev/null" || low == "nul":
			continue
		case strings.ContainsAny(target, "$`"):
			return false
		}
		if len(target) >= 3 && target[0] == '/' && target[2] == '/' && unicode.IsLetter(rune(target[1])) {
			target = string(target[1]) + ":" + target[2:] // Git Bash's /c/x is C:/x
		} else if strings.HasPrefix(target, "/") || strings.HasPrefix(target, "\\") {
			if filepath.VolumeName(root) != "" {
				return false // rooted, no drive: not the run's folder
			}
		}
		p := filepath.FromSlash(target)
		if !filepath.IsAbs(p) {
			p = filepath.Join(root, p)
		}
		rel, err := filepath.Rel(root, filepath.Clean(p))
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return false
		}
	}
	return true
}
