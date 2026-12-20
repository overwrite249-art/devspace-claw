package chat

import "testing"

func TestANoticeIsForTheUserOnly(t *testing.T) {
	s, _ := openTemp(t)
	if _, _, err := s.Join("A", ""); err != nil {
		t.Fatal(err)
	}
	before := s.Version()
	m, err := s.Notice("Signed in from outside: 18:20, 203.0.113.5, Safari on iPhone.")
	if err != nil {
		t.Fatal(err)
	}
	if m.Kind != KindRoom || m.From != FromAgent || m.Agent != "" || m.Via != "server" {
		t.Errorf("notice %+v", m)
	}
	if s.Version() == before {
		t.Error("the page is not woken")
	}
	if page, _ := s.After(0, "", 10); len(page) == 0 || page[len(page)-1].ID != m.ID {
		t.Errorf("the page does not get it: %+v", page)
	}
	msgs, _ := s.AfterFor("A", 0, 50)
	for _, got := range msgs {
		if got.ID == m.ID {
			t.Error("an agent gets the notice")
		}
	}
	if _, err := s.Notice("  "); err == nil {
		t.Error("an empty notice was posted")
	}
}
