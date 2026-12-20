// Package chat is the conversation between the person at the keyboard and the
// agent working through this server, and the TODO list they share.
//
// The log is one append-only JSONL file. A line is a message, a cursor mark,
// a change to the TODO list, or the epoch line that names this log, so a client
// can tell a fresh log from one it has already read. A message waits until
// someone it is for receives it: memory keeps the newest keepInMemory
// messages and, older than those, every one nobody it is for has had yet, up
// to MaxKept in all. Should more wait than that, the oldest go, and the
// agents they were for are told how many (TakeFor).
package chat

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Who wrote a message.
const (
	FromUser  = "user"
	FromAgent = "agent"
)

// Cursor kinds. Delivered and Seen count user messages: delivered means the
// message rode on a tool reply, seen means the agent's client showed it. Read
// counts agent messages the user has looked at.
const (
	MarkDelivered = "delivered"
	MarkSeen      = "seen"
	MarkRead      = "read"
)

// Lines older logs kept for how far the user's messages reached any agent
// (PageMarks). That is worked out from the agents' cursors now
// (settleReachLocked), so they are read and ignored.
const (
	markReachDelivered = "reach-delivered"
	markReachSeen      = "reach-seen"
)

const (
	// MaxText bounds one message. A chat message is a note, not a file.
	MaxText = 64 * 1024
	// FileName is the log inside the chat folder.
	FileName = "chat.jsonl"
	// keepInMemory bounds the history served from memory; older lines stay in
	// the file until the next compaction drops them, except those still
	// waiting for someone they are for (trimLocked).
	keepInMemory = 5000
	// MaxKept bounds the messages kept in all, those still waiting included.
	MaxKept = 20000
	// compactAbove is the file size past which Open rewrites the log with only
	// what is kept in memory.
	compactAbove = 8 << 20
)

// ErrClosed is returned once the store has been closed.
var ErrClosed = errors.New("chat is closed")

// Message kinds. A plain message has none; a TODO change is told in the chat
// as a message of kind KindTodo naming the item in Ref, and a change to the
// room (an agent joined, the lead changed) as one of kind KindRoom. Both are
// told once: they ask nothing.
const (
	KindTodo = "todo"
	KindRoom = "room"
)

// Message is one chat entry.
type Message struct {
	ID    int64     `json:"id"`
	From  string    `json:"from"`
	Text  string    `json:"text"`
	At    time.Time `json:"at"`
	Via   string    `json:"via,omitempty"`
	Agent string    `json:"agent,omitempty"`
	// To addresses the message, as settled when it was posted (addressLocked):
	// an agent's name, ToAll, or empty: from the user, to every agent (there
	// was no lead); from an agent, to the user.
	To   string `json:"to,omitempty"`
	Kind string `json:"kind,omitempty"`
	Ref  int64  `json:"ref,omitempty"`
	// Images are the pictures the user showed with it (images.go).
	Images []Image `json:"images,omitempty"`
}

// Marks are the cursors: the highest message id each side has reached.
type Marks struct {
	Delivered int64 `json:"delivered"`
	Seen      int64 `json:"seen"`
	Read      int64 `json:"read"`
}

// record is one line of the log.
type record struct {
	T       string  `json:"t"`
	Epoch   string  `json:"epoch,omitempty"`
	ID      int64   `json:"id,omitempty"`
	From    string  `json:"from,omitempty"`
	Text    string  `json:"text,omitempty"`
	Via     string  `json:"via,omitempty"`
	Agent   string  `json:"agent,omitempty"`
	To      string  `json:"to,omitempty"`
	Kind    string  `json:"k,omitempty"`
	UpTo    int64   `json:"upTo,omitempty"`
	MsgKind string  `json:"kind,omitempty"`
	Ref     int64   `json:"ref,omitempty"`
	Op      string  `json:"op,omitempty"`
	Status  string  `json:"status,omitempty"`
	Note    *string `json:"note,omitempty"`
	Owner   *string `json:"owner,omitempty"`
	// Origin is, on a todo line, the message the item came from (From is a
	// message's sender).
	Origin *int64 `json:"origin,omitempty"`
	// Side is, on a todo line, whether the item is a side item (TODO #153).
	Side   *bool   `json:"side,omitempty"`
	Images []Image `json:"images,omitempty"`
	By     string  `json:"by,omitempty"`
	// IDs are, on an ack line, the messages acknowledged (inbox.go).
	IDs []int64   `json:"ids,omitempty"`
	At  time.Time `json:"at"`
}

