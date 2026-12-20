package chat

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The user's stop for the day (Mike #8203, #8216, #8222; TODO #373).

var dayPool = []string{"Zeus", "Athena", "Eos", "Nike", "Apollo"}

// joinDay joins names from dayPool, the first leading, and returns their keys.
func joinDay(t *testing.T, s *Store, names ...string) map[string]string {
	t.Helper()
	keys := map[string]string{}
	for _, name := range names {
		a, key, err := s.JoinPool(name, dayPool)
		if err != nil || a.Name != name {
			t.Fatalf("join %s: %v (%q)", name, err, a.Name)
		}
		keys[name] = key
	}
	return keys
}

// roomSaid is every message's text, one a line.
func roomSaid(s *Store) string {
	msgs, _ := s.After(0, "", 1000)
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(m.Text + "\n")
	}
	return b.String()
}

func TestTheDayStopsAndEachAgentSignsOff(t *testing.T) {
	s, dir := openTemp(t)
	joinDay(t, s, "Zeus", "Athena", "Eos")
	if err := s.SignOff("Athena"); !errors.Is(err, ErrNotStopped) {
		t.Fatalf("a sign-off while the day runs: %v", err)
	}
	if on := s.StillOn(); on != nil {
		t.Errorf("still on while the day runs: %v", on)
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	msgs, _ := s.After(0, "", 100)
	told := 0
	for _, m := range msgs {
		if m.Text == StopNotice {
			told++
			if m.From != FromUser || m.To != ToAll {
				t.Errorf("the stop notice came from %q to %q", m.From, m.To)
			}
		}
	}
	if told != 1 {
		t.Errorf("the stop was told %d times, want once", told)
	}
	if on := s.StillOn(); !slices.Equal(on, []string{"Athena", "Eos"}) {
		t.Errorf("still on after the stop: %v (the lead is not counted)", on)
	}
	if err := s.SignOff("Athena"); err != nil {
		t.Fatal(err)
	}
	if on := s.StillOn(); !slices.Equal(on, []string{"Eos"}) || !s.SignedOff("athena") {
		t.Errorf("after Athena signed off: still on %v", on)
	}
	if !strings.Contains(roomSaid(s), "Athena signed off.") {
		t.Error("the room was not told of the sign-off")
	}

	// The lead signs off last, once its hand-off is written; only the lead
	// writes one, and each agent's open items are pinned under it.
	if err := s.SignOff("Zeus"); err == nil || !strings.Contains(err.Error(), "hand-off") {
		t.Errorf("the lead signed off before its hand-off: %v", err)
	}
	if _, err := s.SetHandoff("Eos", "mine"); err == nil {
		t.Error("an agent that does not lead wrote the hand-off")
	}
	item, err := s.AddTodoFor(FromUser, "fix the header", "", "", "Eos")
	if err != nil {
		t.Fatal(err)
	}
	text, err := s.SetHandoff("Zeus", "Tomorrow: land the header fix.")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Tomorrow: land the header fix.", "- Eos: #" + strconv.FormatInt(item.ID, 10), "- Zeus (lead): none", "- Athena: none"} {
		if !strings.Contains(text, want) {
			t.Errorf("the hand-off lacks %q:\n%s", want, text)
		}
	}
	if kept, err := os.ReadFile(filepath.Join(dir, HandoffFile)); err != nil || strings.TrimSpace(string(kept)) != text {
		t.Errorf("%s holds %q (%v)", HandoffFile, kept, err)
	}
	if err := s.SignOff("Eos"); err != nil {
		t.Fatal(err)
	}
	if err := s.SignOff("Zeus"); err != nil {
		t.Errorf("the lead's sign-off after its hand-off: %v", err)
	}
	if d := s.Day(); !slices.Equal(d.SignedOff, []string{"Athena", "Eos", "Zeus"}) || d.Handoff != text {
		t.Errorf("the day: %+v", d)
	}
}

