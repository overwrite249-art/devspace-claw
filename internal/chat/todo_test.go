package chat

import (
	"errors"
	"strings"
	"testing"
)

func ptr(s string) *string { return &s }

func TestNormalizeStatus(t *testing.T) {
	for in, want := range map[string]string{
		"pending": StatusPending, "TODO": StatusPending, "in work": StatusWorking, "In-Progress": StatusWorking,
		"wip": StatusWorking, "finished": StatusDone, "Done": StatusDone, "completed": StatusDone,
	} {
		if got, ok := NormalizeStatus(in); !ok || got != want {
			t.Errorf("NormalizeStatus(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	if _, ok := NormalizeStatus("maybe"); ok {
		t.Error("an unknown status was accepted")
	}
}

func TestTodoListLivesInTheLog(t *testing.T) {
	s, dir := openTemp(t)
	a, err := s.AddTodo(FromUser, "  Fix the\ndrop cap  ", "", "")
	if err != nil || a.ID != 1 || a.Text != "Fix the drop cap" || a.Status != StatusPending {
		t.Fatalf("AddTodo = %+v, %v", a, err)
	}
	b, err := s.AddTodo(FromAgent, "Book fonts", "in work", "needs a setting")
	if err != nil || b.ID != 2 || b.Status != StatusWorking || b.Note != "needs a setting" {
		t.Fatalf("AddTodo = %+v, %v", b, err)
	}
	if _, changed, err := s.ChangeTodo(FromAgent, 1, Change{Status: ptr("finished")}); err != nil || !changed {
		t.Fatalf("ChangeTodo: %v %v", changed, err)
	}
	if _, changed, _ := s.ChangeTodo(FromAgent, 1, Change{Status: ptr("done")}); changed {
		t.Error("setting the same status counted as a change")
	}
	if _, err := s.DeleteTodo(FromUser, 2); err != nil {
		t.Fatal(err)
	}
	c, _ := s.AddTodo(FromUser, "third", "", "")
	if c.ID != 3 {
		t.Errorf("ids are never reused: got %d, want 3", c.ID)
	}

	// Every change is told in the chat, from whoever made it.
	msgs, _ := s.After(0, "", 50)
	var told []string
	for _, m := range msgs {
		if m.Kind != KindTodo || m.Ref == 0 {
			t.Errorf("message %+v is not a TODO notice", m)
		}
		told = append(told, m.From+": "+m.Text)
	}
	want := []string{
		"user: Added TODO #1: Fix the drop cap",
		"agent: Added TODO #2: Book fonts (in work)",
		"agent: Marked TODO #1 finished: Fix the drop cap",
		"user: Deleted TODO #2: Book fonts",
		"user: Added TODO #3: third",
	}
	if strings.Join(told, "\n") != strings.Join(want, "\n") {
		t.Errorf("told:\n%s\nwant:\n%s", strings.Join(told, "\n"), strings.Join(want, "\n"))
	}

	check := func(s *Store, want int64) {
		t.Helper()
		items := s.Todos()
		if len(items) != 2 || items[0].ID != 1 || items[0].Status != StatusDone || items[1].Text != "third" {
			t.Fatalf("items = %+v", items)
		}
		if next, _ := s.AddTodo(FromUser, "after", "", ""); next.ID != want {
			t.Errorf("next id = %d, want %d", next.ID, want)
		}
	}
	_ = s.Close()
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	if again.Skipped() != 0 {
		t.Errorf("%d lines skipped on reload", again.Skipped())
	}
	check(again, 4)
	if _, err := again.DeleteTodo(FromUser, 4); err != nil {
		t.Fatal(err)
	}

	// Compaction keeps the list as it stands, and the id #4 had stays
	// spent: a new item took the number of a deleted one.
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
	defer func() { _ = third.Close() }()
	if third.Skipped() != 0 {
		t.Errorf("%d lines skipped after compaction", third.Skipped())
	}
	check(third, 5)
}

// A side item (read-only work for while a build runs) is told as one, kept
// through a reload and a compaction, and can stop being one (TODO #153).
func TestASideItemIsKept(t *testing.T) {
	s, dir := openTemp(t)
	item, err := s.AddTodoWith(FromAgent+":Zeus", "Review review/idle", "", "", "", 0, true)
	if err != nil || !item.Side {
		t.Fatalf("AddTodoWith side = %+v, %v", item, err)
	}
	plain, _ := s.AddTodo(FromUser, "plain", "", "")
	no, yes := false, true
	if _, changed, err := s.ChangeTodo(FromUser, plain.ID, Change{Side: &yes}); err != nil || !changed {
		t.Fatalf("marking side: %v %v", changed, err)
	}
	if _, changed, _ := s.ChangeTodo(FromUser, plain.ID, Change{Side: &yes}); changed {
		t.Error("marking a side item side again counted as a change")
	}
	msgs, _ := s.After(0, "", 50)
	var told []string
	for _, m := range msgs {
		told = append(told, m.Text)
	}
	if got := strings.Join(told, "\n"); !strings.Contains(got, "Added TODO #1 (side): Review review/idle") || !strings.Contains(got, "Marked TODO #2 a side item") {
		t.Errorf("told:\n%s", got)
	}
	_ = s.Close()
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if items := again.Todos(); len(items) != 2 || !items[0].Side || !items[1].Side {
		t.Fatalf("after a reload: %+v", items)
	}
	again.mu.Lock()
	err = again.compact()
	again.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if _, changed, err := again.ChangeTodo(FromUser, 2, Change{Side: &no}); err != nil || !changed {
		t.Fatalf("unmarking: %v %v", changed, err)
	}
	_ = again.Close()
	third, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = third.Close() }()
	if items := third.Todos(); len(items) != 2 || !items[0].Side || items[1].Side {
		t.Errorf("after a compaction: %+v", items)
	}
}

func TestTodoRefusesWhatItCannotKeep(t *testing.T) {
	s, _ := openTemp(t)
	if _, err := s.AddTodo(FromUser, "   ", "", ""); err == nil {
		t.Error("an empty item was added")
	}
	if _, err := s.AddTodo(FromUser, "x", "someday", ""); err == nil {
		t.Error("an unknown status was accepted")
	}
	if _, err := s.AddTodo("robot", "x", "", ""); err == nil {
		t.Error("an unknown author was accepted")
	}
	if _, _, err := s.ChangeTodo(FromUser, 9, Change{Text: ptr("y")}); !errors.Is(err, ErrNoSuchItem) {
		t.Errorf("changing a missing item: %v", err)
	}
	if _, err := s.DeleteTodo(FromUser, 9); !errors.Is(err, ErrNoSuchItem) {
		t.Errorf("deleting a missing item: %v", err)
	}
	if _, err := s.AddTodo(FromUser, strings.Repeat("a", MaxTodoText+1), "", ""); err == nil {
		t.Error("an item past the limit was added")
	}
}
