package chat

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Several agents can share one conversation: the user's chat with one agent
// becomes a room. Every chat of a harness shares one MCP connection, so the
// connection cannot tell them apart; an agent names itself instead, once
// (Join), and gets a key that proves the name is its own. Each agent has its
// own cursors: what rode on its replies and what it acknowledged.
//
// Who hears what: the user's messages go to every agent, or to one when
// addressed to it; an agent's messages go to the user, and to another agent
// only when addressed to it (or to everyone, ToAll). Agents that never join
// share the anonymous identity and the store-wide cursors, as before.

// ToAll addresses a message to the user and every agent.
const ToAll = "all"

const (
	// maxAgentName bounds a name: it is shown on every message.
	maxAgentName = 32
	// keyPrefix starts every agent key, so one is recognised in a call.
	keyPrefix = "ak-"
)

// Agent is one named participant.
type Agent struct {
	Name   string    `json:"name"`
	Joined time.Time `json:"joined"`
	// Seen is when the agent last called; the page shows who is around.
	Seen time.Time `json:"seen,omitzero"`
	Lead bool      `json:"lead,omitempty"`
	// Helper is the lead's helper: it may stop any agent's background job,
	// as the lead may (a build that runs the machine out of memory).
	Helper bool `json:"helper,omitempty"`
}

// agentEntry is an agent as the store keeps it.
type agentEntry struct {
	Agent
	keyHash string
	marks   Marks
	// acked are the ids above marks.Seen it acknowledged one by one
	// (inbox.go, TODO #865).
	acked map[int64]bool
	// shown are the ids above marks.Seen a reply showed it in full (in
	// memory only: after a restart they are shown in full again).
	shown map[int64]bool
}

// Errors of Join.
var (
	ErrNameTaken = errors.New("that name belongs to another agent")
	ErrBadName   = errors.New("an agent name is 1 to 32 letters, digits, spaces, dots, dashes or underscores")
	ErrNoAgent   = errors.New("no agent has joined as")
)

// CleanAgentName trims a name and checks it.
func CleanAgentName(name string) (string, error) {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" || utf8.RuneCountInString(name) > maxAgentName || strings.EqualFold(name, ToAll) ||
		strings.EqualFold(name, FromUser) || strings.EqualFold(name, FromAgent) {
		return "", ErrBadName
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" ._-", r) {
			return "", ErrBadName
		}
	}
	return name, nil
}

func hashKey(key string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(key)))
	return hex.EncodeToString(sum[:])
}

func newKey() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("make an agent key: %w", err)
	}
	return keyPrefix + hex.EncodeToString(buf), nil
}

// Join names an agent. A new name is registered and its key returned (shown
// once: the store keeps only its hash). A known name needs its key, which
// resumes that agent, cursors and all; the key returned is then empty. A key
// offered for a name nobody has is refused: it registered any name it came
// with, past the pool, look-alikes of the lead's included. A new name with
// no key is registered as it is, outside the pool: a newcomer that should
// take a pool name joins with JoinPool.
func (s *Store) Join(name, key string) (Agent, string, error) {
	name, err := CleanAgentName(name)
	if err != nil {
		return Agent{}, "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Agent{}, "", ErrClosed
	}
	if known := s.agentNamed(name); known != nil {
		if subtle.ConstantTimeCompare([]byte(known.keyHash), []byte(hashKey(key))) != 1 {
			// Signed off: the name is the next day's to take back, items,
			// notes and role kept (Mike #8216, TODO #373).
			if strings.TrimSpace(key) == "" && s.signedOffLocked(known.Name) {
				if !s.mayTakeBackLocked() {
					return Agent{}, "", errSignedOff(known.Name)
				}
				fresh, err := s.takeBackLocked(known)
				return known.Agent, fresh, err
			}
			return Agent{}, "", fmt.Errorf("%w (%s): join with its key, or choose another name", ErrNameTaken, known.Name)
		}
		if s.signedOffLocked(known.Name) {
			if err := s.signOnLocked(known.Name); err != nil {
				return Agent{}, "", err
			}
		}
		known.Seen = s.now().UTC()
		s.bumpLocked()
		return known.Agent, "", nil
	}
	if strings.TrimSpace(key) != "" {
		return Agent{}, "", fmt.Errorf("%w %q: join with a name from the pool and no key", ErrNoAgent, name)
	}
	return s.registerLocked(name)
}

