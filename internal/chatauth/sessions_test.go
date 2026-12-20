package chatauth

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// clock is a time that tests move by hand.
type clock struct{ t time.Time }

func (c *clock) now() time.Time       { return c.t }
func (c *clock) pass(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock                { return &clock{t: time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)} }
func openTemp(t *testing.T, c *clock) (*Sessions, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "chat", "sessions.json")
	s, err := OpenSessions(path, c.now)
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

func TestASessionLastsWhileItIsUsed(t *testing.T) {
	for _, totp := range []bool{false, true} {
		c := newClock()
		s, _ := openTemp(t, c)
		token, started, err := s.Start("pw1", "203.0.113.5", "Safari on iPhone", totp)
		if err != nil {
			t.Fatal(err)
		}
		idle, absolute := Lifetimes(totp)
		if got, ok := s.Check(token, "pw1"); !ok || got.ID != started.ID || got.IP != "203.0.113.5" {
			t.Fatalf("totp %v: a new session is not found: %+v %v", totp, got, ok)
		}
		// Used just within the idle limit, again and again, it lasts to the absolute limit.
		for c.t.Add(idle - time.Minute).Before(started.Created.Add(absolute)) {
			c.pass(idle - time.Minute)
			if _, ok := s.Check(token, "pw1"); !ok {
				t.Fatalf("totp %v: ended after %v though used", totp, c.t.Sub(started.Created))
			}
		}
		c.t = started.Created.Add(absolute)
		if _, ok := s.Check(token, "pw1"); ok {
			t.Errorf("totp %v: still signed in at the absolute limit (%v)", totp, absolute)
		}
	}
}

// A plain-HTTP LAN session lasts 1 h idle, 12 h at most, a TOTP code or not
// (TODO #1005); the mode is kept across a restart; EndWhere ends by mode.
func TestAPlainSessionIsShortAndKeepsItsMode(t *testing.T) {
	for _, totp := range []bool{false, true} {
		c := newClock()
		s, path := openTemp(t, c)
		token, started, err := s.StartMode("pw1", "192.168.1.30", "Safari on iPhone", ModeLANPlain, totp)
		if err != nil {
			t.Fatal(err)
		}
		if idle, absolute := LifetimesFor(ModeLANPlain, totp); idle != time.Hour || absolute != 12*time.Hour {
			t.Errorf("totp %v: plain lifetimes %v / %v", totp, idle, absolute)
		}
		if !started.Expires().Equal(started.Created.Add(time.Hour)) {
			t.Errorf("totp %v: expires %v", totp, started.Expires())
		}
		reopened, err := OpenSessions(path, c.now)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := reopened.Check(token, "pw1"); !ok || got.Mode != ModeLANPlain {
			t.Errorf("totp %v: after a restart %+v %v", totp, got, ok)
		}
		c.pass(time.Hour)
		if _, ok := reopened.Check(token, "pw1"); ok {
			t.Errorf("totp %v: a plain session idle for an hour is still signed in", totp)
		}
	}
	c := newClock()
	s, _ := openTemp(t, c)
	_, _, _ = s.StartMode("pw1", "a", "b", ModeLAN, false)
	_, _, _ = s.Start("pw1", "c", "d", false)
	if n := s.EndWhere(func(x Session) bool { return x.Mode == "" }); n != 1 || len(s.List("pw1")) != 1 {
		t.Errorf("EndWhere ended %d, left %d", n, len(s.List("pw1")))
	}
}

func TestASessionLeftAloneEnds(t *testing.T) {
	c := newClock()
	s, _ := openTemp(t, c)
	token, _, _ := s.Start("pw1", "ip", "browser", false)
	c.pass(24 * time.Hour)
	if _, ok := s.Check(token, "pw1"); ok {
		t.Error("a session idle for 24 h is still signed in")
	}
	token, _, _ = s.Start("pw1", "ip", "browser", true)
	c.pass(6 * 24 * time.Hour)
	if _, ok := s.Check(token, "pw1"); !ok {
		t.Error("a TOTP session idle for 6 days was signed out")
	}
}

func TestANewPasswordEndsEverySession(t *testing.T) {
	c := newClock()
	s, _ := openTemp(t, c)
	a, _, _ := s.Start("pw1", "ip", "browser", false)
	if _, ok := s.Check(a, "pw2"); ok {
		t.Error("a session outlived its password")
	}
	if _, ok := s.Check(a, "pw1"); ok {
		t.Error("going back to the old password brought the session back")
	}
	if list := s.List("pw2"); len(list) != 0 {
		t.Errorf("sessions left: %+v", list)
	}
}

func TestSessionsSurviveARestartAsHashesOnly(t *testing.T) {
	c := newClock()
	s, path := openTemp(t, c)
	token, started, _ := s.Start("pw1", "203.0.113.5", "Firefox on Android", true)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), token) {
		t.Error("the file holds the token itself")
	}
	// Windows keeps no permission bits but read-only: there the file's DACL
	// is checked instead (TestSecretsAndSessionsAreOwnerOnly).
	if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Errorf("the file's mode is %v, %v; want 0600", info.Mode().Perm(), err)
	}
	again, err := OpenSessions(path, c.now)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := again.Check(token, "pw1"); !ok || got.ID != started.ID || !got.TOTP {
		t.Errorf("after a restart: %+v %v", got, ok)
	}
}

func TestADamagedFileSignsEveryoneOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := OpenSessions(path, newClock().now)
	if err != nil {
		t.Fatalf("a damaged file is an error: %v", err)
	}
	if len(s.List("")) != 0 {
		t.Error("sessions read from a damaged file")
	}
}

func TestSessionsEndOneByOneOrAll(t *testing.T) {
	c := newClock()
	s, _ := openTemp(t, c)
	a, first, _ := s.Start("pw1", "ip1", "one", false)
	c.pass(time.Minute)
	b, _, _ := s.Start("pw1", "ip2", "two", false)
	if list := s.List("pw1"); len(list) != 2 || list[0].Browser != "two" {
		t.Errorf("list %+v: want both, the latest first", list)
	}
	if !s.End(first.ID) || s.End(first.ID) {
		t.Error("End reports wrongly")
	}
	if _, ok := s.Check(a, "pw1"); ok {
		t.Error("an ended session still works")
	}
	if !s.EndToken(b) {
		t.Error("signing out found no session")
	}
	if _, _, err := s.Start("pw1", "ip3", "three", false); err != nil {
		t.Fatal(err)
	}
	if n := s.EndAll(); n != 1 || len(s.List("pw1")) != 0 {
		t.Errorf("EndAll ended %d", n)
	}
	if _, ok := s.Check("", "pw1"); ok {
		t.Error("an empty token is signed in")
	}
}