// Store is an open chat log. It is safe for concurrent use.
type Store struct {
	mu        sync.Mutex
	path      string
	file      *os.File
	epoch     string
	msgs      []Message
	lastID    int64
	lastUser  int64
	lastAgent int64
	// marks are the anonymous agent's cursors (and Read, the user's).
	marks Marks
	// reach is how far the user's messages reached agents they are for,
	// named or not: the page's ticks (settleReachLocked).
	reach   Marks
	version int64
	changed chan struct{}
	closed  bool
	skipped int
	now     func() time.Time
	// The TODO list: items by id, and the highest id ever given.
	todos    map[int64]*Item
	lastTodo int64
	// retracted names the latest messages the user took back before the
	// agent had them, for pages still showing them.
	retracted []int64
	// agents are the named participants, by lowercased name (agents.go).
	agents map[string]*agentEntry
	// day is the user's stop, the sign-offs and the hand-off (day.go);
	// opened is when the log was opened, the last sight of an agent that
	// has not called since (LastSeen).
	day    Day
	opened time.Time
	// keep and maxKept bound the messages in memory (trimLocked), and
	// waiting is how many older ones the last trim kept for those still
	// to have them: the next trim comes a tenth of keep past both.
	keep, maxKept, waiting int
	// trims counts trimLocked's runs, for a test to see them come in steps.
	trims int
	// anonymousCalled is whether the anonymous agent had a message in this
	// process: in a room, only then is it owed the messages to everyone.
	anonymousCalled bool
	// lost are messages that went from memory before anyone they were for
	// had them, without their text: those agents are told how many.
	lost []Message
	// openLog opens the log for appending (a test makes it fail).
	openLog func(path string) (*os.File, error)
	// takenBack are the ids of every message taken back since the log was
	// read, so one older than memory is not read again from the log
	// (Message): its line stays there until a compaction.
	takenBack map[int64]bool
	// ackedBy names, per message, the agents that acknowledged it, and
	// receipts are those acknowledgements not yet told to their senders
	// (inbox.go, TODO #865).
	ackedBy  map[int64][]string
	receipts map[string][]Receipt
}

// openForAppend opens the log at path for appending, creating it.
func openForAppend(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

// Open loads the log in dir, creating it when missing.
func Open(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("chat folder is not set")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create chat folder: %w", err)
	}
	s := &Store{path: filepath.Join(dir, FileName), changed: make(chan struct{}), now: time.Now,
		todos: map[int64]*Item{}, agents: map[string]*agentEntry{}, keep: keepInMemory, maxKept: MaxKept,
		takenBack: map[int64]bool{}, openLog: openForAppend}
	size, partial, err := s.load()
	if err != nil {
		return nil, err
	}
	s.opened = s.now().UTC()
	s.settleReachLocked()
	// Replayed with the cursors as they stood line by line; now they are all
	// known.
	s.trimLocked()
	if size > compactAbove {
		if err := s.compact(); err != nil {
			return nil, err
		}
		partial = false
	}
	file, err := s.openLog(s.path)
	if err != nil {
		return nil, fmt.Errorf("open chat log: %w", err)
	}
	s.file = file
	if partial {
		// A crash mid-line left a fragment; start the next record on its own line.
		if _, err := file.Write([]byte("\n")); err != nil {
			_ = file.Close()
			return nil, fmt.Errorf("repair chat log: %w", err)
		}
	}
	if s.epoch == "" {
		s.epoch = newEpoch()
		if err := s.appendLocked(record{T: "epoch", Epoch: s.epoch, At: s.now()}); err != nil {
			_ = file.Close()
			return nil, err
		}
	}
	return s, nil
}

// load replays the log. It reports the file size and whether the last line was
// cut short.
func (s *Store) load() (int64, bool, error) {
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("read chat log: %w", err)
	}
	defer func() { _ = f.Close() }()

	var size int64
	partial := false
	reader := bufio.NewReader(f)
	for {
		line, err := reader.ReadBytes('\n')
		size += int64(len(line))
		if len(line) > 0 {
			partial = line[len(line)-1] != '\n'
			s.replay(bytes.TrimSpace(line))
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return 0, false, fmt.Errorf("read chat log: %w", err)
		}
	}
	return size, partial, nil
}

func (s *Store) replay(line []byte) {
	if len(line) == 0 {
		return
	}
	var r record
	if err := json.Unmarshal(line, &r); err != nil {
		s.skipped++
		return
	}
	switch r.T {
	case "epoch":
		if s.epoch == "" {
			s.epoch = r.Epoch
		}
	case "msg":
		if r.ID <= s.lastID || (r.From != FromUser && r.From != FromAgent) {
			s.skipped++
			return
		}
		s.remember(Message{ID: r.ID, From: r.From, Text: r.Text, At: r.At, Via: r.Via, Agent: r.Agent, To: r.To, Kind: r.MsgKind, Ref: r.Ref, Images: r.Images})
	case "mark":
		switch {
		case r.Kind == markReachDelivered || r.Kind == markReachSeen:
			// Worked out once the log is read (Open).
		case r.Agent == "":
			s.advance(r.Kind, r.UpTo)
		default:
			if a := s.agentNamed(r.Agent); a != nil {
				advanceMarks(&a.marks, r.Kind, r.UpTo)
			}
		}
	case "agent":
		if !s.applyAgent(r) {
			s.skipped++
		}
	case "todo":
		if !s.applyTodo(r) {
			s.skipped++
		}
	case "day":
		if !s.applyDay(r) {
			s.skipped++
		}
	case "ack":
		if !s.replayAck(r) {
			s.skipped++
		}
	case "retract":
		s.forget(r.ID)
	case "seq":
		// Ids handed out before a compaction dropped their messages.
		s.lastID = max(s.lastID, r.ID)
	default:
		s.skipped++
	}
}

