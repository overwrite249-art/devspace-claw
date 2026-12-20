package chat

import (
	"errors"
	"strings"
	"testing"
)

// guardRoom is a store with a lead (Zeus), the finder of an item (Iris),
// its owner (Hermes) and a bystander (Leto), and the item.
func guardRoom(t *testing.T) (*Store, string, int64) {
	t.Helper()
	s, dir := openTemp(t)
	for _, name := range []string{"Zeus", "Iris", "Hermes", "Leto"} {
		if _, _, err := s.JoinPool(name, []string{"Zeus", "Iris", "Hermes", "Leto"}); err != nil {
			t.Fatal(err)
		}
	}
	item, err := s.AddTodo(AgentAuthor("Iris"), "Sayumi review (Iris F1): a finding", "", "the finding, file:line")
	if err != nil {
		t.Fatal(err)
	}
	owner := "Hermes"
	if _, _, err := s.ChangeTodo(AgentAuthor("Zeus"), item.ID, Change{Owner: &owner}); err != nil {
		t.Fatal(err)
	}
	return s, dir, item.ID
}

func intPtr(n int) *int { return &n }

// A whole note is replaced only by the item's owner, its finder, the lead
// or the user; anyone may add a line. A wrong id, told by the item's first
// words, fails and changes nothing (Mike #7639, TODO #364).
func TestOnlyTheItemsOwnFolkReplaceItsNote(t *testing.T) {
	s, _, id := guardRoom(t)
	_, _, err := s.ChangeTodo(AgentAuthor("Leto"), id, Change{Note: ptr("Leto's own text")})
	if !errors.Is(err, ErrNotYours) || !strings.Contains(err.Error(), "addNote") {
		t.Fatalf("a bystander replaced the note: %v", err)
	}
	if item, _ := s.Todo(id); item.Note != "the finding, file:line" {
		t.Fatalf("the note changed: %q", item.Note)
	}
	if _, _, err := s.ChangeTodo(AgentAuthor("Leto"), id, Change{AddNote: ptr("a re-check")}); err != nil {
		t.Errorf("a bystander's line: %v", err)
	}
	for i, by := range []string{AgentAuthor("Hermes"), AgentAuthor("Iris"), AgentAuthor("Zeus"), FromUser} {
		if _, _, err := s.ChangeTodo(by, id, Change{Note: ptr(strings.Repeat("v", i+1))}); err != nil {
			t.Errorf("%s may replace the note: %v", by, err)
		}
	}
	_, _, err = s.ChangeTodo(AgentAuthor("Hermes"), id, Change{Expect: ptr("Neiro hunt"), Status: ptr("done"), AddNote: ptr("fixed in abc1234")})
	if err == nil || !strings.Contains(err.Error(), "check the id") {
		t.Fatalf("a change to the wrong item went through: %v", err)
	}
	if item, _ := s.Todo(id); item.Status != StatusPending {
		t.Fatalf("the wrong item changed: %+v", item)
	}
	if _, _, err := s.ChangeTodo(AgentAuthor("Hermes"), id, Change{Expect: ptr("  sayumi REVIEW  (iris"), Status: ptr("working")}); err != nil {
		t.Errorf("its first words, case and spaces aside: %v", err)
	}
}