// JoinPool registers a newcomer under a name of pool: asked, written its
// way, or the first free one for "any"; a signed-off name with work waiting
// comes before both (TODO #373). The pick and the join take one
// lock: two newcomers asking for "any" at once were handed the same name,
// and the second was refused it.
func (s *Store) JoinPool(asked string, pool []string) (Agent, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Agent{}, "", ErrClosed
	}
	free := s.freeLocked(pool)
	asked = strings.TrimSpace(asked)
	// After a day's sign-offs, a newcomer asking any or a free name is
	// given a name with work waiting first (Mike #8222, TODO #373).
	if back := s.waitingNameLocked(len(free) == 0); back != nil && anyName(asked, free) {
		fresh, err := s.takeBackLocked(back)
		return back.Agent, fresh, err
	}
	if strings.EqualFold(asked, "any") {
		if len(free) == 0 {
			return Agent{}, "", errors.New("every name in the pool is taken: the user can remove an agent on the chat page")
		}
		return s.registerLocked(free[0])
	}
	for _, name := range pool {
		if !strings.EqualFold(name, asked) {
			continue
		}
		if known := s.agentNamed(name); known != nil {
			if s.signedOffLocked(known.Name) {
				if !s.mayTakeBackLocked() {
					return Agent{}, "", errSignedOff(known.Name)
				}
				fresh, err := s.takeBackLocked(known)
				return known.Agent, fresh, err
			}
			return Agent{}, "", fmt.Errorf("%w (%s): join with its key, or pick a free name: %s, or any", ErrNameTaken, name, strings.Join(free, ", "))
		}
		return s.registerLocked(name)
	}
	return Agent{}, "", fmt.Errorf("pick your name from the pool, so no two agents look alike: %s, or any", strings.Join(free, ", "))
}

// anyName reports whether asked leaves the name to the store: any, or a
// name of the pool nobody has.
func anyName(asked string, free []string) bool {
	if strings.EqualFold(asked, "any") {
		return true
	}
	for _, name := range free {
		if strings.EqualFold(name, asked) {
			return true
		}
	}
	return false
}

// FreeNames are the names of pool no agent has, in the pool's order: a
// newcomer is told them before it joins, so two do not ask for the same
// one (Mike #5523, TODO #228).
func (s *Store) FreeNames(pool []string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.freeLocked(pool)
}

// freeLocked is FreeNames for a caller that holds the lock.
func (s *Store) freeLocked(pool []string) []string {
	var free []string
	for _, name := range pool {
		if s.agentNamed(name) == nil {
			free = append(free, name)
		}
	}
	return free
}

// registerLocked adds a newcomer called name and returns its key. The caller
// holds the lock and has made sure the name is free.
func (s *Store) registerLocked(name string) (Agent, string, error) {
	fresh, err := newKey()
	if err != nil {
		return Agent{}, "", err
	}
	begins := s.dayEndedLocked() && len(s.agents) > 0
	at := s.now().UTC().Round(time.Millisecond)
	r := record{T: "agent", Op: opAdd, Agent: name, Text: hashKey(fresh), At: at}
	if err := s.appendLocked(r); err != nil {
		return Agent{}, "", err
	}
	s.applyAgent(r)
	a := s.agentNamed(name)
	a.Seen = at
	// A newcomer starts at the present: what was said before it joined is in
	// the history, not delivered to it as new. Only what the user wrote that
	// no agent has received yet comes to it, as it would to anyone.
	if start := s.startLocked(); start > 0 {
		a.marks = Marks{Delivered: start, Seen: start}
		_ = s.appendLocked(record{T: "mark", Kind: MarkSeen, UpTo: start, Agent: name, At: at})
	}
	// The first agent leads (the user can choose another): the user talks to
	// it, and it runs the others.
	told := name + " joined the chat."
	if s.leadLocked() == nil {
		lead := record{T: "agent", Op: opLead, Agent: name, At: at}
		if s.appendLocked(lead) == nil {
			s.applyAgent(lead)
			told = name + " joined the chat and leads it: the user talks to " + name + ", who gives out the work."
		}
	}
	_, _ = s.postLocked(Message{From: FromAgent, Agent: name, To: ToAll, Kind: KindRoom, Via: "room", At: at, Text: told})
	s.bumpLocked()
	if begins {
		// The first of the next day (TODO #373).
		_ = s.dayBeginsLocked(name)
	}
	return a.Agent, fresh, nil
}