func (s *Store) remember(m Message) {
	s.msgs = append(s.msgs, m)
	// A tenth over the bound before trimming, so posting and replaying a
	// long log stay linear.
	if len(s.msgs) > s.waiting+s.keep+s.keep/10 {
		s.trimLocked()
	}
	s.lastID = m.ID
	if m.From == FromUser {
		s.lastUser = m.ID
	} else {
		s.lastAgent = m.ID
	}
}

// trimLocked drops the oldest messages past the newest keep, but not those
// nobody they are for has had yet (waitingLocked): those stay, up to maxKept
// messages in all. Past that the oldest go anyway. A message that goes before
// an agent it is for had it (one to everyone that another agent got, or one
// past the bound) is noted as lost, so that agent hears how many (TakeFor).
// The caller holds the lock.
func (s *Store) trimLocked() {
	s.trims++
	cut := len(s.msgs) - s.keep
	if cut <= 0 {
		s.waiting = 0
		return
	}
	var kept, gone []Message
	for _, m := range s.msgs[:cut] {
		if s.waitingLocked(m) {
			kept = append(kept, m)
		} else if s.owedLocked(m) {
			gone = append(gone, m)
		}
	}
	if over := len(kept) + s.keep - s.maxKept; over > 0 {
		gone = append(gone, kept[:over]...)
		kept = kept[over:]
	}
	sort.Slice(gone, func(i, j int) bool { return gone[i].ID < gone[j].ID })
	for _, m := range gone {
		s.lost = append(s.lost, Message{ID: m.ID, From: m.From, Agent: m.Agent, To: m.To, Kind: m.Kind})
	}
	if extra := len(s.lost) - s.maxKept; extra > 0 {
		s.lost = append([]Message(nil), s.lost[extra:]...)
	}
	s.msgs = append(kept, s.msgs[cut:]...)
	s.waiting = len(kept)
	// Receipts go with their messages (inbox.go).
	for id := range s.ackedBy {
		if _, ok := s.keptLocked(id); !ok {
			delete(s.ackedBy, id)
		}
	}
}

// owedLocked reports whether an agent a message is for, the anonymous one or
// one in the room, has not had it yet. In a room the anonymous one counts
// only once it has had a message in this process: nobody may be anonymous
// there, and its cursor, left where an agent before rooms stopped, would
// make every message to everyone owed. The caller holds the lock.
func (s *Store) owedLocked(m Message) bool {
	anonymous := len(s.agents) == 0 || s.anonymousCalled
	if anonymous && For(m, "") && m.ID > s.marks.Delivered {
		return true
	}
	for _, a := range s.agents {
		if For(m, a.Name) && m.ID > a.marks.Delivered {
			return true
		}
	}
	return false
}

// waitingLocked reports whether nobody a message is for has had it yet: no
// agent it is for (the user's, or another agent's to it or to everyone),
// or, for an agent's message to the user, not the user (read). A message for
// an agent no longer in the room waits for nobody. The caller holds the lock.
func (s *Store) waitingLocked(m Message) bool {
	if s.unackedLocked(m) {
		return true // still to be acknowledged: shown again in full until then (TODO #865)
	}
	switch {
	case m.From == FromUser:
		return !s.reachedLocked(m) && s.receivableLocked(m)
	case m.To == "":
		return m.ID > s.marks.Read
	}
	if !strings.EqualFold(m.To, ToAll) && s.agentNamed(m.To) == nil {
		return false
	}
	for _, a := range s.agents {
		if m.ID <= a.marks.Delivered && For(m, a.Name) {
			return false
		}
	}
	return true
}

// forget drops a message from memory and keeps the newest user id right.
// The caller holds the lock.
func (s *Store) forget(id int64) (Message, bool) {
	// Even when memory no longer has it: a retract line replayed for a
	// message that left memory first must not let Message read it from the
	// log.
	s.takenBack[id] = true
	at := sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID >= id })
	if at == len(s.msgs) || s.msgs[at].ID != id {
		return Message{}, false
	}
	m := s.msgs[at]
	s.msgs = append(s.msgs[:at], s.msgs[at+1:]...)
	if m.From == FromUser && m.ID == s.lastUser {
		s.lastUser = 0
		for i := len(s.msgs) - 1; i >= 0; i-- {
			if s.msgs[i].From == FromUser {
				s.lastUser = s.msgs[i].ID
				break
			}
		}
	}
	s.retracted = append(s.retracted, id)
	if len(s.retracted) > 200 {
		s.retracted = append([]int64(nil), s.retracted[len(s.retracted)-200:]...)
	}
	return m, true
}

