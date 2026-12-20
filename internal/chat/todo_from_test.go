package chat

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// A TODO item can name the message it came from, so a finding filed from a
// message can be read again however old the message is; the link survives a
// reopen and a compaction (TODO #59).
func TestATodoItemKeepsTheMessageItCameFrom(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(filepath.Join(dir, "chat"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.Post(FromAgent, "F1: a nested table loses its border", "mcp", "")
	if err != nil {
		t.Fatal(err)
	}
	item, err := s.AddTodoFrom(FromAgent, "Sayumi render (Artemis F1): nested table border", "", "", "", m.ID)
	if err != nil || item.From != m.ID {
		t.Fatalf("added %+v, %v", item, err)
	}
	if _, err := s.AddTodoFrom(FromAgent, "from nowhere", "", "", "", m.ID+100); err == nil {
		t.Error("an item came from a message the chat never had")
	}
	other, _ := s.Post(FromUser, "and this one", "web", "")
	from := other.ID
	if _, _, err := s.ChangeTodo(FromAgent, item.ID, Change{From: &from}); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"reopen", "compact"} {
		_ = s.Close()
		if s, err = Open(filepath.Join(dir, "chat")); err != nil {
			t.Fatal(err)
		}
		if step == "compact" {
			s.mu.Lock()
			err := s.compact()
			s.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			_ = s.Close()
			if s, err = Open(filepath.Join(dir, "chat")); err != nil {
				t.Fatal(err)
			}
		}
		if got, _ := s.Todo(item.ID); got.From != from {
			t.Errorf("after a %s the item came from #%d, want #%d", step, got.From, from)
		}
	}
	_ = s.Close()
}

// A line added to a note goes under it, with who and when; set note still
// replaces it. A "fixed in <hash>" set as the note wiped the finder's details
// (TODO #59).
func TestALineAddedToANoteKeepsTheNote(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "chat"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	item, err := s.AddTodo(AgentAuthor("Circe"), "devspace page (Circe F4): a NUL breaks the page", "", "Where: chat.js inline(). Test: md(\"a \\u00000\\u0000 b\").")
	if err != nil {
		t.Fatal(err)
	}
	line := "fixed in 29926dd"
	got, did, err := s.ChangeTodo(AgentAuthor("Iris"), item.ID, Change{AddNote: &line})
	if err != nil || !did {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.Note, item.Note+"\n") || !strings.HasSuffix(got.Note, "Iris: fixed in 29926dd") {
		t.Errorf("note after the line:\n%s", got.Note)
	}
	long := strings.Repeat("x", MaxTodoNote)
	_, _, err = s.ChangeTodo(FromUser, item.ID, Change{AddNote: &long})
	if err == nil {
		t.Error("a line took the note past its limit")
	}
	// It says how full the note is and what to do (TODO #338).
	if want := fmt.Sprintf("(it has %d): rewrite it shorter with note", len([]rune(got.Note))); err != nil && !strings.Contains(err.Error(), want) {
		t.Errorf("the refusal %q does not say %q", err, want)
	}
	if after, _ := s.Todo(item.ID); after.Note != got.Note {
		t.Error("a refused line changed the note")
	}
}

// A note set again as the old one and a line more is told by that line, not
// the whole note: re-checkers sent the old note and "OK", and every agent's
// reply carried the whole finding again (TODO #90). A rewritten note is told
// by its length and first line; the first note, the finding, is told whole,
// and so is a line added with addNote.
func TestANoteThatOnlyGrewIsToldByWhatItAdds(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "chat"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	item, err := s.AddTodo(AgentAuthor("Zeus"), "devspace chat (Zeus F1): a note change is told in full", "", "")
	if err != nil {
		t.Fatal(err)
	}
	told := func(c Change) string {
		t.Helper()
		if _, did, err := s.ChangeTodo(AgentAuthor("Circe"), item.ID, c); err != nil || !did {
			t.Fatalf("change: %v %v", did, err)
		}
		last, _ := s.Before(0, 1)
		return last[0].Text
	}
	note := func(text string) Change { return Change{Note: &text} }

	finding := "Finder: Zeus (#2121).\n" + strings.Repeat("Where: internal/chat/todo.go ChangeTodo, the told switch. ", 25) + "\nRe-check by Circe."
	if got := told(note(finding)); !strings.Contains(got, finding) {
		t.Errorf("the first note, the finding, is not told whole:\n%s", got)
	}
	// Copied back from the list, indented, with a line more.
	copied := strings.ReplaceAll(finding, "\n", "\n   ") + "\nre-checked 4260505: OK"
	if got := told(note(copied)); len(got) > 200 || !strings.Contains(got, "re-checked 4260505: OK") || strings.Contains(got, "Where:") {
		t.Errorf("a note that only grew is told in %d bytes:\n%s", len(got), got)
	}
	// Its last line grew: that line is told.
	if got := told(note(copied + " (Dionysus too)")); len(got) > 200 || !strings.Contains(got, "re-checked 4260505: OK (Dionysus too)") {
		t.Errorf("a grown last line is told as:\n%s", got)
	}
	status := "done"
	if got := told(Change{Status: &status, Note: ptr(copied + " (Dionysus too)\nfixed in eeb2220")}); len(got) > 300 || !strings.Contains(got, "fixed in eeb2220") || strings.Contains(got, "Where:") {
		t.Errorf("done with a grown note is told as:\n%s", got)
	}
	rewritten := "Fixed another way, see #2140.\n" + strings.Repeat("x", 1200)
	if got := told(note(rewritten)); len(got) > 300 || !strings.Contains(got, "Rewrote the note") || !strings.Contains(got, "1230 characters") || !strings.Contains(got, "Fixed another way, see #2140.") || strings.Contains(got, "xxxx") {
		t.Errorf("a rewritten note is told as:\n%s", got)
	}
	line := "fixed in abc1234"
	if got := told(Change{AddNote: &line}); !strings.HasPrefix(got, "Noted on TODO #") || !strings.HasSuffix(got, "Circe: fixed in abc1234") || strings.Contains(got, "Fixed another way") {
		t.Errorf("a line added with addNote is told as:\n%s", got)
	}
}

// An item given to another agent is told to the room as who has it, and its
// note to the new owner alone: a finding filed with its note and given out
// went whole to every agent in the room (TODO #92). An agent taking an item
// itself hears its note as before.
func TestAnItemGivenOutTellsItsNoteToTheOwnerAlone(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "chat"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for _, name := range []string{"Zeus", "Iris", "Demeter"} {
		if _, _, err := s.Join(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	// newSince is what the chat was told since message #after.
	newSince := func(after int64) []Message {
		t.Helper()
		msgs, _ := s.After(after, "", 50)
		return msgs
	}
	zeus, demeter := AgentAuthor("Zeus"), AgentAuthor("Demeter")
	item, err := s.AddTodo(zeus, "devspace page (Mike F2): the page scrolls", "", "")
	if err != nil {
		t.Fatal(err)
	}
	finding := "Finder: Mike (#2099).\n" + strings.TrimSpace(strings.Repeat("Where: chatui/chat.css, the shell's height. ", 35))

	mark := s.LastID("")
	if _, _, err := s.ChangeTodo(zeus, item.ID, Change{Note: &finding, Owner: ptr("Iris")}); err != nil {
		t.Fatal(err)
	}
	told := newSince(mark)
	if len(told) != 2 || told[0].To != ToAll || !strings.Contains(told[0].Text, "Gave TODO #1 to Iris") || strings.Contains(told[0].Text, "Where:") {
		t.Fatalf("the room was told %+v", told)
	}
	if told[1].To != "Iris" || told[1].Text != "The note on TODO #1: "+finding || told[1].Kind != KindTodo || told[1].Ref != item.ID {
		t.Errorf("the owner was told %+v", told[1])
	}

	// Given on with no change to its note: the new owner hears the note.
	mark = s.LastID("")
	if _, _, err := s.ChangeTodo(zeus, item.ID, Change{Owner: ptr("demeter")}); err != nil {
		t.Fatal(err)
	}
	if told := newSince(mark); len(told) != 2 || told[0].Text != "Gave TODO #1 to Demeter: devspace page (Mike F2): the page scrolls" || told[1].To != "Demeter" || !strings.HasSuffix(told[1].Text, finding) {
		t.Errorf("given on, the chat was told %+v", told)
	}

	// Taken by the agent itself: its note is told as before, once.
	mine, _ := s.AddTodo(demeter, "devspace chat (Demeter F2): notes to all", "", "")
	own := "Where: internal/chat/todo.go ChangeTodo."
	mark = s.LastID("")
	if _, _, err := s.ChangeTodo(demeter, mine.ID, Change{Note: &own, Owner: ptr("Demeter")}); err != nil {
		t.Fatal(err)
	}
	if told := newSince(mark); len(told) != 1 || !strings.Contains(told[0].Text, "Noted on TODO #2: "+own) || !strings.Contains(told[0].Text, "Gave TODO #2 to Demeter") {
		t.Errorf("an item taken by its own agent was told %+v", told)
	}

	// Added with an owner and a note: the owner hears the note.
	mark = s.LastID("")
	if _, err := s.AddTodoFor(zeus, "devspace cmd (Hermes F1): doctor's words", "", "Where: cmd/mcp-coder/main.go:203.", "Iris"); err != nil {
		t.Fatal(err)
	}
	if told := newSince(mark); len(told) != 2 || strings.Contains(told[0].Text, "main.go") || told[1].To != "Iris" || told[1].Text != "The note on TODO #3: Where: cmd/mcp-coder/main.go:203." {
		t.Errorf("added with an owner, the chat was told %+v", told)
	}
}