// startLocked is where a newcomer's cursors start: the newest message, or
// just before the user's oldest one that no agent has received. The caller
// holds the lock.
func (s *Store) startLocked() int64 {
	from := sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID > s.reach.Delivered })
	for _, m := range s.msgs[from:] {
		if m.From == FromUser && m.Kind == "" && !s.reachedLocked(m) {
			return m.ID - 1
		}
	}
	return s.lastID
}

// applyAgent replays an agent line and reports whether it made sense.
func (s *Store) applyAgent(r record) bool {
	switch r.Op {
	case opAdd:
		if r.Agent == "" || r.Text == "" || s.agentNamed(r.Agent) != nil {
			return false
		}
		s.agents[strings.ToLower(r.Agent)] = &agentEntry{Agent: Agent{Name: r.Agent, Joined: r.At}, keyHash: r.Text}
		return true
	case opLead:
		for _, a := range s.agents {
			a.Lead = strings.EqualFold(a.Name, r.Agent)
		}
		return true
	case opHelper:
		for _, a := range s.agents {
			a.Helper = strings.EqualFold(a.Name, r.Agent)
		}
		return true
	case opDel:
		if s.agentNamed(r.Agent) == nil {
			return false
		}
		delete(s.agents, strings.ToLower(r.Agent))
		s.dropSignOffLocked(r.Agent)
		return true
	case opKey:
		a := s.agentNamed(r.Agent)
		if a == nil || r.Text == "" {
			return false
		}
		a.keyHash = r.Text
		return true
	}
	return false
}

// opLead names the lead (an empty name: none); opHelper the helper.
const (
	opLead   = "lead"
	opHelper = "helper"
)

// leadLocked is the lead, if any. The caller holds the lock.
func (s *Store) leadLocked() *agentEntry {
	for _, a := range s.agents {
		if a.Lead {
			return a
		}
	}
	return nil
}

// Lead names the lead, empty when there is none.
func (s *Store) Lead() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.leadLocked(); a != nil {
		return a.Name
	}
	return ""
}

// Helper names the lead's helper, empty when there is none.
func (s *Store) Helper() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.agents {
		if a.Helper {
			return a.Name
		}
	}
	return ""
}

// SetHelper makes the agent called name the lead's helper, who may stop any
// agent's background job as the lead may; an empty name leaves none. The
// room is told.
func (s *Store) SetHelper(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if name != "" {
		a := s.agentNamed(name)
		if a == nil {
			return fmt.Errorf("no agent called %q", name)
		}
		name = a.Name
	}
	r := record{T: "agent", Op: opHelper, Agent: name, At: s.now()}
	if err := s.appendLocked(r); err != nil {
		return err
	}
	s.applyAgent(r)
	told := "No agent helps the lead now."
	if name != "" {
		told = name + " helps the lead now: it may stop any agent's background job, as the lead may."
	}
	_, _ = s.postLocked(Message{From: FromUser, To: ToAll, Kind: KindRoom, Via: "room", Text: told})
	s.bumpLocked()
	return nil
}

// agentNamed finds an agent by name, ignoring case. The caller holds the lock.
func (s *Store) agentNamed(name string) *agentEntry {
	return s.agents[strings.ToLower(strings.TrimSpace(name))]
}