// Retract takes back a message of the user's that no agent has received yet,
// a slip caught in time. It refuses one already delivered.
func (s *Store) Retract(id int64) (Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Message{}, ErrClosed
	}
	at := sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID >= id })
	if at == len(s.msgs) || s.msgs[at].ID != id {
		return Message{}, fmt.Errorf("no message #%d", id)
	}
	m := s.msgs[at]
	switch {
	case m.From != FromUser || m.Kind != "":
		return Message{}, fmt.Errorf("#%d is not a message of yours to take back", id)
	case s.reachedLocked(m):
		return Message{}, fmt.Errorf("#%d already reached the agent", id)
	}
	if err := s.appendLocked(record{T: "retract", ID: id, At: s.now()}); err != nil {
		return Message{}, err
	}
	s.forget(id)
	// The message it took back may have held the page's ticks back.
	s.settleReachLocked()
	s.bumpLocked()
	return m, nil
}

// Retracted names the latest messages taken back.
func (s *Store) Retracted() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int64(nil), s.retracted...)
}

// Clear deletes every message, waiting ones included, and reports how many
// went. The TODO list and the cursors stay, and ids keep counting, so a new
// message never takes an old one's number. The log starts a new epoch: pages
// reload and clients drop what they hold of the old conversation.
func (s *Store) Clear() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, ErrClosed
	}
	msgs, epoch := s.msgs, s.epoch
	s.msgs, s.epoch = nil, newEpoch()
	if err := s.compact(); err != nil {
		s.msgs, s.epoch = msgs, epoch
		return 0, err
	}
	// The pictures go with the messages that showed them.
	s.dropImagesLocked(msgs)
	s.lastUser, s.lastAgent, s.retracted, s.lost, s.waiting = 0, 0, nil, nil, 0
	s.bumpLocked()
	return len(msgs), nil
}

// advance moves one of the anonymous agent's cursors (or the user's read one)
// forward and reports whether it moved. Seen implies delivered, so a seen mark
// drags the delivered cursor along.
func (s *Store) advance(kind string, upTo int64) bool {
	switch kind {
	case MarkDelivered:
		if upTo > s.marks.Delivered {
			s.marks.Delivered = upTo
			return true
		}
	case MarkSeen:
		moved := false
		if upTo > s.marks.Seen {
			s.marks.Seen = upTo
			moved = true
		}
		if upTo > s.marks.Delivered {
			s.marks.Delivered = upTo
			moved = true
		}
		return moved
	case MarkRead:
		if upTo > s.marks.Read {
			s.marks.Read = upTo
			return true
		}
	}
	return false
}

