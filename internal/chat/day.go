package chat

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The end of a day (Mike #8203, TODO #373): the user stops it from the
// page; new slot runs are held, every agent is told to put what matters in
// its items' notes and sign off, and the lead, once the others are off,
// writes the hand-off for the next day, each agent's open items pinned
// under it. A signed-off name is the next day's to take back without its
// key (the key is lost with the context): items, notes and role stay
// (#8216), and a newcomer joining "any" is given the names with work
// waiting first, the lead's before all (#8222).

// Day is how the day stands.
type Day struct {
	// Stopped is when the user stopped the day; zero while it runs.
	Stopped time.Time `json:"stopped,omitzero"`
	// SignedOff are the agents signed off and not yet taken back, by name:
	// they outlive the stop, so the next day finds them.
	SignedOff []string `json:"signedOff,omitempty"`
	// Handoff is the lead's latest hand-off, with each agent's open items
	// pinned under it; HandoffAt when it was written.
	Handoff   string    `json:"handoff,omitempty"`
	HandoffAt time.Time `json:"handoffAt,omitzero"`
}

// The day's records (T "day"); opKey (T "agent") gives a name taken back
// its new key.
const (
	opStop    = "stop"
	opResume  = "resume"
	opSignOff = "signoff"
	opSignOn  = "signon"
	opHandoff = "handoff"
	opKey     = "key"
)

// HandoffFile, in the chat's folder, holds the latest hand-off as text.
const HandoffFile = "handoff.md"

// StopNotice is what every agent is told when the user stops the day.
const StopNotice = "We stop for today. Start no new runs. Put everything that matters (branch, commit, next step, open questions) in your items' notes: you lose your context when you sign off. Report to the lead if needed, then sign off with chat {signoff: true}."

// ErrNotStopped refuses a sign-off while the day runs.
var ErrNotStopped = errors.New("the day is not stopped: the user stops it on the chat page")

// applyDay replays one day record. The caller holds the lock.
func (s *Store) applyDay(r record) bool {
	switch r.Op {
	case opStop:
		s.day.Stopped = r.At
	case opResume:
		s.day.Stopped = time.Time{}
	case opSignOff:
		if r.Agent == "" {
			return false
		}
		if !s.signedOffLocked(r.Agent) {
			s.day.SignedOff = append(s.day.SignedOff, r.Agent)
		}
	case opSignOn:
		s.dropSignOffLocked(r.Agent)
	case opHandoff:
		s.day.Handoff, s.day.HandoffAt = r.Text, r.At
	default:
		return false
	}
	return true
}

// dropSignOffLocked takes name off the sign-offs (taken back or removed).
// The caller holds the lock.
func (s *Store) dropSignOffLocked(name string) {
	kept := s.day.SignedOff[:0]
	for _, n := range s.day.SignedOff {
		if !strings.EqualFold(n, name) {
			kept = append(kept, n)
		}
	}
	s.day.SignedOff = kept
}

// Day is how the day stands now.
func (s *Store) Day() Day {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.day
	d.SignedOff = append([]string(nil), d.SignedOff...)
	return d
}

// signedOffLocked reports whether agent name is signed off. The caller
// holds the lock.
func (s *Store) signedOffLocked(name string) bool {
	for _, n := range s.day.SignedOff {
		if strings.EqualFold(n, name) {
			return true
		}
	}
	return false
}

// SignedOff reports whether agent name is signed off.
func (s *Store) SignedOff(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.signedOffLocked(name)
}

// dayRecordLocked appends and applies one day record and tells every agent
// text (none when empty): the user's as its message, which outranks their
// plans, an agent's as a note of the room. The caller holds the lock.
func (s *Store) dayRecordLocked(op, agent, by, text string) error {
	at := s.now().UTC().Round(time.Millisecond)
	r := record{T: "day", Op: op, Agent: agent, By: by, At: at}
	if err := s.appendLocked(r); err != nil {
		return err
	}
	s.applyDay(r)
	var err error
	if text != "" {
		m := Message{From: FromUser, To: ToAll, Via: "web", At: at, Text: text}
		switch by {
		case FromUser:
		case "":
			// The server's own note.
			m.From, m.Kind, m.Via = FromAgent, KindRoom, "server"
		default:
			m.From, m.Agent, m.Kind, m.Via = FromAgent, by, KindRoom, "room"
		}
		_, err = s.postLocked(m)
	}
	s.bumpLocked()
	return err
}

// Stop stops the day for the user: recorded (it outlives a restart) and
// every agent told StopNotice. Stopping a stopped day does nothing.
func (s *Store) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if !s.day.Stopped.IsZero() {
		return nil
	}
	return s.dayRecordLocked(opStop, "", FromUser, StopNotice)
}