// AgentByKey finds the agent a key belongs to.
func (s *Store) AgentByKey(key string) (Agent, bool) {
	key = strings.TrimSpace(key)
	if !strings.HasPrefix(key, keyPrefix) {
		return Agent{}, false
	}
	hash := hashKey(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.agents {
		if subtle.ConstantTimeCompare([]byte(a.keyHash), []byte(hash)) == 1 {
			return a.Agent, true
		}
	}
	return Agent{}, false
}

// TagOf is the short mark of the agent called name, carried on its workspace
// ids so file tools know who calls without the key; empty for no such agent.
// It comes from the agent's key, not its name: one worked out from the name
// let anyone take another agent's messages.
func (s *Store) TagOf(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.agentNamed(name); a != nil && name != "" {
		return tagOf(a.keyHash)
	}
	return ""
}

// tagOf is the tag of the agent whose key hashes to keyHash.
func tagOf(keyHash string) string {
	sum := sha256.Sum256([]byte("tag\x00" + keyHash))
	return hex.EncodeToString(sum[:6])
}

// AgentByTag finds the agent a tag (TagOf) belongs to.
func (s *Store) AgentByTag(tag string) (Agent, bool) {
	tag = strings.ToLower(strings.TrimSpace(tag))
	if tag == "" {
		return Agent{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.agents {
		if subtle.ConstantTimeCompare([]byte(tagOf(a.keyHash)), []byte(tag)) == 1 {
			return a.Agent, true
		}
	}
	return Agent{}, false
}

// Agents lists the named agents by name.
func (s *Store) Agents() []Agent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Agent, 0, len(s.agents))
	for _, a := range s.agents {
		out = append(out, a.Agent)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// SetLead makes the agent called name the lead; an empty name leaves none.
func (s *Store) SetLead(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if name != "" {
		a := s.agentNamed(name)
		if a == nil {
			return fmt.Errorf("no agent called %q", name)
		}
		name = a.Name
	}
	r := record{T: "agent", Op: opLead, Agent: name, At: s.now()}
	if err := s.appendLocked(r); err != nil {
		return err
	}
	s.applyAgent(r)
	told := "No agent leads now."
	if name != "" {
		told = name + " leads now: it splits the work into TODO items, gives them out and settles conflicts."
	}
	_, _ = s.postLocked(Message{From: FromUser, To: ToAll, Kind: KindRoom, Via: "room", Text: told})
	s.bumpLocked()
	return nil
}

// RemoveAgent forgets an agent (its name becomes free).
func (s *Store) RemoveAgent(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	a := s.agentNamed(name)
	if a == nil {
		return fmt.Errorf("no agent called %q", name)
	}
	gone, led := a.Name, a.Lead
	r := record{T: "agent", Op: opDel, Agent: gone, At: s.now()}
	if err := s.appendLocked(r); err != nil {
		return err
	}
	s.applyAgent(r)
	// What the user wrote to it alone no longer holds the page's ticks back.
	s.settleReachLocked()
	told := gone + " was taken out of the chat."
	// Its items go back to the list: the name is free, and a newcomer that
	// took it got them as given to it.
	var back []string
	for _, item := range s.todoList() {
		if item.Owner == "" || !strings.EqualFold(item.Owner, gone) {
			continue
		}
		none := ""
		set := record{T: "todo", Op: opSet, ID: item.ID, Owner: &none, By: FromUser, At: s.now().UTC().Round(time.Millisecond)}
		if s.appendLocked(set) == nil && s.applyTodo(set) {
			back = append(back, fmt.Sprintf("#%d", item.ID))
		}
	}
	if len(back) > 0 {
		told += " Its TODO items " + strings.Join(back, ", ") + " go back to the list."
	}
	// A room keeps a lead: the agent here longest takes over.
	if next := s.eldestLocked(); led && next != nil {
		lead := record{T: "agent", Op: opLead, Agent: next.Name, At: s.now()}
		if s.appendLocked(lead) == nil {
			s.applyAgent(lead)
			told += " " + next.Name + " leads now."
		}
	}
	_, _ = s.postLocked(Message{From: FromUser, To: ToAll, Kind: KindRoom, Via: "room", Text: told})
	s.bumpLocked()
	return nil
}

// eldestLocked is the agent that joined first, if any. The caller holds the
// lock.
func (s *Store) eldestLocked() *agentEntry {
	var eldest *agentEntry
	for _, a := range s.agents {
		if eldest == nil || a.Joined.Before(eldest.Joined) || (a.Joined.Equal(eldest.Joined) && a.Name < eldest.Name) {
			eldest = a
		}
	}
	return eldest
}

// Touched records that the agent called; it does not write the log.
func (s *Store) Touched(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.agentNamed(name); a != nil {
		a.Seen = s.now().UTC()
	}
}

// For reports whether message m is for the agent called name: the user's to
// everyone or to it, another agent's to it or to everyone. An empty name is the
// anonymous agent, which hears the user's messages to everyone, as before
// rooms, but not those addressed to a named agent (the lead included).
func For(m Message, name string) bool {
	switch {
	case m.From == FromUser:
		return m.To == "" || strings.EqualFold(m.To, ToAll) || (name != "" && strings.EqualFold(m.To, name))
	case m.From == FromAgent && name != "":
		if strings.EqualFold(m.Agent, name) {
			return false
		}
		return strings.EqualFold(m.To, ToAll) || strings.EqualFold(m.To, name)
	}
	return false
}

// MarksFor returns an agent's cursors (the store-wide ones for the anonymous
// agent).
func (s *Store) MarksFor(name string) Marks {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a := s.agentNamed(name); a != nil && name != "" {
		return a.marks
	}
	return s.marks
}

// MarkFor advances an agent's cursor (delivered or seen), never past the newest
// message; the anonymous agent's are the store-wide ones. The page's ticks
// (PageMarks) follow the agents each message is for.
func (s *Store) MarkFor(name, kind string, upTo int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.markForLocked(name, kind, upTo)
}

// markForLocked is MarkFor for a caller that holds the lock.
func (s *Store) markForLocked(name, kind string, upTo int64) bool {
	if name == "" {
		return s.markLocked(kind, upTo)
	}
	a := s.agentNamed(name)
	if a == nil || s.closed || (kind != MarkDelivered && kind != MarkSeen) {
		return false
	}
	upTo = min(upTo, s.lastID)
	if !advanceMarks(&a.marks, kind, upTo) {
		return false
	}
	_ = s.appendLocked(record{T: "mark", Kind: kind, UpTo: upTo, Agent: a.Name, At: s.now()})
	s.settleReachLocked()
	s.bumpLocked()
	return true
}

// advanceMarks moves one cursor of m; seen drags delivered along.
func advanceMarks(m *Marks, kind string, upTo int64) bool {
	moved := false
	switch kind {
	case MarkDelivered:
		if upTo > m.Delivered {
			m.Delivered, moved = upTo, true
		}
	case MarkSeen:
		if upTo > m.Seen {
			m.Seen, moved = upTo, true
		}
		if upTo > m.Delivered {
			m.Delivered, moved = upTo, true
		}
	}
	return moved
}

// AfterFor returns up to limit messages for the agent called name newer than
// id, and whether more follow. The anonymous agent gets the user's messages,
// as After does.
func (s *Store) AfterFor(name string, id int64, limit int) ([]Message, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.afterForLocked(name, id, limit)
}

// TakeFor is AfterFor for a delivery: the messages it returns count as
// delivered to the agent called name before the lock is let go, so the user
// can no longer take one of them back (Retract) while it rides on a reply.
// It also counts the messages for the agent that went from memory before it
// had them (trimLocked), each once: those up to the last message taken, and
// all of them once nothing kept is left for it.
func (s *Store) TakeFor(name string, id int64, limit int) ([]Message, bool, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	msgs, more := s.afterForLocked(name, id, limit)
	delivered := s.marks.Delivered
	if a := s.agentNamed(name); a != nil && name != "" {
		delivered = a.marks.Delivered
	}
	var upTo int64
	if len(msgs) > 0 {
		upTo = msgs[len(msgs)-1].ID
	}
	lost := 0
	for _, m := range s.lost {
		if m.ID <= delivered || !For(m, name) {
			continue
		}
		switch {
		case m.ID <= upTo:
			lost++
		case !more:
			lost++
			upTo = max(upTo, m.ID)
		}
	}
	if upTo > delivered {
		s.markForLocked(name, MarkDelivered, upTo)
	}
	return msgs, more, lost
}

// afterForLocked is AfterFor for a caller that holds the lock.
func (s *Store) afterForLocked(name string, id int64, limit int) ([]Message, bool) {
	if limit <= 0 {
		limit = 50
	}
	start := sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID > id })
	var out []Message
	for _, m := range s.msgs[start:] {
		if !For(m, name) {
			continue
		}
		if len(out) == limit {
			return out, true
		}
		out = append(out, m)
	}
	return out, false
}

// UnansweredFor is Unanswered for one agent: messages for it that rode on its
// replies and that it has not acknowledged, TODO list changes left out.
func (s *Store) UnansweredFor(name string, limit int) ([]Message, bool) {
	if name == "" {
		return s.Unanswered(limit)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.agentNamed(name)
	if a == nil {
		return nil, false
	}
	if limit <= 0 {
		limit = 50
	}
	start := sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID > a.marks.Seen })
	var out []Message
	for _, m := range s.msgs[start:] {
		if m.ID > a.marks.Delivered {
			break
		}
		if m.Kind != "" || !For(m, name) || a.acked[m.ID] {
			continue
		}
		if len(out) == limit {
			return out, true
		}
		out = append(out, m)
	}
	return out, false
}

// LastFor is the newest id of a message for the agent called name (of the
// user's, for the anonymous agent).
func (s *Store) LastFor(name string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.msgs) - 1; i >= 0; i-- {
		if For(s.msgs[i], name) {
			return s.msgs[i].ID
		}
	}
	return 0
}
