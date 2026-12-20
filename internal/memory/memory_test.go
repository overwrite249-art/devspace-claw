package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func clockStore(t *testing.T, path string) (*Store, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	s := Open(path)
	s.now = func() time.Time { return now }
	return s, &now
}

func TestAnEmptyMemoryStartsWithThePinnedLoopNote(t *testing.T) {
	s, _ := clockStore(t, filepath.Join(t.TempDir(), "memory.json"))
	notes, err := s.Recall("", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 || notes[0].ID != Starter.ID || !notes[0].Pinned || !strings.Contains(notes[0].Text, "chat {wait: 60}") {
		t.Fatalf("notes = %+v", notes)
	}
}

func TestSaveRecallUpdateForget(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "memory.json")
	s, now := clockStore(t, path)
	a, err := s.Save("  User likes dark themes and solid colours ", []string{"Prefs", "prefs", " "}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Hour)
	cf, err := s.Save("rizzai mail runs on Cloudflare Workers", []string{"projects"}, nil, "")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name, query, tag string
		want             []string
	}{
		{"every word must match", "dark solid", "", []string{a.ID}},
		{"words from different notes match none", "dark cloudflare", "", nil},
		{"case does not matter", "CLOUDFLARE", "projects", []string{cf.ID}},
		{"a tag filters", "", "prefs", []string{a.ID}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := s.Recall(c.query, c.tag, 0)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, n := range got {
				ids = append(ids, n.ID)
			}
			if strings.Join(ids, ",") != strings.Join(c.want, ",") {
				t.Fatalf("ids = %v, want %v", ids, c.want)
			}
		})
	}

	pin := true
	b, err := s.Save("User likes dark themes, no purple", nil, &pin, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != a.ID || !b.Pinned || strings.Join(b.Tags, ",") != "prefs" || !b.Created.Equal(a.Created) {
		t.Fatalf("updated = %+v", b)
	}
	if _, err := s.Save("x", nil, nil, "m_missing"); err == nil || !strings.Contains(err.Error(), "no memory") {
		t.Fatalf("err = %v", err)
	}
	if _, err := s.Save("   ", nil, nil, ""); err == nil {
		t.Fatal("an empty note was saved")
	}

	// A new store on the same file sees the same notes, pinned first.
	again := Open(path)
	all, err := again.Recall("", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || !all[0].Pinned || !all[1].Pinned || all[2].Pinned {
		t.Fatalf("all = %+v", all)
	}
	if ok, err := again.Forget(a.ID); !ok || err != nil {
		t.Fatalf("forget = %v %v", ok, err)
	}
	if ok, _ := again.Forget(a.ID); ok {
		t.Fatal("forgot twice")
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("memory file mode: %v %v", info.Mode(), err)
	}
}

func TestALongNoteIsCutAndABadFileSaysWhatToDo(t *testing.T) {
	dir := t.TempDir()
	s, _ := clockStore(t, filepath.Join(dir, "memory.json"))
	n, err := s.Save(strings.Repeat("é", MaxText+10), nil, nil, "")
	if err != nil || len([]rune(n.Text)) != MaxText {
		t.Fatalf("len = %d, err = %v", len([]rune(n.Text)), err)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(bad).Recall("", "", 0); err == nil || !strings.Contains(err.Error(), "move it away") {
		t.Fatalf("err = %v", err)
	}
}

func TestBriefAndFormat(t *testing.T) {
	s, _ := clockStore(t, "")
	if _, err := s.Save("Call the user bro", []string{"user"}, nil, ""); err != nil {
		t.Fatal(err)
	}
	brief := s.Brief(10)
	for _, want := range []string{"Your saved memories", "[m_telegram_loop] pinned #how-to #telegram (2026-12-20)", "Call the user bro", "#user"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("brief lacks %q:\n%s", want, brief)
		}
	}
	if Format(nil) != "No memories match." {
		t.Fatal(Format(nil))
	}
}
