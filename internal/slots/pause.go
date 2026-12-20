package slots

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Pass is what may still start while the queue is paused (Pause, Mike
// #43424, TODO #1308): runs of these agents, for these items ("#1297"), or
// these runs by their slot ("slot_57") or job id ("job_12"). Quiet runs and
// the lead's always pass; every other run, light or heavy, waits.
type Pass struct {
	Agents, Items, Runs []string
	// For is how long the pause lasts, from a word "30m" or "2h" (at most
	// a day); zero: until resumed.
	For time.Duration
}

// ParsePass reads a pass list once, when the pause is asked: names, #items
// and slot or job ids, separated by commas or spaces ("Demeter, #1297,
// slot_57"); an item may be written without its #; "30m" or "2h" is how
// long the pause lasts. A word of none of these
// forms ("#12x", "slot_x") is refused with the reason (Iris p3).
func ParsePass(text string) (Pass, error) {
	var p Pass
	for _, w := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ';' || unicode.IsSpace(r) }) {
		low := strings.ToLower(w)
		switch {
		case low == "off" || low == "on":
			return Pass{}, fmt.Errorf("pass: %q stands alone: pause \"off\" resumes, \"on\" pauses with no one named", w)
		case strings.HasPrefix(w, "#"):
			if !isNumber(w[1:]) {
				return Pass{}, fmt.Errorf("pass: %q is not an item: write #1297", w)
			}
			p.Items = append(p.Items, w)
		case isNumber(w):
			p.Items = append(p.Items, "#"+w)
		case len(w) > 1 && isNumber(w[:len(w)-1]) && (low[len(w)-1] == 'm' || low[len(w)-1] == 'h'):
			n, _ := strconv.Atoi(w[:len(w)-1])
			d := time.Duration(n) * time.Minute
			if low[len(w)-1] == 'h' {
				d = time.Duration(n) * time.Hour
			}
			if d <= 0 || d > 24*time.Hour {
				return Pass{}, fmt.Errorf("pass: %q: a pause lasts from 1m to 24h", w)
			}
			p.For = d
		case strings.HasPrefix(low, "slot_"), strings.HasPrefix(low, "job_"):
			if _, n, _ := strings.Cut(low, "_"); !isNumber(n) {
				return Pass{}, fmt.Errorf("pass: %q is not a run: write slot_57 or job_12", w)
			}
			p.Runs = append(p.Runs, low)
		case isName(w):
			p.Agents = append(p.Agents, w)
		default:
			return Pass{}, fmt.Errorf("pass: %q is neither an agent's name, an item (#1297) nor a run (slot_57, job_12)", w)
		}
	}
	return p, nil
}

func isNumber(w string) bool {
	if w == "" {
		return false
	}
	for _, r := range w {
		if r < '0' || r > '9' {
			return false
		}
	}
	_, err := strconv.Atoi(w)
	return err == nil
}

func isName(w string) bool {
	for _, r := range w {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' && r != '.' {
			return false
		}
	}
	return w != ""
}

// String says the pass as the board and the runs that wait read it:
// "quiet runs, the lead's, Demeter, #1297 and slot_57".
func (p Pass) String() string {
	parts := []string{"quiet runs", "the lead's"}
	parts = append(parts, p.Agents...)
	parts = append(parts, p.Items...)
	parts = append(parts, p.Runs...)
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// Pause pauses the queue for by (the lead or the helper), letting pass
// through, until until (zero: until Resume); a second Pause replaces the
// pass and the end, and keeps since. Unlike Hold, the runs pass lets
// through still start, and quiet runs start once the machine empties.
func (q *Queue) Pause(by string, pass Pass, until time.Time) {
	q.mu.Lock()
	if !q.paused {
		q.pausedAt = q.now()
		// the quiet runs waiting count their wait from here on, after the
		// pause too (Iris n1)
		for _, t := range q.waitingLocked() {
			if t.Class == Quiet && t.quietFrom.Before(q.pausedAt) {
				t.quietFrom = q.pausedAt
			}
		}
	}
	q.paused, q.pausedBy, q.pass, q.pauseUntil = true, by, pass, until
	granted := q.grantLocked()
	q.mu.Unlock()
	q.run(granted)
}

// Resume ends a pause: the queued runs start in their order.
func (q *Queue) Resume() {
	q.mu.Lock()
	q.paused, q.pausedBy, q.pass = false, "", Pass{}
	q.pausedAt, q.pauseUntil = time.Time{}, time.Time{}
	granted := q.grantLocked()
	q.mu.Unlock()
	q.run(granted)
}

// ResumeIfDue ends a pause whose time is up, and says so.
func (q *Queue) ResumeIfDue() bool {
	q.mu.Lock()
	due := q.paused && !q.pauseUntil.IsZero() && !q.now().Before(q.pauseUntil)
	q.mu.Unlock()
	if due {
		q.Resume()
	}
	return due
}

// PauseState is the pause as Paused reports it.
type PauseState struct {
	On           bool
	By           string
	Since, Until time.Time // Until zero: until resumed
	Pass         Pass
	HeldBack     int // the waiting runs it holds back
}

// Paused reports the pause.
func (q *Queue) Paused() PauseState {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.paused {
		return PauseState{}
	}
	s := PauseState{On: true, By: q.pausedBy, Since: q.pausedAt, Until: q.pauseUntil, Pass: q.pass}
	for _, t := range q.waitingLocked() {
		if q.pausedOutLocked(t) {
			s.HeldBack++
		}
	}
	return s
}

// pausedOutLocked says the pause holds t back: the queue is paused and
// nothing in its pass names t.
func (q *Queue) pausedOutLocked(t *Ticket) bool {
	if !q.paused || t.Class == Quiet || t.Lead || t.ByLead {
		return false
	}
	p := q.pass
	for _, a := range p.Agents {
		if strings.EqualFold(a, t.Agent) {
			return false
		}
	}
	for _, it := range p.Items {
		if t.Item != "" && strings.EqualFold(it, t.Item) {
			return false
		}
	}
	for _, r := range p.Runs {
		if r == fmt.Sprintf("slot_%d", t.ID) || (t.JobID != "" && strings.EqualFold(r, t.JobID)) {
			return false
		}
	}
	return true
}

// pauseWhyLocked is what a run the pause holds back is told (Iris p2).
func (q *Queue) pauseWhyLocked() string {
	end := "when the pause ends"
	if !q.pauseUntil.IsZero() {
		end = "when the pause ends, at " + q.pauseUntil.Format("15:04") + " at the latest"
	}
	return fmt.Sprintf("paused by %s: it lets through %s; this one starts %s, or ask %s to let it through", q.pausedBy, q.pass, end, q.pausedBy)
}

// quietWaitFromLocked is when a quiet run's wait for the machine counts
// from: a pause asked for quiet runs, so the wait before it does not count,
// during the pause or after it.
func (q *Queue) quietWaitFromLocked(t *Ticket) time.Time {
	if t.quietFrom.After(t.Asked) {
		return t.quietFrom
	}
	return t.Asked
}