// Resume lets a stopped day go on. The agents signed off stay so, to be
// taken back with a join.
func (s *Store) Resume() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if s.day.Stopped.IsZero() {
		return nil
	}
	return s.dayRecordLocked(opResume, "", FromUser, "The user resumed the day: work goes on; who signed off comes back with chat {join}.")
}

// SignOff signs agent name off, told to the room. The lead signs off last,
// once its hand-off is written since the stop.
func (s *Store) SignOff(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if s.day.Stopped.IsZero() {
		return ErrNotStopped
	}
	a := s.agentNamed(name)
	if a == nil {
		return fmt.Errorf("%w %q", ErrNoAgent, name)
	}
	if s.signedOffLocked(a.Name) {
		return nil
	}
	if a.Lead && s.day.HandoffAt.Before(s.day.Stopped) {
		return errors.New("write the hand-off to the user first: chat {say, handoff: true}")
	}
	return s.dayRecordLocked(opSignOff, a.Name, a.Name, a.Name+" signed off.")
}

// SignOffAway signs off for it an agent the server has not seen for long
// (LastSeen), the room told why: a session that ended without a sign-off
// does not keep the day from ending, and its name is taken back the next
// day (Iris F38, TODO #423). An away lead with no hand-off since the stop
// leaves one the server writes: each agent's open items.
func (s *Store) SignOffAway(name, why string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if s.day.Stopped.IsZero() {
		return ErrNotStopped
	}
	a := s.agentNamed(name)
	if a == nil {
		return fmt.Errorf("%w %q", ErrNoAgent, name)
	}
	if s.signedOffLocked(a.Name) {
		return nil
	}
	if a.Lead && s.day.HandoffAt.Before(s.day.Stopped) {
		text := "The lead (" + a.Name + ") was away, so the server wrote this hand-off.\n\n" + s.openItemsLocked()
		if err := s.keepHandoffLocked(a.Name, text); err != nil {
			return err
		}
		if _, err := s.postLocked(Message{From: FromAgent, Kind: KindRoom, Via: "server", Text: text}); err != nil {
			return err
		}
	}
	return s.dayRecordLocked(opSignOff, a.Name, "", why)
}

// LastSeen is when agent name last called, or when the log was opened if
// it has not called since; zero for no such agent.
func (s *Store) LastSeen(name string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.agentNamed(name)
	if a == nil {
		return time.Time{}
	}
	if a.Seen.After(s.opened) {
		return a.Seen
	}
	return s.opened
}

// StillOn are the agents not signed off while the day is stopped, the lead
// aside; none while it runs.
func (s *Store) StillOn() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.day.Stopped.IsZero() {
		return nil
	}
	return s.stillOnLocked()
}

// stillOnLocked is StillOn whether or not the day is stopped. The caller
// holds the lock.
func (s *Store) stillOnLocked() []string {
	var on []string
	for _, a := range s.agents {
		if !a.Lead && !s.signedOffLocked(a.Name) {
			on = append(on, a.Name)
		}
	}
	sort.Strings(on)
	return on
}

// SetHandoff keeps the lead's hand-off, each agent's open items pinned
// under it so the next day's prompts can say whom to join as (#8216), in
// the log and in HandoffFile. Only the lead writes one.
func (s *Store) SetHandoff(name, text string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", ErrClosed
	}
	if l := s.leadLocked(); l == nil || !strings.EqualFold(l.Name, name) {
		return "", errors.New("only the lead writes the hand-off")
	}
	text = strings.TrimSpace(text) + "\n\n" + s.openItemsLocked()
	if err := s.keepHandoffLocked(name, text); err != nil {
		return "", err
	}
	return text, nil
}

// keepHandoffLocked records text as the latest hand-off and writes it to
// HandoffFile. The caller holds the lock.
func (s *Store) keepHandoffLocked(name, text string) error {
	r := record{T: "day", Op: opHandoff, Agent: name, Text: text, At: s.now().UTC().Round(time.Millisecond)}
	if err := s.appendLocked(r); err != nil {
		return err
	}
	s.applyDay(r)
	s.bumpLocked()
	if dir := filepath.Dir(s.path); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, HandoffFile), []byte(text+"\n"), 0o600)
	}
	return nil
}

// openLocked counts each agent's open items, by lowercased name. The
// caller holds the lock.
func (s *Store) openLocked() map[string][]int64 {
	open := map[string][]int64{}
	for _, item := range s.todoList() {
		if item.Status != StatusDone && item.Owner != "" {
			key := strings.ToLower(item.Owner)
			open[key] = append(open[key], item.ID)
		}
	}
	return open
}