// After the hand-off, a newcomer joining any is given the lead's name, then
// the one with the most open items; a free name asked for is one nobody
// needs, so it gets a waiting name too; a signed-off name asked for comes
// back; the first of them begins the next day.
func TestANewcomerTakesBackTheNamesWithWorkWaiting(t *testing.T) {
	s, _ := openTemp(t)
	keys := joinDay(t, s, "Zeus", "Athena", "Eos", "Nike")
	for owner, n := range map[string]int{"Athena": 1, "Eos": 2} {
		for range n {
			if _, err := s.AddTodoFor(FromUser, owner+"'s work", "", "", owner); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Athena", "Eos", "Nike"} {
		if err := s.SignOff(name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.SetHandoff("Zeus", "Next: Eos's items."); err != nil {
		t.Fatal(err)
	}
	if err := s.SignOff("Zeus"); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct{ asked, given string }{
		{"any", "Zeus"}, {"Apollo", "Eos"}, {"any", "Athena"}, {"any", "Apollo"}, {"Nike", "Nike"},
	} {
		a, key, err := s.JoinPool(c.asked, dayPool)
		if err != nil || a.Name != c.given || !strings.HasPrefix(key, keyPrefix) {
			t.Fatalf("join %s: given %q, key %q (%v); want %s", c.asked, a.Name, key, err, c.given)
		}
		if c.given == "Zeus" {
			if d := s.Day(); !d.Stopped.IsZero() || !strings.Contains(roomSaid(s), "Zeus is back.\nA new day: the stop is over.") {
				t.Errorf("the first take-back did not begin the next day: %+v", d)
			}
		}
	}
	if s.Lead() != "Zeus" || len(s.OpenItems("Eos")) != 2 || len(s.OpenItems("athena")) != 1 {
		t.Errorf("role or items lost: lead %q, Eos %d, Athena %d", s.Lead(), len(s.OpenItems("Eos")), len(s.OpenItems("Athena")))
	}
	if d := s.Day(); len(d.SignedOff) != 0 {
		t.Errorf("signed off after all came back: %v", d.SignedOff)
	}
	// The old key is gone with the old context; a name that is on needs its
	// key again.
	if _, _, err := s.Join("Athena", keys["Athena"]); !errors.Is(err, ErrNameTaken) {
		t.Errorf("the old key still names Athena: %v", err)
	}
	if _, _, err := s.Join("Eos", ""); !errors.Is(err, ErrNameTaken) {
		t.Errorf("a name taken back was taken again without its key: %v", err)
	}
}

// Between the stop and the lead's sign-off no name is taken back without
// its key and no join begins the next day: a newcomer that evening gets a
// free name, and the lead can still sign off (Iris F38, TODO #423).
func TestTheNextDayWaitsForTheLeadsSignOff(t *testing.T) {
	s, _ := openTemp(t)
	joinDay(t, s, "Zeus", "Athena", "Eos")
	if _, err := s.AddTodoFor(FromUser, "Eos's work", "", "", "Eos"); err != nil {
		t.Fatal(err)
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Athena", "Eos"} {
		if err := s.SignOff(name); err != nil {
			t.Fatal(err)
		}
	}
	if a, _, err := s.JoinPool("any", dayPool); err != nil || a.Name != "Nike" {
		t.Fatalf("join any in the evening: %q, %v; want a free name", a.Name, err)
	}
	for _, join := range []func() error{
		func() error { _, _, err := s.JoinPool("Eos", dayPool); return err },
		func() error { _, _, err := s.Join("Eos", ""); return err },
	} {
		if err := join(); !errors.Is(err, ErrNameTaken) {
			t.Errorf("a signed-off name taken back before the lead signed off: %v", err)
		}
	}
	if d := s.Day(); d.Stopped.IsZero() {
		t.Fatal("an evening join began the next day")
	}
	if err := s.SignOff("Nike"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetHandoff("Zeus", "Eos's work first."); err != nil {
		t.Fatal(err)
	}
	if err := s.SignOff("Zeus"); err != nil {
		t.Fatalf("the lead's sign-off: %v", err)
	}
	if a, _, err := s.JoinPool("any", dayPool); err != nil || a.Name != "Zeus" || !s.Day().Stopped.IsZero() {
		t.Errorf("the next day's first join: %q, %v, day %+v", a.Name, err, s.Day())
	}
}

// An agent the server signs off as away is told to the room; an away lead
// with no hand-off leaves the server's, with each agent's open items, for
// the user (TODO #423).
func TestTheServerSignsOffAnAwayLeadWithAHandoff(t *testing.T) {
	s, dir := openTemp(t)
	joinDay(t, s, "Zeus", "Athena")
	item, err := s.AddTodoFor(FromUser, "Athena's work", "", "", "Athena")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SignOffAway("Athena", "x"); !errors.Is(err, ErrNotStopped) {
		t.Errorf("an away sign-off while the day runs: %v", err)
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := s.SignOffAway("Athena", "Athena was not seen for 31m."); err != nil {
		t.Fatal(err)
	}
	if err := s.SignOffAway("Zeus", "Zeus was not seen for 31m."); err != nil {
		t.Fatal(err)
	}
	d := s.Day()
	if !slices.Equal(d.SignedOff, []string{"Athena", "Zeus"}) || !strings.Contains(d.Handoff, "was away") || !strings.Contains(d.Handoff, "- Athena: #"+strconv.FormatInt(item.ID, 10)) {
		t.Errorf("after the away sign-offs: %+v", d)
	}
	if kept, err := os.ReadFile(filepath.Join(dir, HandoffFile)); err != nil || !strings.Contains(string(kept), "was away") {
		t.Errorf("%s: %q (%v)", HandoffFile, kept, err)
	}
	msgs, _ := s.After(0, "", 100)
	toUser, told := false, false
	for _, m := range msgs {
		toUser = toUser || (m.To == "" && strings.HasPrefix(m.Text, "The lead (Zeus) was away"))
		told = told || (m.To == ToAll && m.Agent == "" && m.Text == "Athena was not seen for 31m.")
	}
	if !toUser || !told {
		t.Errorf("the server's hand-off to the user %v, the room told %v", toUser, told)
	}
}

// Resume lets a stopped day go on and keeps who signed off so: such an
// agent comes back by its own key, or a new one takes the name; a removed
// agent's sign-off goes with it.
func TestResumeKeepsTheSignOffs(t *testing.T) {
	s, _ := openTemp(t)
	keys := joinDay(t, s, "Zeus", "Athena", "Eos", "Nike")
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Athena", "Nike"} {
		if err := s.SignOff(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Resume(); err != nil {
		t.Fatal(err)
	}
	if d := s.Day(); !d.Stopped.IsZero() || !slices.Equal(d.SignedOff, []string{"Athena", "Nike"}) || s.StillOn() != nil {
		t.Fatalf("after resume: %+v, still on %v", d, s.StillOn())
	}
	if _, fresh, err := s.Join("Athena", keys["Athena"]); err != nil || fresh != "" || s.SignedOff("Athena") {
		t.Errorf("Athena back by its key: fresh %q, %v, signed off %v", fresh, err, s.SignedOff("Athena"))
	}
	if err := s.RemoveAgent("Nike"); err != nil {
		t.Fatal(err)
	}
	if d := s.Day(); len(d.SignedOff) != 0 {
		t.Errorf("a removed agent stays signed off: %v", d.SignedOff)
	}
}

// The stop, the sign-offs and the hand-off outlive a restart and a
// compaction.
func TestTheDayOutlivesARestart(t *testing.T) {
	s, dir := openTemp(t)
	joinDay(t, s, "Zeus", "Athena", "Eos")
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := s.SignOff("Athena"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetHandoff("Zeus", "Kept."); err != nil {
		t.Fatal(err)
	}
	want := s.Day()
	_ = s.Close()
	same := func(label string, got Day) {
		t.Helper()
		if !got.Stopped.Equal(want.Stopped) || !slices.Equal(got.SignedOff, want.SignedOff) || got.Handoff != want.Handoff || !got.HandoffAt.Equal(want.HandoffAt) {
			t.Errorf("%s: %+v, want %+v", label, got, want)
		}
	}
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	same("reopened", again.Day())
	again.mu.Lock()
	err = again.compact()
	again.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	_ = again.Close()
	third, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = third.Close() })
	same("compacted", third.Day())
	if on := third.StillOn(); !slices.Equal(on, []string{"Eos"}) {
		t.Errorf("still on after the restart: %v", on)
	}
}
