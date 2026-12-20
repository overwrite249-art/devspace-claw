package slots

import (
	"fmt"
	"time"
)

// The lanes' step down (Hestia #30883, Iris #30906; TODO #983): with no
// estimates the memory guard is the net, and it should not depend on
// someone counting its lines. The StepDownAfter-th low-memory episode the
// guard acts on in lanes mode within StepDownWithin closes the second build
// lane for StepDownFor (one build at a time, still no estimates; the runs
// going are not stopped, the merge lane and the light runs are untouched);
// another episode meanwhile extends it; it reopens by itself, never past
// BuildLanes. slots.mode estimate stays the manual last resort.

// buildLanesLocked is how many build lanes are open now: BuildLanes, one
// while stepped down.
func (q *Queue) buildLanesLocked() int {
	if q.steppedDownLocked() {
		return 1
	}
	return q.rules.buildLanes()
}

// steppedDownLocked reports whether the build lanes are stepped down now.
func (q *Queue) steppedDownLocked() bool {
	return !q.stepDownUntil.IsZero() && q.now().Before(q.stepDownUntil)
}

// noteLowLocked counts a low-memory episode at, in lanes mode, and says what
// the room is to hear when it steps the lanes down or extends the step;
// empty when nothing changed for the room.
func (q *Queue) noteLowLocked(at time.Time) string {
	r := q.rules
	if !r.Lanes() || r.StepDownAfter <= 0 || r.buildLanes() < 2 {
		return ""
	}
	var recent []time.Time
	for _, t := range q.laneLows {
		if at.Sub(t) < r.StepDownWithin {
			recent = append(recent, t)
		}
	}
	q.laneLows = append(recent, at)
	if q.steppedDownLocked() {
		q.stepDownUntil = at.Add(r.StepDownFor)
		return fmt.Sprintf("another memory stop while stepped down: one build lane until %s", q.stepDownUntil.Format("15:04"))
	}
	if len(q.laneLows) < r.StepDownAfter {
		return ""
	}
	q.stepDownUntil = at.Add(r.StepDownFor)
	return fmt.Sprintf("%d memory stops in %s (lanes mode): one build lane until %s, the builds going go on; it reopens by itself (slots.mode estimate is the manual last resort)",
		len(q.laneLows), shortSpan(r.StepDownWithin), q.stepDownUntil.Format("15:04"))
}

// reopenLocked ends a step down that has run its time: what the room hears,
// empty when there was none.
func (q *Queue) reopenLocked() string {
	if q.stepDownUntil.IsZero() || q.now().Before(q.stepDownUntil) {
		return ""
	}
	q.stepDownUntil, q.laneLows = time.Time{}, nil
	if !q.rules.Lanes() {
		return ""
	}
	return fmt.Sprintf("both build lanes are open again (%d)", q.rules.buildLanes())
}

// SetBuildLanes sets BuildLanes live (slots.buildLanes, 1 or 2): a step
// down never opens more than it (Iris #30906).
func (q *Queue) SetBuildLanes(n int) {
	q.mu.Lock()
	q.rules.BuildLanes = min(max(n, 1), 2)
	granted := q.grantLocked()
	q.mu.Unlock()
	q.run(granted)
}

// shortSpan writes d as "30 min" or "45 s".
func shortSpan(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d min", int(d/time.Minute))
	}
	return d.Round(time.Second).String()
}