// compact rewrites the log with the epoch, the kept messages and the cursors.
func (s *Store) compact() error {
	if s.epoch == "" {
		s.epoch = newEpoch()
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	at := s.now()
	_ = enc.Encode(record{T: "epoch", Epoch: s.epoch, At: at})
	for _, m := range s.msgs {
		_ = enc.Encode(messageRecord(m))
	}
	if len(s.msgs) == 0 || s.msgs[len(s.msgs)-1].ID < s.lastID {
		// A taken-back message's id is never handed out again.
		_ = enc.Encode(record{T: "seq", ID: s.lastID, At: at})
	}
	items := s.todoList()
	for _, item := range items {
		// Its earlier notes first, then each newer one over it, so the
		// versions a restore takes back outlive the compaction (TODO #364).
		notes := append(append([]string(nil), item.history...), item.Note)
		note := notes[0]
		by := item.By
		if item.Agent != "" {
			by += ":" + item.Agent
		}
		add := record{T: "todo", Op: opAdd, ID: item.ID, Text: item.Text, Status: item.Status, Note: &note, By: by, At: item.Created}
		if item.Owner != "" {
			owner := item.Owner
			add.Owner = &owner
		}
		if item.From > 0 {
			from := item.From
			add.Origin = &from
		}
		if item.Side {
			side := true
			add.Side = &side
		}
		_ = enc.Encode(add)
		for _, newer := range notes[1:] {
			_ = enc.Encode(record{T: "todo", Op: opSet, ID: item.ID, Note: &newer, By: item.By, At: item.Updated})
		}
		if !item.Updated.Equal(item.Created) {
			_ = enc.Encode(record{T: "todo", Op: opSet, ID: item.ID, By: item.By, At: item.Updated})
		}
	}
	if s.lastTodo > 0 && (len(items) == 0 || items[len(items)-1].ID < s.lastTodo) {
		// A deleted item's id is never handed out again either.
		_ = enc.Encode(record{T: "todo", Op: opSeq, ID: s.lastTodo, At: at})
	}
	for _, mark := range []struct {
		kind string
		upTo int64
	}{{MarkDelivered, s.marks.Delivered}, {MarkSeen, s.marks.Seen}, {MarkRead, s.marks.Read}} {
		if mark.upTo > 0 {
			_ = enc.Encode(record{T: "mark", Kind: mark.kind, UpTo: mark.upTo, At: at})
		}
	}
	lead, helper := "", ""
	for _, a := range s.agents {
		_ = enc.Encode(record{T: "agent", Op: opAdd, Agent: a.Name, Text: a.keyHash, At: a.Joined})
		for _, mark := range []struct {
			kind string
			upTo int64
		}{{MarkDelivered, a.marks.Delivered}, {MarkSeen, a.marks.Seen}} {
			if mark.upTo > 0 {
				_ = enc.Encode(record{T: "mark", Kind: mark.kind, UpTo: mark.upTo, Agent: a.Name, At: at})
			}
		}
		if a.Lead {
			lead = a.Name
		}
		if a.Helper {
			helper = a.Name
		}
	}
	if lead != "" {
		_ = enc.Encode(record{T: "agent", Op: opLead, Agent: lead, At: at})
	}
	if helper != "" {
		_ = enc.Encode(record{T: "agent", Op: opHelper, Agent: helper, At: at})
	}
	for _, r := range s.ackRecordsLocked() {
		_ = enc.Encode(r)
	}
	// The day: its stop, the sign-offs and the latest hand-off (TODO #373).
	if !s.day.Stopped.IsZero() {
		_ = enc.Encode(record{T: "day", Op: opStop, By: FromUser, At: s.day.Stopped})
	}
	for _, name := range s.day.SignedOff {
		_ = enc.Encode(record{T: "day", Op: opSignOff, Agent: name, At: at})
	}
	if !s.day.HandoffAt.IsZero() {
		_ = enc.Encode(record{T: "day", Op: opHandoff, Text: s.day.Handoff, At: s.day.HandoffAt})
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o600); err != nil {
		return fmt.Errorf("compact chat log: %w", err)
	}
	// Windows cannot replace a file that is open, and elsewhere the handle
	// would keep appending to the replaced file: close it for the rename and
	// open the new log after it.
	reopen := s.file != nil
	if reopen {
		_ = s.file.Close()
		s.file = nil
	}
	renameErr := os.Rename(tmp, s.path)
	if renameErr != nil {
		_ = os.Remove(tmp)
	}
	if reopen {
		// One that fails is opened again by the next write (appendLocked):
		// the log on disk is the new one, so the compaction stands.
		if file, err := s.openLog(s.path); err == nil {
			s.file = file
		}
	}
	if renameErr != nil {
		return fmt.Errorf("compact chat log: %w", renameErr)
	}
	s.pruneImagesLocked()
	return nil
}

// appendLocked writes one line to the log, opening it first if a compaction
// could not reopen it. The caller holds the lock.
func (s *Store) appendLocked(r record) error {
	if s.closed {
		return ErrClosed
	}
	if s.file == nil {
		file, err := s.openLog(s.path)
		if err != nil {
			return fmt.Errorf("write chat log: %w", err)
		}
		s.file = file
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if _, err := s.file.Write(line); err != nil {
		return fmt.Errorf("write chat log: %w", err)
	}
	return nil
}

// bumpLocked wakes everyone waiting for a change.
func (s *Store) bumpLocked() {
	s.version++
	close(s.changed)
	s.changed = make(chan struct{})
}

// Close stops the store and wakes every waiter.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.bumpLocked()
	if s.file == nil {
		return nil
	}
	err := s.file.Close()
	s.file = nil
	return err
}

// Path is the log file.
func (s *Store) Path() string { return s.path }

// Epoch names this log. It changes only when the log is started afresh or
// cleared.
func (s *Store) Epoch() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.epoch
}

// Skipped counts unreadable lines found while loading.
func (s *Store) Skipped() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.skipped
}

// Post appends a message.
func (s *Store) Post(from, text, via, agent string) (Message, error) {
	return s.PostAt(from, text, via, agent, time.Time{})
}

// PostAt appends a message written at a known time; a zero time means now.
func (s *Store) PostAt(from, text, via, agent string, at time.Time) (Message, error) {
	return s.post(from, text, via, agent, "", nil, at)
}

// PostTo appends a message addressed to an agent by name, to everyone
// (ToAll), or, from an agent, to the user (ToUser); an empty to is the default
// audience (addressLocked).
func (s *Store) PostTo(from, text, via, agent, to string) (Message, error) {
	return s.post(from, text, via, agent, to, nil, time.Time{})
}

// PostImages is PostTo with images saved before (SaveImage), named; the text
// may then be empty.
func (s *Store) PostImages(from, text, via, agent, to string, images []string) (Message, error) {
	return s.post(from, text, via, agent, to, images, time.Time{})
}

// ToUser addresses an agent's message to the user alone, past the lead.
const ToUser = FromUser

