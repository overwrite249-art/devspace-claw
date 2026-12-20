package chat

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// The TODO list the user and the agent share. Requests made in passing got
// lost in a long chat; an item stays on the list, with its status, until one
// of them finishes or deletes it. Every change is a line of the log, and is
// also told in the chat as a message of kind KindTodo, so the agent hears of
// the user's changes the way it hears of their messages, and the user sees
// the agent's.

// Item statuses, as the user named them: pending, in work, finished.
const (
	StatusPending = "pending"
	StatusWorking = "working"
	StatusDone    = "done"
)

const (
	// MaxTodoText bounds an item: one line of work, not a document.
	MaxTodoText = 2000
	// MaxTodoNote bounds the note an item carries.
	MaxTodoNote = 4000

	opAdd = "add"
	opSet = "set"
	opDel = "del"
	// opSeq keeps, across a compaction, the highest id given to an item
	// since deleted, so that id is never given again.
	opSeq = "seq"
)

// ErrNoSuchItem is returned for an id that is not on the list.
var ErrNoSuchItem = errors.New("no such TODO item")

// Item is one entry of the TODO list.
type Item struct {
	ID     int64  `json:"id"`
	Text   string `json:"text"`
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
	By     string `json:"by"`
	// Agent names the agent that made it, when a named one did.
	Agent string `json:"agent,omitempty"`
	// Owner is the agent the item is given to (the lead hands out work).
	Owner string `json:"owner,omitempty"`
	// From is the message the item came from, a finding say, so it can be
	// read again however far back the chat it is.
	From int64 `json:"from,omitempty"`
	// Side marks read-only work (a review, a hunt, docs) an agent takes
	// while its build runs (TODO #153).
	Side    bool      `json:"side,omitempty"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
	// history is the item's earlier notes, oldest first, the last
	// NoteVersions of them: a note overwritten by mistake comes back
	// (Change.Restore, TODO #364). The log holds them; the list shows none.
	history []string
}

// NoteVersions is how many earlier notes an item keeps.
const NoteVersions = 3

// NoteVersion is earlier note n of the item (1 the newest), if it keeps one.
func (it Item) NoteVersion(n int) (string, bool) {
	if n < 1 || n > len(it.history) {
		return "", false
	}
	return it.history[len(it.history)-n], true
}

// Change is what one update sets; a nil field stays as it is.
type Change struct {
	Text   *string
	Status *string
	Note   *string
	// Owner gives the item to an agent by name; empty takes it back.
	Owner *string
	// From names the message the item came from; 0 clears it.
	From *int64
	// AddNote is a line added under the note, with who and when: a set Note
	// replaces the whole note, so "fixed in <hash>" wiped a finding's
	// details. After Note, when both are given.
	AddNote *string
	// Side marks a side item (true) or not (false).
	Side *bool
	// Expect is the item's first words as the caller read them: a change
	// to an item that starts otherwise is refused, so a wrong id fails
	// rather than overwrites another item (Mike #7639, TODO #364).
	Expect *string
	// Restore puts earlier note n back (1 the newest), the owner's, the
	// lead's or the user's to do; not with Note or AddNote.
	Restore *int
}

// ErrNotYours is a change only an item's owner, its finder or the lead may
// make (and the user, on the page).
var ErrNotYours = errors.New("not yours to change")

// NormalizeStatus reads a status the way people write it ("in work",
// "in-progress", "finished", "todo") and reports whether it is one.
func NormalizeStatus(s string) (string, bool) {
	key := strings.NewReplacer("-", "", "_", "", " ", "").Replace(strings.ToLower(strings.TrimSpace(s)))
	switch key {
	case "pending", "todo", "open", "new", "waiting", "notstarted":
		return StatusPending, true
	case "working", "inwork", "inprogress", "progress", "doing", "wip", "started", "active", "busy":
		return StatusWorking, true
	case "done", "finished", "complete", "completed", "closed", "fixed":
		return StatusDone, true
	}
	return "", false
}

// StatusLabel is a status as the user reads it.
func StatusLabel(status string) string {
	switch status {
	case StatusWorking:
		return "in work"
	case StatusDone:
		return "finished"
	default:
		return "pending"
	}
}

func cleanTodoText(text string) (string, error) {
	text = strings.Join(strings.Fields(strings.ReplaceAll(text, "\r\n", "\n")), " ")
	if text == "" {
		return "", errors.New("a TODO item needs text")
	}
	if utf8.RuneCountInString(text) > MaxTodoText {
		return "", fmt.Errorf("a TODO item is at most %d characters", MaxTodoText)
	}
	return text, nil
}

func cleanTodoNote(note string) (string, error) {
	note = strings.TrimSpace(strings.ReplaceAll(note, "\r\n", "\n"))
	if utf8.RuneCountInString(note) > MaxTodoNote {
		return "", fmt.Errorf("a TODO note is at most %d characters", MaxTodoNote)
	}
	return note, nil
}

// checkAuthor accepts who changes the list: the user, the anonymous agent, or
// a named one (AgentAuthor).
func checkAuthor(by string) error {
	if from, _ := splitAuthor(by); from != FromUser && from != FromAgent {
		return fmt.Errorf("unknown author %q", by)
	}
	return nil
}

// AgentAuthor is the author of a change a named agent makes.
func AgentAuthor(name string) string {
	if name == "" {
		return FromAgent
	}
	return FromAgent + ":" + name
}

// splitAuthor reads an author: user or agent, and the agent's name if any.
func splitAuthor(by string) (from, name string) {
	from, name, _ = strings.Cut(by, ":")
	return from, name
}

// applyTodo replays one TODO line, from the log or a change just made, and
// reports whether it made sense.
func (s *Store) applyTodo(r record) bool {
	switch r.Op {
	case opAdd:
		if r.ID <= 0 || s.todos[r.ID] != nil {
			return false
		}
		status, ok := NormalizeStatus(r.Status)
		if !ok {
			status = StatusPending
		}
		from, name := splitAuthor(r.By)
		item := &Item{ID: r.ID, Text: r.Text, Status: status, By: from, Agent: name, Created: r.At, Updated: r.At}
		if r.Owner != nil {
			item.Owner = *r.Owner
		}
		if r.Note != nil {
			item.Note = *r.Note
		}
		if r.Origin != nil {
			item.From = *r.Origin
		}
		if r.Side != nil {
			item.Side = *r.Side
		}
		s.todos[r.ID] = item
		s.lastTodo = max(s.lastTodo, r.ID)
		return true
	case opSet:
		item := s.todos[r.ID]
		if item == nil {
			return false
		}
		if r.Text != "" {
			item.Text = r.Text
		}
		if status, ok := NormalizeStatus(r.Status); ok {
			item.Status = status
		}
		if r.Note != nil {
			// A line added loses nothing: only a note written over is kept,
			// or three re-check lines would push the overwritten one out
			// (Iris F28, TODO #367).
			if *r.Note != item.Note && item.Note != "" && !strings.HasPrefix(*r.Note, item.Note) {
				item.history = append(item.history, item.Note)
				if len(item.history) > NoteVersions {
					item.history = item.history[len(item.history)-NoteVersions:]
				}
			}
			item.Note = *r.Note
		}
		if r.Owner != nil {
			item.Owner = *r.Owner
		}
		if r.Origin != nil {
			item.From = *r.Origin
		}
		if r.Side != nil {
			item.Side = *r.Side
		}
		item.Updated = r.At
		return true
	case opDel:
		if s.todos[r.ID] == nil {
			return false
		}
		delete(s.todos, r.ID)
		return true
	case opSeq:
		if r.ID <= 0 {
			return false
		}
		s.lastTodo = max(s.lastTodo, r.ID)
		return true
	}
	return false
}

// todoList is the list in id order. The caller holds the lock.
func (s *Store) todoList() []Item {
	out := make([]Item, 0, len(s.todos))
	for _, item := range s.todos {
		out = append(out, *item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Todos returns the list in id order.
func (s *Store) Todos() []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.todoList()
}

// Todo returns one item.
func (s *Store) Todo(id int64) (Item, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item := s.todos[id]
	if item == nil {
		return Item{}, false
	}
	return *item, true
}

// commitTodo writes a TODO line and the chat message that tells of it (to an
// agent by name, or to the default audience), and applies the line. The
// caller holds the lock.
func (s *Store) commitTodo(r record, by, told, to string) (Message, error) {
	if s.closed {
		return Message{}, ErrClosed
	}
	if err := s.appendLocked(r); err != nil {
		return Message{}, err
	}
	s.applyTodo(r)
	from, name := splitAuthor(by)
	if to == "" {
		// Told the way a message of theirs would go: with a lead, through it.
		to, _ = s.addressLocked(from, name, "")
	}
	m, err := s.postLocked(Message{From: from, Agent: name, To: to, Text: told, Kind: KindTodo, Ref: r.ID, At: r.At, Via: "todo"})
	s.bumpLocked()
	return m, err
}

// AddTodo puts an item on the list, pending unless status says otherwise.
func (s *Store) AddTodo(by, text, status, note string) (Item, error) {
	return s.AddTodoFor(by, text, status, note, "")
}

// AddTodoFor is AddTodo for an item given to the agent called owner (none
// when empty), in one change: one owner that is no agent adds nothing. Added
// first and given after, an item for an agent taken out meanwhile stayed on
// the list while the page was told it was not sent.
func (s *Store) AddTodoFor(by, text, status, note, owner string) (Item, error) {
	return s.AddTodoFrom(by, text, status, note, owner, 0)
}

// AddTodoFrom is AddTodoFor for an item that came from message from (none
// when 0), a finding say: the item shows where to read it again.
func (s *Store) AddTodoFrom(by, text, status, note, owner string, from int64) (Item, error) {
	return s.AddTodoWith(by, text, status, note, owner, from, false)
}

// AddTodoWith is AddTodoFrom for a side item when side is set: read-only
// work an agent takes while its build runs (TODO #153).
func (s *Store) AddTodoWith(by, text, status, note, owner string, from int64, side bool) (Item, error) {
	if err := checkAuthor(by); err != nil {
		return Item{}, err
	}
	text, err := cleanTodoText(text)
	if err != nil {
		return Item{}, err
	}
	note, err = cleanTodoNote(note)
	if err != nil {
		return Item{}, err
	}
	if status == "" {
		status = StatusPending
	}
	normal, ok := NormalizeStatus(status)
	if !ok {
		return Item{}, fmt.Errorf("unknown status %q: use pending, working (in work) or done (finished)", status)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOriginLocked(from); err != nil {
		return Item{}, err
	}
	id := s.lastTodo + 1
	r := record{T: "todo", Op: opAdd, ID: id, Text: text, Status: normal, By: by, At: s.now().UTC().Round(time.Millisecond)}
	if note != "" {
		r.Note = &note
	}
	if from > 0 {
		r.Origin = &from
	}
	told := fmt.Sprintf("Added TODO #%d: %s", id, text)
	if side {
		r.Side = &side
		told = fmt.Sprintf("Added TODO #%d (side): %s", id, text)
	}
	if normal != StatusPending {
		told += " (" + StatusLabel(normal) + ")"
	}
	to := ""
	if owner = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(owner), "@")); owner != "" {
		a := s.agentNamed(owner)
		if a == nil {
			return Item{}, fmt.Errorf("no agent called %q has joined", owner)
		}
		r.Owner = &a.Name
		told += fmt.Sprintf("\nGave TODO #%d to %s: %s", id, a.Name, text)
		// Who got which item is the room's business: everyone hears it.
		to = ToAll
	}
	if _, err := s.commitTodo(r, by, told, to); err != nil {
		return Item{}, err
	}
	if _, author := splitAuthor(by); r.Owner != nil && !strings.EqualFold(*r.Owner, author) {
		if err := s.tellOwnerLocked(by, id, *r.Owner, r.At); err != nil {
			return Item{}, err
		}
	}
	return *s.todos[id], nil
}

// ChangeTodo updates an item and reports whether anything changed.
func (s *Store) ChangeTodo(by string, id int64, c Change) (Item, bool, error) {
	if err := checkAuthor(by); err != nil {
		return Item{}, false, err
	}
	r := record{T: "todo", Op: opSet, ID: id, By: by}
	if c.Text != nil {
		text, err := cleanTodoText(*c.Text)
		if err != nil {
			return Item{}, false, err
		}
		r.Text = text
	}
	if c.Status != nil {
		status, ok := NormalizeStatus(*c.Status)
		if !ok {
			return Item{}, false, fmt.Errorf("unknown status %q: use pending, working (in work) or done (finished)", *c.Status)
		}
		r.Status = status
	}
	if c.Note != nil {
		note, err := cleanTodoNote(*c.Note)
		if err != nil {
			return Item{}, false, err
		}
		r.Note = &note
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	item := s.todos[id]
	if item == nil {
		return Item{}, false, fmt.Errorf("%w: #%d", ErrNoSuchItem, id)
	}
	if err := s.guardChangeLocked(by, item, c, &r); err != nil {
		return Item{}, false, err
	}
	ownerBefore := item.Owner
	at := s.now().UTC().Round(time.Millisecond)
	added := ""
	if c.AddNote != nil {
		if added = strings.TrimSpace(strings.ReplaceAll(*c.AddNote, "\r\n", "\n")); added != "" {
			// Who and when, so a note read later says whose the line is.
			_, name := splitAuthor(by)
			if name == "" {
				name, _ = splitAuthor(by)
			}
			added = at.Local().Format("01-02 15:04") + " " + name + ": " + added
			note := item.Note
			if r.Note != nil {
				note = *r.Note
			}
			has := utf8.RuneCountInString(note)
			if note != "" {
				note += "\n"
			}
			note += added
			if utf8.RuneCountInString(note) > MaxTodoNote {
				if s.mayReplaceNoteLocked(by, item) {
					return Item{}, false, fmt.Errorf("with this line the note would pass %d characters (it has %d): rewrite it shorter with note, keeping the finding and the last lines",
						MaxTodoNote, has)
				}
				return Item{}, false, fmt.Errorf("with this line the note would pass %d characters (it has %d): ask its owner (%s), its finder (%s) or the lead to shorten it",
					MaxTodoNote, has, orNone(item.Owner), orNone(item.Agent))
			}
			r.Note = &note
		}
	}
	if c.From != nil && *c.From != item.From {
		if err := s.checkOriginLocked(*c.From); err != nil {
			return Item{}, false, err
		}
		from := max(*c.From, 0)
		r.Origin = &from
	}
	// Only what actually differs is written and told.
	var told []string
	if r.Text == item.Text {
		r.Text = ""
	}
	if r.Status == item.Status {
		r.Status = ""
	}
	if r.Note != nil && *r.Note == item.Note {
		r.Note = nil
	}
	if c.Owner != nil {
		owner := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(*c.Owner), "@"))
		if owner != "" {
			a := s.agentNamed(owner)
			if a == nil {
				return Item{}, false, fmt.Errorf("no agent called %q has joined", owner)
			}
			owner = a.Name
		}
		if owner != item.Owner {
			r.Owner = &owner
		}
	}
	text := item.Text
	if r.Text != "" {
		text = r.Text
		told = append(told, fmt.Sprintf("Changed TODO #%d to: %s", id, text))
	}
	if r.Status != "" {
		told = append(told, fmt.Sprintf("Marked TODO #%d %s: %s", id, StatusLabel(r.Status), text))
	}
	// An item given to another agent: the room hears who has it, the owner
	// alone its note (tellOwnerLocked), which went to every agent (TODO #92).
	owner := ""
	if _, author := splitAuthor(by); r.Owner != nil && *r.Owner != "" && !strings.EqualFold(*r.Owner, author) {
		owner = *r.Owner
	}
	switch {
	case r.Note != nil && *r.Note == "":
		told = append(told, fmt.Sprintf("Cleared the note on TODO #%d", id))
	case owner != "":
	case r.Note != nil && c.Restore != nil:
		told = append(told, fmt.Sprintf("Put back earlier note %d on TODO #%d: %s", *c.Restore, id, clipWords(*r.Note, 120)))
	case r.Note != nil && added != "" && c.Note == nil:
		// A line added is told alone, not the whole note again.
		told = append(told, fmt.Sprintf("Noted on TODO #%d: %s", id, added))
	case r.Note != nil:
		told = append(told, noteNotice(id, item.Note, *r.Note))
	}
	if c.Side != nil && *c.Side != item.Side {
		r.Side = c.Side
		if *c.Side {
			told = append(told, fmt.Sprintf("Marked TODO #%d a side item (read-only, for while a build runs): %s", id, text))
		} else {
			told = append(told, fmt.Sprintf("TODO #%d is no side item any more: %s", id, text))
		}
	}
	if r.Origin != nil {
		if *r.Origin == 0 {
			told = append(told, fmt.Sprintf("TODO #%d no longer names a message", id))
		} else {
			told = append(told, fmt.Sprintf("TODO #%d came from message #%d", id, *r.Origin))
		}
	}
	if r.Owner != nil {
		if *r.Owner == "" {
			told = append(told, fmt.Sprintf("Took TODO #%d back from %s: %s", id, item.Owner, text))
		} else {
			told = append(told, fmt.Sprintf("Gave TODO #%d to %s: %s", id, *r.Owner, text))
		}
	}
	if len(told) == 0 {
		return *item, false, nil
	}
	r.At = at
	// Who got which item is the room's business: everyone hears it.
	to := ""
	if r.Owner != nil {
		to = ToAll
	}
	m, err := s.commitTodo(r, by, strings.Join(told, "\n"), to)
	if err != nil {
		return Item{}, false, err
	}
	if err := s.tellOwnerLocked(by, id, owner, r.At); err != nil {
		return Item{}, false, err
	}
	// Someone else changed an item given to an agent: it hears so, unless
	// the notice went to it already or the item changed hands (TODO #364).
	if from, name := splitAuthor(by); ownerBefore != "" && r.Owner == nil && m.To != ownerBefore && m.To != ToAll &&
		(from == FromUser || !strings.EqualFold(name, ownerBefore)) {
		who := name
		if from == FromUser {
			who = "The user"
		}
		_, _ = s.postLocked(Message{From: from, Agent: name, To: ownerBefore, Kind: KindTodo, Ref: id, At: r.At, Via: "todo",
			Text: fmt.Sprintf("%s changed your TODO #%d:\n%s", who, id, strings.Join(told, "\n"))})
		s.bumpLocked()
	}
	return *s.todos[id], true, nil
}

// guardChangeLocked refuses a change that may overwrite the wrong item or
// another's note (Mike #7639, TODO #364): one whose Expect is not how the
// item starts, a whole-note replace by an agent that is neither the item's
// owner, its finder nor the lead (others add a line), a restore by one
// that is neither owner nor lead. A restore becomes the change's note. The
// user, on the page, may do all, and so may anyone while no agents share
// the room (no lead): there are no others then. The caller holds the lock.
func (s *Store) guardChangeLocked(by string, item *Item, c Change, r *record) error {
	if c.Expect != nil && !startsAs(item.Text, *c.Expect) {
		return fmt.Errorf("#%d starts %q, not %q: check the id; nothing changed", item.ID, clipWords(item.Text, 60), strings.TrimSpace(*c.Expect))
	}
	from, name := splitAuthor(by)
	lead := ""
	if l := s.leadLocked(); l != nil {
		lead = l.Name
	}
	is := func(who string) bool { return name != "" && who != "" && strings.EqualFold(name, who) }
	user := from == FromUser || lead == ""
	if c.Note != nil && !s.mayReplaceNoteLocked(by, item) {
		return fmt.Errorf("%w: #%d's whole note is for its owner (%s), its finder (%s) or the lead (%s) to replace: add a line with addNote",
			ErrNotYours, item.ID, orNone(item.Owner), orNone(item.Agent), orNone(lead))
	}
	if c.Restore == nil {
		return nil
	}
	if c.Note != nil || c.AddNote != nil {
		return errors.New("restore puts an earlier note back alone: not with note or addNote")
	}
	if !user && !is(item.Owner) && !is(lead) {
		return fmt.Errorf("%w: #%d's earlier notes are for its owner (%s) or the lead (%s) to restore", ErrNotYours, item.ID, orNone(item.Owner), orNone(lead))
	}
	old, ok := item.NoteVersion(*c.Restore)
	if !ok {
		return fmt.Errorf("#%d keeps %d earlier note(s): restore 1 (the newest) to %d", item.ID, len(item.history), len(item.history))
	}
	r.Note = &old
	return nil
}

// mayReplaceNoteLocked reports whether by may write over item's whole
// note: the user, the item's owner, its finder or the lead, or anyone while
// no agents share the room. The caller holds the lock.
func (s *Store) mayReplaceNoteLocked(by string, item *Item) bool {
	from, name := splitAuthor(by)
	l := s.leadLocked()
	if from == FromUser || l == nil {
		return true
	}
	is := func(who string) bool { return name != "" && who != "" && strings.EqualFold(name, who) }
	return is(item.Owner) || is(item.Agent) || is(l.Name)
}

// startsAs reports whether text starts with the words of prefix, case and
// runs of space aside; an empty prefix says nothing, and passes.
func startsAs(text, prefix string) bool {
	fold := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
	return strings.HasPrefix(fold(text), fold(prefix))
}

// clipWords is text cut to n characters at most.
func clipWords(text string, n int) string {
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	return string([]rune(text)[:n]) + "…"
}

// orNone is a name, or "none".
func orNone(name string) string {
	if name == "" {
		return "none"
	}
	return name
}

// tellOwnerLocked tells the agent an item was given to its note, if it has
// one: the room hears only who has the item. A finding filed with its note
// and given out went whole to every agent in the room (TODO #92). The caller
// holds the lock.
func (s *Store) tellOwnerLocked(by string, id int64, owner string, at time.Time) error {
	item := s.todos[id]
	if owner == "" || item == nil || item.Note == "" {
		return nil
	}
	from, name := splitAuthor(by)
	_, err := s.postLocked(Message{From: from, Agent: name, To: owner, Text: fmt.Sprintf("The note on TODO #%d: %s", id, item.Note),
		Kind: KindTodo, Ref: id, At: at, Via: "todo"})
	s.bumpLocked()
	return err
}

// noteNotice tells what a new note says that the old one did not. A first
// note is told whole: it is the finding. One set again as the old note and a
// line or two more is told by those lines, as addNote is, and one rewritten
// by its length and first line; todo lists it whole. Re-checkers set the old
// note and a line, so every agent's reply carried the whole note again
// (TODO #90).
func noteNotice(id int64, old, note string) string {
	if old == "" {
		return fmt.Sprintf("Noted on TODO #%d: %s", id, note)
	}
	if added, ok := grownBy(old, note); ok {
		return fmt.Sprintf("Noted on TODO #%d (added): %s", id, added)
	}
	first, _, _ := strings.Cut(note, "\n")
	return fmt.Sprintf("Rewrote the note on TODO #%d (%d characters; todo lists it): %s",
		id, utf8.RuneCountInString(note), clipRunes(strings.TrimSpace(first), noticeLine))
}

// noticeLine bounds the line of a rewritten note that its notice quotes.
const noticeLine = 160

// grownBy is what note adds to old when it only grew: old's lines first, each
// as it was (spaces around a line aside: a note copied from the list comes
// back indented), then more. A last line of old's that grew is told whole.
func grownBy(old, note string) (string, bool) {
	was, now := strings.Split(old, "\n"), strings.Split(note, "\n")
	if len(now) < len(was) {
		return "", false
	}
	last := len(was) - 1
	for i := range last {
		if strings.TrimSpace(now[i]) != strings.TrimSpace(was[i]) {
			return "", false
		}
	}
	from := len(was)
	switch line, wasLine := strings.TrimSpace(now[last]), strings.TrimSpace(was[last]); {
	case line == wasLine:
	case strings.HasPrefix(line, wasLine):
		from = last
	default:
		return "", false
	}
	added := strings.TrimSpace(strings.Join(now[from:], "\n"))
	return added, added != ""
}

// clipRunes cuts text to at most n characters, an ellipsis ending a cut one.
func clipRunes(text string, n int) string {
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	return string([]rune(text)[:n-1]) + "…"
}

// checkOriginLocked accepts a message an item can come from: none (0), or
// one the chat has had. The caller holds the lock.
func (s *Store) checkOriginLocked(from int64) error {
	if from < 0 || from > s.lastID {
		return fmt.Errorf("message #%d is not in the chat", from)
	}
	return nil
}

// DeleteTodo takes an item off the list and returns what it was.
func (s *Store) DeleteTodo(by string, id int64) (Item, error) {
	if err := checkAuthor(by); err != nil {
		return Item{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	item := s.todos[id]
	if item == nil {
		return Item{}, fmt.Errorf("%w: #%d", ErrNoSuchItem, id)
	}
	gone := *item
	r := record{T: "todo", Op: opDel, ID: id, By: by, At: s.now().UTC().Round(time.Millisecond)}
	if _, err := s.commitTodo(r, by, fmt.Sprintf("Deleted TODO #%d: %s", id, gone.Text), ""); err != nil {
		return Item{}, err
	}
	return gone, nil
}