// The last three notes before the one now are kept: the owner or the lead
// puts one back, a bystander may not, and they outlive a compaction and a
// reopen (TODO #364).
func TestAnOverwrittenNoteComesBack(t *testing.T) {
	s, dir, id := guardRoom(t)
	for _, note := range []string{"two", "three", "four", "five"} {
		if _, _, err := s.ChangeTodo(AgentAuthor("Hermes"), id, Change{Note: ptr(note)}); err != nil {
			t.Fatal(err)
		}
	}
	item, _ := s.Todo(id)
	for n, want := range map[int]string{1: "four", 2: "three", 3: "two"} {
		if got, ok := item.NoteVersion(n); !ok || got != want {
			t.Errorf("earlier note %d is %q, want %q", n, got, want)
		}
	}
	if _, ok := item.NoteVersion(4); ok {
		t.Error("more than three kept")
	}
	if _, _, err := s.ChangeTodo(AgentAuthor("Leto"), id, Change{Restore: intPtr(1)}); !errors.Is(err, ErrNotYours) {
		t.Errorf("a bystander restored: %v", err)
	}
	if _, _, err := s.ChangeTodo(AgentAuthor("Zeus"), id, Change{Restore: intPtr(9)}); err == nil {
		t.Error("a note it does not keep was restored")
	}
	if err := s.compact(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.Close() })
	if _, _, err := again.ChangeTodo(AgentAuthor("Zeus"), id, Change{Restore: intPtr(2)}); err != nil {
		t.Fatal(err)
	}
	if item, _ := again.Todo(id); item.Note != "three" {
		t.Errorf("restored %q after a compaction, want three", item.Note)
	}
}

// A line added keeps no version: an overwritten note outlives the lines
// added after it, and a bystander at the note's size limit is told whom to
// ask, not to rewrite it (Iris F28, TODO #367).
func TestAddedLinesDoNotPushAnOverwrittenNoteOut(t *testing.T) {
	s, _, id := guardRoom(t)
	if _, _, err := s.ChangeTodo(AgentAuthor("Hermes"), id, Change{Note: ptr("overwritten by mistake")}); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"fixed in abc1234", "re-check OK", "look OK"} {
		if _, _, err := s.ChangeTodo(AgentAuthor("Leto"), id, Change{AddNote: ptr(line)}); err != nil {
			t.Fatal(err)
		}
	}
	item, _ := s.Todo(id)
	if got, ok := item.NoteVersion(1); !ok || got != "the finding, file:line" {
		t.Fatalf("earlier note 1 is %q, want the finding", got)
	}
	if _, ok := item.NoteVersion(2); ok {
		t.Error("an added line was kept as a version")
	}
	if _, _, err := s.ChangeTodo(AgentAuthor("Zeus"), id, Change{Restore: intPtr(1)}); err != nil {
		t.Fatal(err)
	}
	last, _ := s.Before(0, 1)
	if !strings.Contains(last[0].Text, "Put back earlier note 1 on TODO") {
		t.Errorf("the restore was told as %q", last[0].Text)
	}
	if _, _, err := s.ChangeTodo(AgentAuthor("Hermes"), id, Change{Note: ptr(strings.Repeat("x", MaxTodoNote-5))}); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.ChangeTodo(AgentAuthor("Leto"), id, Change{AddNote: ptr("one line too many")})
	if err == nil || !strings.Contains(err.Error(), "ask its owner (Hermes)") {
		t.Errorf("a bystander at the limit: %v", err)
	}
	_, _, err = s.ChangeTodo(AgentAuthor("Hermes"), id, Change{AddNote: ptr("one line too many")})
	if err == nil || !strings.Contains(err.Error(), "rewrite it shorter") {
		t.Errorf("the owner at the limit: %v", err)
	}
}

// An item's owner hears when someone else changes it; its own changes and a
// change of owner tell it nothing more (TODO #364).
func TestTheOwnerHearsOfAChangeByAnother(t *testing.T) {
	s, _, id := guardRoom(t)
	told := func() int {
		n := 0
		for _, m := range s.msgs {
			if m.To == "Hermes" && strings.Contains(m.Text, "changed your TODO") {
				n++
			}
		}
		return n
	}
	if _, _, err := s.ChangeTodo(AgentAuthor("Hermes"), id, Change{Status: ptr("working")}); err != nil {
		t.Fatal(err)
	}
	if n := told(); n != 0 {
		t.Fatalf("told of its own change: %d", n)
	}
	if _, _, err := s.ChangeTodo(AgentAuthor("Leto"), id, Change{AddNote: ptr("a re-check")}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ChangeTodo(FromUser, id, Change{Text: ptr("Sayumi review (Iris F1): a finding, reworded")}); err != nil {
		t.Fatal(err)
	}
	if n := told(); n != 2 {
		t.Errorf("told %d times of two changes by others", n)
	}
}
