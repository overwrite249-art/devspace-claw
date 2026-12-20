package chatauth

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"
)

// Guessing limits, checked before any hashing: five failures from one address
// in 15 minutes make it wait 15 minutes; 20 in an hour from anywhere turn
// remote sign-in off until it is reopened at the PC (Iris #31826, TODO
// #1001: a guesser who waits an hour gets 20 more); at most two verifications run at once (each
// takes 64 MiB); a failure answers only after half a second. A sign-in counts
// from the moment it is admitted, so sign-ins sent all at once are held to
// the same limits as one after another (TODO #353).
const (
	ipFailures   = 5
	ipWindow     = 15 * time.Minute
	ipWait       = 15 * time.Minute
	allFailures  = 20
	allWindow    = time.Hour
	verifyAtOnce = 2
	// busyWait is how long a sign-in refused because others are still under
	// way is told to wait.
	busyWait = 5 * time.Second

	// FailureDelay is how long a failed sign-in waits before it answers.
	FailureDelay = 500 * time.Millisecond
)

// LimitedError says sign-in is refused for now.
type LimitedError struct {
	// Until is when it may be tried again.
	Until time.Time
	// Everyone is true when remote sign-in is off for every address.
	Everyone bool
	// Locked is true when it stays off until reopened at the PC (Until is
	// then zero).
	Locked bool
}

func (e *LimitedError) Error() string {
	if e.Locked {
		return "too many failed sign-ins: signing in from outside is off until it is reopened at the PC (the chat's settings, Phones)"
	}
	if e.Everyone {
		return fmt.Sprintf("too many failed sign-ins: signing in from outside is off until %s (at the PC the chat works as always)", e.Until.Local().Format("15:04"))
	}
	return fmt.Sprintf("too many sign-ins from here: try again after %s", e.Until.Local().Format("15:04:05"))
}

// Limits counts sign-ins and their failures. Safe for concurrent use.
type Limits struct {
	mu       sync.Mutex
	now      func() time.Time
	failures map[string][]time.Time
	waits    map[string]time.Time
	all      []time.Time
	off      time.Time
	// locked is set by the global budget: off until Reopen.
	locked   bool
	lockedAt time.Time
	// inflight counts the sign-ins admitted and not yet over, per address
	// and in all.
	inflight    map[string]int
	inflightAll int
	slots       chan struct{}
}

// NewLimits starts with no failures; now is the clock.
func NewLimits(now func() time.Time) *Limits {
	return &Limits{
		now:      now,
		failures: map[string][]time.Time{},
		waits:    map[string]time.Time{},
		inflight: map[string]int{},
		slots:    make(chan struct{}, verifyAtOnce),
	}
}

// Attempt is one sign-in from Begin until it failed, succeeded or was given
// up. Not for concurrent use.
type Attempt struct {
	l    *Limits
	key  string
	over bool
}

// Begin admits a sign-in from key (an address; an IPv6 /64) and counts it at
// once: its address's failures in the window and its sign-ins still under way
// together may not reach the limit, nor those of everyone. Else a
// *LimitedError says until when.
func (l *Limits) Begin(key string) (*Attempt, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if err := l.refusedLocked(key, now); err != nil {
		return nil, err
	}
	l.failures[key] = recent(l.failures[key], now, ipWindow)
	l.all = recent(l.all, now, allWindow)
	if len(l.failures[key])+l.inflight[key] >= ipFailures || len(l.all)+l.inflightAll >= allFailures {
		return nil, &LimitedError{Until: now.Add(busyWait)}
	}
	l.inflight[key]++
	l.inflightAll++
	return &Attempt{l: l, key: key}, nil
}

// refusedLocked is the error for a sign-in from key now, if sign-in is off or
// key waits.
func (l *Limits) refusedLocked(key string, now time.Time) error {
	if l.locked {
		return &LimitedError{Everyone: true, Locked: true}
	}
	if now.Before(l.off) {
		return &LimitedError{Until: l.off, Everyone: true}
	}
	if until, ok := l.waits[key]; ok {
		if now.Before(until) {
			return &LimitedError{Until: until}
		}
		delete(l.waits, key)
	}
	return nil
}

// Verify runs check in one of the verification slots, waiting for a free one
// until ctx ends, and only if sign-in was not turned off meanwhile.
func (a *Attempt) Verify(ctx context.Context, check func() bool) (bool, error) {
	l := a.l
	select {
	case l.slots <- struct{}{}:
	case <-ctx.Done():
		return false, fmt.Errorf("wait to verify: %w", ctx.Err())
	}
	defer func() { <-l.slots }()
	l.mu.Lock()
	err := l.refusedLocked(a.key, l.now())
	l.mu.Unlock()
	if err != nil {
		return false, err
	}
	return check(), nil
}

// Failed counts the sign-in as failed and reports whether that turned remote
// sign-in off for everyone, which the chat should tell.
func (a *Attempt) Failed() bool {
	if a.over {
		return false
	}
	l := a.l
	l.mu.Lock()
	defer l.mu.Unlock()
	a.endLocked()
	now := l.now()
	for other, until := range l.waits {
		if !now.Before(until) {
			delete(l.waits, other)
		}
	}
	l.failures[a.key] = append(recent(l.failures[a.key], now, ipWindow), now)
	if len(l.failures[a.key]) >= ipFailures {
		l.waits[a.key] = now.Add(ipWait)
		delete(l.failures, a.key)
	}
	l.all = append(recent(l.all, now, allWindow), now)
	if len(l.all) >= allFailures {
		l.locked, l.lockedAt = true, now
		l.all = nil
		clear(l.failures)
		return true
	}
	return false
}

// Locked reports whether sign-in is off until Reopen, and since when.
func (l *Limits) Locked() (bool, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.locked, l.lockedAt
}

// Reopen turns sign-in on again after the global budget turned it off: the
// PC's call, never a phone's. It reports whether it was off.
func (l *Limits) Reopen() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	was := l.locked
	l.locked, l.lockedAt, l.off = false, time.Time{}, time.Time{}
	l.all = nil
	clear(l.waits)
	clear(l.failures)
	return was
}

// Succeeded ends the sign-in and forgets its address's failures.
func (a *Attempt) Succeeded() {
	if a.over {
		return
	}
	a.l.mu.Lock()
	defer a.l.mu.Unlock()
	a.endLocked()
	delete(a.l.failures, a.key)
}

// Abandon ends a sign-in that never came to a verdict (a bad request, an
// error); after Failed or Succeeded it does nothing.
func (a *Attempt) Abandon() {
	if a.over {
		return
	}
	a.l.mu.Lock()
	defer a.l.mu.Unlock()
	a.endLocked()
}

func (a *Attempt) endLocked() {
	a.over = true
	l := a.l
	if l.inflight[a.key]--; l.inflight[a.key] <= 0 {
		delete(l.inflight, a.key)
	}
	l.inflightAll--
}

// recent keeps the times within window before now.
func recent(times []time.Time, now time.Time, window time.Duration) []time.Time {
	return slices.DeleteFunc(times, func(t time.Time) bool { return now.Sub(t) >= window })
}