// addressLocked settles where a message goes. With a lead, the room talks
// through it: the user's messages go to the lead, and the other agents' too,
// unless they name someone; the lead's go to the user. Without a lead the
// user's go to every agent and an agent's to the user. The caller holds the
// lock.
func (s *Store) addressLocked(from, agent, to string) (string, error) {
	to = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(to), "@"))
	switch {
	case strings.EqualFold(to, ToAll):
		return ToAll, nil
	case strings.EqualFold(to, ToUser):
		if from == FromUser {
			return "", errors.New("write to an agent by name, or to all")
		}
		return "", nil
	case to != "":
		known := s.agentNamed(to)
		if known == nil {
			return "", fmt.Errorf("no agent called %q has joined", to)
		}
		return known.Name, nil
	}
	lead := s.leadLocked()
	switch {
	case lead == nil:
		return "", nil
	case from == FromUser:
		return lead.Name, nil
	case agent != "" && s.agentNamed(agent) != nil && !strings.EqualFold(agent, lead.Name):
		return lead.Name, nil
	}
	return "", nil
}

func (s *Store) post(from, text, via, agent, to string, images []string, at time.Time) (Message, error) {
	if from != FromUser && from != FromAgent {
		return Message{}, fmt.Errorf("unknown sender %q", from)
	}
	text = strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), " \t\r\n")
	text = strings.TrimLeft(text, "\r\n")
	if strings.TrimSpace(text) == "" && len(images) == 0 {
		return Message{}, errors.New("message is empty")
	}
	if len(text) > MaxText {
		return Message{}, fmt.Errorf("message is %d bytes; the limit is %d", len(text), MaxText)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Message{}, ErrClosed
	}
	to, err := s.addressLocked(from, agent, to)
	if err != nil {
		return Message{}, err
	}
	var pictures []Image
	if len(images) > 0 {
		if pictures, err = s.imagesFor(images); err != nil {
			return Message{}, err
		}
	}
	if at.IsZero() {
		at = s.now()
	}
	m := Message{ID: s.lastID + 1, From: from, Text: text, At: at.UTC().Round(time.Millisecond), Via: via, Agent: agent, To: to, Images: pictures}
	if err := s.appendLocked(messageRecord(m)); err != nil {
		return Message{}, err
	}
	s.remember(m)
	s.bumpLocked()
	return m, nil
}

// messageRecord is the log line for a message.
func messageRecord(m Message) record {
	return record{T: "msg", ID: m.ID, From: m.From, Text: m.Text, Via: m.Via, Agent: m.Agent, To: m.To,
		MsgKind: m.Kind, Ref: m.Ref, Images: m.Images, At: m.At}
}

// postLocked appends a message the store writes itself, a TODO change told in
// the chat. The caller holds the lock and bumps the version.
func (s *Store) postLocked(m Message) (Message, error) {
	m.ID = s.lastID + 1
	if m.At.IsZero() {
		m.At = s.now()
	}
	m.At = m.At.UTC().Round(time.Millisecond)
	if err := s.appendLocked(messageRecord(m)); err != nil {
		return Message{}, err
	}
	s.remember(m)
	return m, nil
}

// Mark advances a cursor, never past the newest message. It reports whether the
// cursor moved.
func (s *Store) Mark(kind string, upTo int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.markLocked(kind, upTo)
}

// markLocked is Mark for a caller that holds the lock.
func (s *Store) markLocked(kind string, upTo int64) bool {
	if s.closed {
		return false
	}
	switch kind {
	case MarkDelivered, MarkSeen:
		upTo = min(upTo, s.lastUser)
	case MarkRead:
		upTo = min(upTo, s.lastAgent)
	default:
		return false
	}
	before := s.marks
	if !s.advance(kind, upTo) {
		return false
	}
	if kind != MarkRead {
		s.anonymousCalled = true
	}
	at := s.now()
	if s.marks.Delivered != before.Delivered && kind == MarkSeen {
		_ = s.appendLocked(record{T: "mark", Kind: MarkDelivered, UpTo: s.marks.Delivered, At: at})
	}
	if kind != MarkSeen || s.marks.Seen != before.Seen {
		_ = s.appendLocked(record{T: "mark", Kind: kind, UpTo: upTo, At: at})
	}
	s.settleReachLocked()
	s.bumpLocked()
	return true
}

// Marks returns the anonymous agent's cursors and the user's read one.
func (s *Store) Marks() Marks {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.marks
}

// PageMarks are the cursors the page shows: how far the user's messages
// reached, and were acknowledged by, agents they are for, named or not
// (settleReachLocked), and what the user read.
func (s *Store) PageMarks() Marks {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Marks{Delivered: s.reach.Delivered, Seen: s.reach.Seen, Read: s.marks.Read}
}

// Ticks are what the page shows on the user's messages: the cursors
// (PageMarks), and past them the messages that got there on their own while
// an earlier one still waits, for an agent that has not called since.
type Ticks struct {
	Marks
	// Reached names the user's messages past Delivered that reached an
	// agent they are for, and Acked those past Seen that one acknowledged.
	Reached []int64 `json:"reached,omitempty"`
	Acked   []int64 `json:"acked,omitempty"`
}

