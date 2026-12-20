package chat

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Per-message acknowledgement (TODO #865). A named agent's Seen cursor is the
// low-water mark: every message for it up to there is acknowledged. Above it,
// acked holds the ids it acknowledged one by one; Seen moves over them once
// the messages before are acknowledged too (settleSeenLocked). The user's
// messages are acknowledged only by their own id, never by an 'up to' that
// passes them: an agent that read the newest of a burst has not read the
// others. Each acknowledgement is a line in the log (record "ack", replayed on
// open) and a receipt: the page shows who acknowledged a message, and the
// agent that sent it hears so on its next reply (TakeReceipts).

const (
	// MaxAckIDs bounds the ids one call acknowledges.
	MaxAckIDs = 200
	// maxAckedAbove bounds an agent's acknowledgements above its Seen cursor:
	// past it, Seen moves up to the oldest of them (a message stuck under
	// the others would otherwise grow the set forever).
	maxAckedAbove = 4096
)

// ErrTooManyAcks is AckFor's answer to more than MaxAckIDs ids.
var ErrTooManyAcks = fmt.Errorf("at most %d ids per call", MaxAckIDs)

// Receipt says that Agent acknowledged message ID.
type Receipt struct {
	ID    int64  `json:"id"`
	Agent string `json:"agent"`
}

// AckResult is what one AckFor did.
type AckResult struct {
	// Acked are the ids newly acknowledged, oldest first.
	Acked []int64
	// Refused are the ids named that are not the agent's to acknowledge:
	// for someone else, not (or no longer) kept, or not delivered to it yet.
	Refused []int64
	// Skipped are the user's messages an 'up to' passed without acknowledging:
	// they need their own id.
	Skipped []int64
	// Seen is the agent's cursor after the call; Jumped says it jumped past
	// unacknowledged messages (maxAckedAbove).
	Seen   int64
	Jumped bool
}

// AckFor acknowledges messages for the agent called name: the ids named, and,
// with upTo, every message delivered to it up to upTo but the user's, which
// count only by their own id (upTo itself may be one). An id that is not the
// agent's is refused, not acknowledged: a receipt must not claim a read that
// did not happen. The anonymous agent keeps its 'up to' cursor (MarkFor).
func (s *Store) AckFor(name string, ids []int64, upTo int64) (AckResult, error) {
	if len(ids) > MaxAckIDs {
		return AckResult{}, ErrTooManyAcks
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.agentNamed(name)
	if name != "" && a == nil {
		return AckResult{}, fmt.Errorf("%w %s", ErrNoAgent, name)
	}
	if name == "" {
		to := max(upTo, slices.Max(append([]int64{0}, ids...)))
		to = min(to, s.marks.Delivered)
		if to > 0 {
			s.markLocked(MarkSeen, to)
		}
		return AckResult{Seen: s.marks.Seen}, nil
	}
	if s.closed {
		return AckResult{}, ErrClosed
	}
	want := map[int64]bool{}
	var res AckResult
	for _, id := range ids {
		if want[id] {
			continue
		}
		m, ok := s.keptLocked(id)
		if !ok || id > a.marks.Delivered || !For(m, a.Name) {
			res.Refused = append(res.Refused, id)
			continue
		}
		want[id] = true
	}
	if upTo > 0 {
		upTo = min(upTo, a.marks.Delivered)
		start := sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID > a.marks.Seen })
		for _, m := range s.msgs[start:] {
			if m.ID > upTo {
				break
			}
			if !For(m, a.Name) || s.ackedLocked(a, m.ID) {
				continue
			}
			// A user's message counts only by its own id; another agent's only
			// once a reply showed it in full (Iris on 0dfe082).
			if m.Kind == "" && ((m.From == FromUser && m.ID != upTo) || (m.From == FromAgent && !a.shown[m.ID])) {
				res.Skipped = append(res.Skipped, m.ID)
				continue
			}
			want[m.ID] = true
		}
	}
	for id := range want {
		if !s.ackedLocked(a, id) {
			res.Acked = append(res.Acked, id)
		}
	}
	slices.Sort(res.Acked)
	if len(res.Acked) > 0 {
		if err := s.appendLocked(record{T: "ack", Agent: a.Name, IDs: res.Acked, At: s.now()}); err != nil {
			return AckResult{}, fmt.Errorf("acknowledge: %w", err)
		}
		s.applyAcksLocked(a, res.Acked, true)
	}
	res.Jumped = s.settleSeenLocked(a, true)
	res.Seen = a.marks.Seen
	if len(res.Acked) > 0 || res.Jumped {
		s.settleReachLocked()
		s.bumpLocked()
	}
	return res, nil
}

// applyAcksLocked records ids as acknowledged by a: in its set, as receipts on
// the messages (AckedBy) and, live (not on a replay), for their senders. The
// caller holds the lock.
func (s *Store) applyAcksLocked(a *agentEntry, ids []int64, live bool) {
	if a.acked == nil {
		a.acked = map[int64]bool{}
	}
	if s.ackedBy == nil {
		s.ackedBy = map[int64][]string{}
	}
	for _, id := range ids {
		if id > a.marks.Seen {
			a.acked[id] = true
		}
		if !slices.ContainsFunc(s.ackedBy[id], func(n string) bool { return strings.EqualFold(n, a.Name) }) {
			s.ackedBy[id] = append(s.ackedBy[id], a.Name)
		}
		if !live {
			continue
		}
		if m, ok := s.keptLocked(id); ok && m.From == FromAgent && m.Agent != "" && !strings.EqualFold(m.Agent, a.Name) {
			if s.receipts == nil {
				s.receipts = map[string][]Receipt{}
			}
			key := strings.ToLower(m.Agent)
			s.receipts[key] = append(s.receipts[key], Receipt{ID: id, Agent: a.Name})
		}
	}
}

