package chatauth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fail is a sign-in from key that is refused or fails.
func fail(t *testing.T, l *Limits, key string) (refused, turnedOff bool) {
	t.Helper()
	a, err := l.Begin(key)
	if err != nil {
		return true, false
	}
	return false, a.Failed()
}

func TestFiveFailuresMakeOneAddressWait(t *testing.T) {
	c := newClock()
	l := NewLimits(c.now)
	for i := range ipFailures {
		refused, off := fail(t, l, "203.0.113.5")
		if refused || off {
			t.Fatalf("try %d: refused %v, off %v", i+1, refused, off)
		}
		c.pass(time.Minute)
	}
	var limited *LimitedError
	if _, err := l.Begin("203.0.113.5"); !errors.As(err, &limited) || limited.Everyone {
		t.Fatalf("after five failures: %v", err)
	}
	if a, err := l.Begin("198.51.100.7"); err != nil {
		t.Errorf("another address waits too: %v", err)
	} else {
		a.Abandon()
	}
	c.pass(ipWait)
	if a, err := l.Begin("203.0.113.5"); err != nil {
		t.Errorf("still waiting after %v: %v", ipWait, err)
	} else {
		a.Succeeded()
	}
}

func TestFailuresOutsideTheWindowOrBeforeASuccessAreForgotten(t *testing.T) {
	c := newClock()
	l := NewLimits(c.now)
	for range 20 {
		fail(t, l, "203.0.113.5")
		a, err := l.Begin("203.0.113.5")
		if err != nil {
			t.Fatalf("refused between successes: %v", err)
		}
		a.Succeeded()
		c.pass(4 * time.Minute)
	}
	l2 := NewLimits(c.now)
	for range 4 {
		fail(t, l2, "ip")
		c.pass(16 * time.Minute)
	}
	if a, err := l2.Begin("ip"); err != nil {
		t.Errorf("four failures 16 minutes apart: %v", err)
	} else {
		a.Abandon()
	}
}

func TestTwentyFailuresTurnRemoteSignInOff(t *testing.T) {
	c := newClock()
	l := NewLimits(c.now)
	told := 0
	for i := range allFailures {
		if _, off := fail(t, l, fmt.Sprintf("198.51.100.%d", i)); off {
			told++
		}
		c.pass(2 * time.Minute)
	}
	if told != 1 {
		t.Fatalf("told %d times, want once", told)
	}
	var limited *LimitedError
	if _, err := l.Begin("192.0.2.1"); !errors.As(err, &limited) || !limited.Everyone {
		t.Fatalf("a new address after 20 failures: %v", err)
	}
	if !limited.Locked || !strings.Contains(limited.Error(), "reopened at the PC") {
		t.Errorf("the switch-off is not until the PC: %+v %q", limited, limited.Error())
	}
	// Off until the PC reopens it, however long a guesser waits (Iris #31826).
	c.pass(24 * time.Hour)
	if _, err := l.Begin("192.0.2.1"); !errors.As(err, &limited) || !limited.Locked {
		t.Fatalf("a day later: %v", err)
	}
	if locked, at := l.Locked(); !locked || at.IsZero() {
		t.Errorf("Locked() = %v, %v", locked, at)
	}
	if !l.Reopen() || l.Reopen() {
		t.Error("Reopen did not report the switch-off once")
	}
	if a, err := l.Begin("192.0.2.1"); err != nil {
		t.Errorf("still off after Reopen: %v", err)
	} else {
		a.Abandon()
	}
}

// Sign-ins sent all at once are held to the limits too (Dionysus #353): 50 at
// once from one address are at most five guesses; from 50 addresses at most 20,
// and the switch-off is told once.
func TestABurstOfSignInsIsHeldToTheLimits(t *testing.T) {
	for _, many := range []bool{false, true} {
		l := NewLimits(time.Now)
		var verified, off atomic.Int32
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range 50 {
			key := "203.0.113.5"
			if many {
				key = fmt.Sprintf("198.51.100.%d", i)
			}
			wg.Go(func() {
				<-start
				a, err := l.Begin(key)
				if err != nil {
					return
				}
				good, err := a.Verify(context.Background(), func() bool {
					verified.Add(1)
					time.Sleep(time.Millisecond)
					return false
				})
				if err != nil || good {
					a.Abandon()
					return
				}
				if a.Failed() {
					off.Add(1)
				}
			})
		}
		close(start)
		wg.Wait()
		limit, offWant := int32(ipFailures), int32(0)
		if many {
			limit, offWant = allFailures, 1
		}
		if got := verified.Load(); got > limit || got < 1 {
			t.Errorf("many addresses %v: %d verified, want 1 to %d", many, got, limit)
		}
		if got := off.Load(); many && got != offWant {
			t.Errorf("the switch-off was told %d times, want %d", got, offWant)
		}
	}
}

func TestAtMostTwoVerificationsRunAtOnce(t *testing.T) {
	l := NewLimits(time.Now)
	var running, most atomic.Int32
	release := make(chan struct{})
	var wg sync.WaitGroup
	for i := range 5 {
		a, err := l.Begin(fmt.Sprintf("ip%d", i))
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			_, err := a.Verify(context.Background(), func() bool {
				n := running.Add(1)
				for {
					m := most.Load()
					if n <= m || most.CompareAndSwap(m, n) {
						break
					}
				}
				<-release
				running.Add(-1)
				return true
			})
			if err != nil {
				t.Error(err)
			}
			a.Succeeded()
		})
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	if got := most.Load(); got > verifyAtOnce || got < 1 {
		t.Errorf("%d ran at once, want at most %d", got, verifyAtOnce)
	}
	a, _ := l.Begin("late")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	l.slots <- struct{}{}
	l.slots <- struct{}{}
	if _, err := a.Verify(ctx, func() bool { return true }); err == nil {
		t.Error("a verification ran with no free slot and its context gone")
	}
	a.Abandon()
	a.Abandon()
	if l.inflightAll != 0 || len(l.inflight) != 0 {
		t.Errorf("sign-ins still counted under way: %d, %v", l.inflightAll, l.inflight)
	}
}

// A sign-in admitted before sign-in was turned off is not verified after.
func TestASignInWaitingForASlotIsRefusedOnceSignInIsOff(t *testing.T) {
	c := newClock()
	l := NewLimits(c.now)
	waiting, err := l.Begin("192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	for i := range allFailures - 1 {
		fail(t, l, fmt.Sprintf("198.51.100.%d", i))
	}
	if _, err := l.Begin("192.0.2.2"); err == nil {
		t.Fatal("a twentieth sign-in was admitted beside the one under way")
	}
	l.off = c.t.Add(time.Hour)
	ran := false
	if _, err := waiting.Verify(context.Background(), func() bool { ran = true; return true }); err == nil || ran {
		t.Errorf("verified after sign-in was turned off: %v, ran %v", err, ran)
	}
}