// PageTicks returns the page's cursors and the messages past them that got
// there on their own.
func (s *Store) PageTicks() Ticks {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Ticks{
		Marks:   Marks{Delivered: s.reach.Delivered, Seen: s.reach.Seen, Read: s.marks.Read},
		Reached: s.pastLocked(s.reach.Delivered, s.reachedLocked),
		Acked:   s.pastLocked(s.reach.Seen, s.seenLocked),
	}
}

// pastLocked lists the user's messages after from that got, by got's
// measure. The caller holds the lock.
func (s *Store) pastLocked(from int64, got func(Message) bool) []int64 {
	var out []int64
	start := sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID > from })
	for _, m := range s.msgs[start:] {
		if m.From == FromUser && got(m) {
			out = append(out, m.ID)
		}
	}
	return out
}

// reachedLocked reports whether a message of the user's reached an agent it is
// for. The caller holds the lock.
func (s *Store) reachedLocked(m Message) bool {
	if m.ID <= s.marks.Delivered && For(m, "") {
		return true
	}
	for _, a := range s.agents {
		if m.ID <= a.marks.Delivered && For(m, a.Name) {
			return true
		}
	}
	return false
}

// seenLocked reports whether an agent a message of the user's is for has
// acknowledged it. The caller holds the lock.
func (s *Store) seenLocked(m Message) bool {
	if m.ID <= s.marks.Seen && For(m, "") {
		return true
	}
	for _, a := range s.agents {
		if m.ID <= a.marks.Seen && For(m, a.Name) {
			return true
		}
	}
	return false
}

// receivableLocked reports whether some agent can still receive a message of
// the user's: it is for everyone, or for an agent in the room. The caller
// holds the lock.
func (s *Store) receivableLocked(m Message) bool {
	return m.To == "" || strings.EqualFold(m.To, ToAll) || s.agentNamed(m.To) != nil
}

// settleReachLocked moves the page's cursors (reach) over the user's messages
// that reached an agent they are for, up to the first one that has not. One
// agent's cursor passing a message for another says nothing of it: the
// user's message to the lead showed seen once another agent had a later one.
// A message for an agent no longer in the room holds nothing back. The
// caller holds the lock.
func (s *Store) settleReachLocked() {
	s.reach.Delivered = s.reachUpToLocked(s.reach.Delivered, s.reachedLocked)
	s.reach.Seen = s.reachUpToLocked(s.reach.Seen, s.seenLocked)
}

// reachUpToLocked is how far past from the user's messages are all got, by
// got's measure. The caller holds the lock.
func (s *Store) reachUpToLocked(from int64, got func(Message) bool) int64 {
	upTo := from
	start := sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID > from })
	for _, m := range s.msgs[start:] {
		switch {
		case m.From != FromUser:
		case got(m):
			upTo = m.ID
		case s.receivableLocked(m):
			return upTo
		}
	}
	return upTo
}

// Waiting counts the user's messages no agent has received yet. Ids are no
// measure: agent messages and taken-back ones use them too.
func (s *Store) Waiting() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID > s.reach.Delivered })
	n := 0
	for _, m := range s.msgs[start:] {
		if m.From == FromUser && !s.reachedLocked(m) {
			n++
		}
	}
	return n
}

// Unanswered returns up to limit of the user's messages that rode on a reply
// but that the agent has not acknowledged yet (delivered, not seen), oldest
// first, and whether more exist. TODO list changes are not among them: they
// tell, they ask nothing.
func (s *Store) Unanswered(limit int) ([]Message, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 50
	}
	start := sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID > s.marks.Seen })
	var out []Message
	for _, m := range s.msgs[start:] {
		if m.ID > s.marks.Delivered {
			break
		}
		if m.From != FromUser || m.Kind != "" || !For(m, "") {
			continue
		}
		if len(out) == limit {
			return out, true
		}
		out = append(out, m)
	}
	return out, false
}

// LastID is the newest message id from one sender, or from anyone when from is
// empty.
func (s *Store) LastID(from string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch from {
	case FromUser:
		return s.lastUser
	case FromAgent:
		return s.lastAgent
	default:
		return s.lastID
	}
}

// Version counts changes, including Touch.
func (s *Store) Version() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.version
}

// Touch wakes waiters without writing anything, for state kept elsewhere such
// as what the agent is doing.
func (s *Store) Touch() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.bumpLocked()
	}
}

// After returns up to limit messages newer than id, from one sender or from
// both when from is empty, and whether more follow.
func (s *Store) After(id int64, from string, limit int) ([]Message, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 50
	}
	start := sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID > id })
	var out []Message
	for _, m := range s.msgs[start:] {
		if from != "" && m.From != from {
			continue
		}
		if len(out) == limit {
			return out, true
		}
		out = append(out, m)
	}
	return out, false
}