// ackedLocked reports whether a acknowledged message id. The caller holds the
// lock.
func (s *Store) ackedLocked(a *agentEntry, id int64) bool {
	return id <= a.marks.Seen || a.acked[id]
}

// settleSeenLocked moves a's Seen cursor over the messages after it that are
// acknowledged, or not for it, up to the first one for it that is not (or,
// for a notice, has not been delivered), and forgets the acknowledgements
// below it. Past maxAckedAbove it jumps to the oldest acknowledgement it
// holds and reports so. write logs the new cursor (not on a replay, which
// works it out again). The caller holds the lock.
func (s *Store) settleSeenLocked(a *agentEntry, write bool) bool {
	before := a.marks.Seen
	jumped := false
	if len(a.acked) > maxAckedAbove {
		oldest := int64(0)
		for id := range a.acked {
			if oldest == 0 || id < oldest {
				oldest = id
			}
		}
		a.marks.Seen = max(a.marks.Seen, oldest)
		jumped = true
	}
	seen := a.marks.Seen
	start := sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID > seen })
	for _, m := range s.msgs[start:] {
		if m.ID > a.marks.Delivered {
			break
		}
		if For(m, a.Name) && m.Kind == "" && !a.acked[m.ID] {
			break
		}
		seen = m.ID
	}
	a.marks.Seen = max(a.marks.Seen, seen)
	if a.marks.Seen > before && write {
		_ = s.appendLocked(record{T: "mark", Kind: MarkSeen, UpTo: a.marks.Seen, Agent: a.Name, At: s.now()})
	}
	for id := range a.acked {
		if id <= a.marks.Seen {
			delete(a.acked, id)
		}
	}
	for id := range a.shown {
		if id <= a.marks.Seen {
			delete(a.shown, id)
		}
	}
	return jumped
}

// MarkShown records that a reply showed the agent called name these messages
// in full: an 'up to' may then pass another agent's (AckFor). The anonymous
// agent and unknown names keep nothing.
func (s *Store) MarkShown(name string, ids []int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.agentNamed(name)
	if name == "" || a == nil {
		return
	}
	if a.shown == nil {
		a.shown = map[int64]bool{}
	}
	for _, id := range ids {
		if id > a.marks.Seen && len(a.shown) < maxAckedAbove {
			a.shown[id] = true
		}
	}
}

// keptLocked is the message with id if memory still has it. The caller holds
// the lock.
func (s *Store) keptLocked(id int64) (Message, bool) {
	i := sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID >= id })
	if i < len(s.msgs) && s.msgs[i].ID == id {
		return s.msgs[i], true
	}
	return Message{}, false
}

// unackedLocked reports whether a named agent a message is for had it
// delivered and has not acknowledged it: such a message stays in memory
// (trimLocked), so it can be shown again in full. The caller holds the lock.
func (s *Store) unackedLocked(m Message) bool {
	if m.Kind != "" {
		return false
	}
	for _, a := range s.agents {
		if For(m, a.Name) && m.ID <= a.marks.Delivered && !s.ackedLocked(a, m.ID) {
			return true
		}
	}
	return false
}

// replayAck applies an "ack" line. The caller holds the lock (Open).
func (s *Store) replayAck(r record) bool {
	a := s.agentNamed(r.Agent)
	if a == nil || r.Agent == "" || len(r.IDs) == 0 {
		return false
	}
	s.applyAcksLocked(a, r.IDs, false)
	s.settleSeenLocked(a, false)
	return true
}

// AckedBy names the agents that acknowledged message id, in order.
func (s *Store) AckedBy(id int64) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ackedBy[id])
}

// AckedByAll is AckedBy for every message that has receipts (the page).
func (s *Store) AckedByAll() map[int64][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[int64][]string, len(s.ackedBy))
	for id, names := range s.ackedBy {
		out[id] = slices.Clone(names)
	}
	return out
}

// TakeReceipts returns, once, the acknowledgements others made of the agent
// called name's messages since it last asked, oldest first.
func (s *Store) TakeReceipts(name string) []Receipt {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.ToLower(name)
	out := s.receipts[key]
	delete(s.receipts, key)
	return out
}

// ackRecordsLocked are the lines a compaction writes for the acknowledgements:
// per agent, every message it acknowledged that memory keeps (the receipts),
// after the cursors. The caller holds the lock.
func (s *Store) ackRecordsLocked() []record {
	byAgent := map[string][]int64{}
	var names []string
	for _, m := range s.msgs {
		for _, name := range s.ackedBy[m.ID] {
			if s.agentNamed(name) == nil {
				continue
			}
			if _, ok := byAgent[name]; !ok {
				names = append(names, name)
			}
			byAgent[name] = append(byAgent[name], m.ID)
		}
	}
	for _, a := range s.agents {
		for id := range a.acked {
			if !slices.Contains(byAgent[a.Name], id) {
				if _, ok := byAgent[a.Name]; !ok {
					names = append(names, a.Name)
				}
				byAgent[a.Name] = append(byAgent[a.Name], id)
			}
		}
	}
	sort.Strings(names)
	out := make([]record, 0, len(names))
	for _, name := range names {
		ids := byAgent[name]
		slices.Sort(ids)
		out = append(out, record{T: "ack", Agent: name, IDs: slices.Compact(ids), At: s.now()})
	}
	return out
}