// openItemsLocked lists each agent with its open items, for the hand-off.
// The caller holds the lock.
func (s *Store) openItemsLocked() string {
	names := make([]string, 0, len(s.agents))
	for _, a := range s.agents {
		names = append(names, a.Name)
	}
	sort.Strings(names)
	open := s.openLocked()
	var b strings.Builder
	b.WriteString("Agents and their open items (the next day joins with any, or as the name; no key needed once signed off):")
	for _, name := range names {
		var ids []string
		for _, id := range open[strings.ToLower(name)] {
			ids = append(ids, fmt.Sprintf("#%d", id))
		}
		role := ""
		if a := s.agentNamed(name); a != nil && a.Lead {
			role = " (lead)"
		}
		items := strings.Join(ids, ", ")
		if items == "" {
			items = "none"
		}
		fmt.Fprintf(&b, "\n- %s%s: %s", name, role, items)
	}
	return b.String()
}

// takeBackLocked gives a signed-off agent's name a new key, for the next
// day's agent of that name: its items, notes and role stay (#8216). The
// caller holds the lock.
func (s *Store) takeBackLocked(a *agentEntry) (string, error) {
	fresh, err := newKey()
	if err != nil {
		return "", err
	}
	r := record{T: "agent", Op: opKey, Agent: a.Name, Text: hashKey(fresh), At: s.now().UTC().Round(time.Millisecond)}
	if err := s.appendLocked(r); err != nil {
		return "", err
	}
	a.keyHash = r.Text
	a.Seen = r.At
	return fresh, s.signOnLocked(a.Name)
}

// signOnLocked takes name off the sign-offs. A join while the day is
// stopped and no agent but the lead is on begins the next day: the stop
// is over (dayBeginsLocked). The caller holds the lock.
func (s *Store) signOnLocked(name string) error {
	begins := s.dayEndedLocked()
	if err := s.dayRecordLocked(opSignOn, name, name, name+" is back."); err != nil {
		return err
	}
	if begins {
		return s.dayBeginsLocked(name)
	}
	return nil
}

// dayEndedLocked reports whether the day is stopped with every agent signed
// off, the lead too: until then a join does not begin the next day (Iris
// F38, TODO #423). The caller holds the lock.
func (s *Store) dayEndedLocked() bool {
	if s.day.Stopped.IsZero() || len(s.stillOnLocked()) > 0 {
		return false
	}
	l := s.leadLocked()
	return l == nil || s.signedOffLocked(l.Name)
}

// mayTakeBackLocked reports whether a signed-off name may be taken back
// without its key: while the day runs, or once its stop has ended; not in
// the evening between the stop and the lead's sign-off. The caller holds
// the lock.
func (s *Store) mayTakeBackLocked() bool {
	return s.day.Stopped.IsZero() || s.dayEndedLocked()
}

// ToTakeBack are the signed-off names a newcomer may take back now, none in
// the evening between the stop and the lead's sign-off.
func (s *Store) ToTakeBack() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.mayTakeBackLocked() {
		return nil
	}
	return append([]string(nil), s.day.SignedOff...)
}

// errSignedOff refuses a signed-off name taken back before the day's stop
// ends.
func errSignedOff(name string) error {
	return fmt.Errorf("%w (%s): signed off for today; the name is taken back once the stop ends (the lead signs off last) or the user resumes the day", ErrNameTaken, name)
}

// dayBeginsLocked ends the stop for the first agent of the next day, name.
// The caller holds the lock.
func (s *Store) dayBeginsLocked(name string) error {
	return s.dayRecordLocked(opResume, "", name, "A new day: the stop is over. Who signed off is taken back with chat {join: \"any\"} or the name, no key.")
}

// waitingNameLocked is the signed-off agent a newcomer is given: the lead
// first, then the one with the most open items; with none waiting, any
// signed-off one when the pool has no free name (full), else none (#8222).
// The caller holds the lock.
func (s *Store) waitingNameLocked(full bool) *agentEntry {
	if !s.mayTakeBackLocked() {
		return nil
	}
	open := s.openLocked()
	var best *agentEntry
	for _, a := range s.agents {
		n := len(open[strings.ToLower(a.Name)])
		if !s.signedOffLocked(a.Name) || (n == 0 && !a.Lead && !full) {
			continue
		}
		if best == nil || better(a, n, best, len(open[strings.ToLower(best.Name)])) {
			best = a
		}
	}
	return best
}

// better orders the names taken back: the lead, then more open items,
// then the name.
func better(a *agentEntry, n int, b *agentEntry, m int) bool {
	if a.Lead != b.Lead {
		return a.Lead
	}
	if n != m {
		return n > m
	}
	return a.Name < b.Name
}

// OpenItems are agent name's open items, for its join answer.
func (s *Store) OpenItems(name string) []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Item
	for _, item := range s.todoList() {
		if item.Status != StatusDone && strings.EqualFold(item.Owner, name) {
			out = append(out, item)
		}
	}
	return out
}