// Message finds a message by id: in memory, else in the log, which keeps one
// older than memory until the next compaction (on Clear, or at a start past
// compactAbove). A finding an item names (from #N) is read again that way.
func (s *Store) Message(id int64) (Message, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID >= id })
	if at < len(s.msgs) && s.msgs[at].ID == id {
		return s.msgs[at], true
	}
	if id <= 0 || id > s.lastID || s.takenBack[id] {
		return Message{}, false
	}
	// Under the lock: no compaction renames the log meanwhile (Windows
	// cannot rename a file open for reading), and the scan stops at the id.
	return s.messageInLogLocked(id)
}

// messageInLogLocked reads the log up to the message with this id. Messages
// are in the log in id order, so the scan stops at the first one past it.
// The caller holds the lock.
func (s *Store) messageInLogLocked(id int64) (Message, bool) {
	f, err := os.Open(s.path)
	if err != nil {
		return Message{}, false
	}
	defer func() { _ = f.Close() }()
	reader := bufio.NewReader(f)
	for {
		line, err := reader.ReadBytes('\n')
		if bytes.HasPrefix(line, msgLinePrefix) {
			// Only the line asked for is decoded: decoding each one held
			// the lock 45 ms on an 11 MB log, reading the ids 10.
			if at, ok := msgLineID(line); ok && at != id {
				if at > id {
					return Message{}, false
				}
				continue
			}
			var r record
			if json.Unmarshal(bytes.TrimSpace(line), &r) == nil {
				switch {
				case r.ID == id:
					return Message{ID: r.ID, From: r.From, Text: r.Text, At: r.At, Via: r.Via, Agent: r.Agent, To: r.To, Kind: r.MsgKind, Ref: r.Ref, Images: r.Images}, true
				case r.ID > id:
					return Message{}, false
				}
			}
		}
		if err != nil {
			return Message{}, false
		}
	}
}

// msgLinePrefix starts every message's line, msgIDPrefix the ones laid out
// as the store writes them, with the id next.
var msgLinePrefix, msgIDPrefix = []byte(`{"t":"msg"`), []byte(`{"t":"msg","id":`)

// msgLineID reads the id at the start of a message's line, ok false for a
// line laid out otherwise (then it is decoded).
func msgLineID(line []byte) (int64, bool) {
	rest, ok := bytes.CutPrefix(line, msgIDPrefix)
	if !ok {
		return 0, false
	}
	var id int64
	n := 0
	for ; n < len(rest) && n < 18 && rest[n] >= '0' && rest[n] <= '9'; n++ {
		id = id*10 + int64(rest[n]-'0')
	}
	if n == 0 || n == len(rest) || (rest[n] != ',' && rest[n] != '}') {
		return 0, false
	}
	return id, true
}

// Before returns up to limit messages older than id (newest when id is zero or
// less), oldest first, and whether older ones exist.
func (s *Store) Before(id int64, limit int) ([]Message, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 50
	}
	end := len(s.msgs)
	if id > 0 {
		end = sort.Search(len(s.msgs), func(i int) bool { return s.msgs[i].ID >= id })
	}
	start := max(0, end-limit)
	return append([]Message(nil), s.msgs[start:end]...), start > 0
}

// Search returns up to limit messages, newest first, whose text holds every
// word of query, ignoring case, and how many match in all.
func (s *Store) Search(query string, limit int) ([]Message, int) {
	words := strings.Fields(strings.ToLower(query))
	if len(words) == 0 {
		return nil, 0
	}
	if limit <= 0 {
		limit = 100
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Message
	total := 0
	for i := len(s.msgs) - 1; i >= 0; i-- {
		text := strings.ToLower(s.msgs[i].Text)
		hit := true
		for _, w := range words {
			if !strings.Contains(text, w) {
				hit = false
				break
			}
		}
		if !hit {
			continue
		}
		total++
		if len(out) < limit {
			out = append(out, s.msgs[i])
		}
	}
	return out, total
}

// Changed returns a channel that is closed at the next change.
func (s *Store) Changed() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changed
}

// Closed reports whether Close has run.
func (s *Store) Closed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// WaitFor blocks until cond holds, the store closes, ctx ends or d passes, and
// returns cond's final answer.
func (s *Store) WaitFor(ctx context.Context, d time.Duration, cond func() bool) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for {
		// Take the channel before testing, so a change between the test and
		// the wait still wakes us.
		changed := s.Changed()
		if cond() {
			return true
		}
		if s.Closed() {
			return false
		}
		select {
		case <-changed:
		case <-timer.C:
			return cond()
		case <-ctx.Done():
			return false
		}
	}
}

// UserSignal returns a channel closed when a message for the agent called
// name (LastFor; empty for the anonymous agent) newer than after exists. The
// watch ends with ctx, so cancel it when done.
func (s *Store) UserSignal(ctx context.Context, name string, after int64) <-chan struct{} {
	signal := make(chan struct{})
	go func() {
		if s.WaitFor(ctx, 365*24*time.Hour, func() bool { return s.LastFor(name) > after }) {
			close(signal)
		}
	}()
	return signal
}

func newEpoch() string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}
