package chat

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, dir
}

func TestPostAndReload(t *testing.T) {
	s, dir := openTemp(t)
	epoch := s.Epoch()
	if epoch == "" {
		t.Fatal("new log has no epoch")
	}
	for _, c := range []struct{ from, text string }{
		{FromUser, "first"}, {FromAgent, "reply\r\nline two  \n"}, {FromUser, "third"},
	} {
		if _, err := s.Post(c.from, c.text, "test", ""); err != nil {
			t.Fatalf("Post(%q): %v", c.text, err)
		}
	}
	s.Mark(MarkSeen, 3)
	s.Mark(MarkRead, 2)
	_ = s.Close()

	again, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = again.Close() }()
	if again.Epoch() != epoch {
		t.Errorf("epoch = %q, want %q", again.Epoch(), epoch)
	}
	msgs, more := again.After(0, "", 10)
	if len(msgs) != 3 || more {
		t.Fatalf("After(0) = %d messages, more=%v", len(msgs), more)
	}
	if msgs[1].Text != "reply\nline two" {
		t.Errorf("text = %q, want normalized line endings and trimmed tail", msgs[1].Text)
	}
	want := Marks{Delivered: 3, Seen: 3, Read: 2}
	if got := again.Marks(); got != want {
		t.Errorf("marks = %+v, want %+v", got, want)
	}
	if m, err := again.Post(FromUser, "fourth", "", ""); err != nil || m.ID != 4 {
		t.Errorf("next id = %d (%v), want 4", m.ID, err)
	}
}

func TestPostRejects(t *testing.T) {
	s, _ := openTemp(t)
	cases := []struct {
		name, from, text string
	}{
		{"empty", FromUser, "  \n "},
		{"unknown sender", "robot", "hi"},
		{"too long", FromUser, strings.Repeat("x", MaxText+1)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := s.Post(c.from, c.text, "", ""); err == nil {
				t.Fatal("Post accepted it")
			}
		})
	}
	if s.LastID("") != 0 {
		t.Errorf("rejected posts left messages behind")
	}
}

func TestAfterBeforeAndFilters(t *testing.T) {
	s, _ := openTemp(t)
	for i := 0; i < 6; i++ {
		from := FromUser
		if i%2 == 1 {
			from = FromAgent
		}
		if _, err := s.Post(from, "m", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name     string
		got      func() ([]Message, bool)
		wantIDs  []int64
		wantMore bool
	}{
		{"user after 0", func() ([]Message, bool) { return s.After(0, FromUser, 10) }, []int64{1, 3, 5}, false},
		{"user after 1 limit 1", func() ([]Message, bool) { return s.After(1, FromUser, 1) }, []int64{3}, true},
		{"all after 4", func() ([]Message, bool) { return s.After(4, "", 10) }, []int64{5, 6}, false},
		{"newest two", func() ([]Message, bool) { return s.Before(0, 2) }, []int64{5, 6}, true},
		{"before 3", func() ([]Message, bool) { return s.Before(3, 5) }, []int64{1, 2}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			msgs, more := c.got()
			var ids []int64
			for _, m := range msgs {
				ids = append(ids, m.ID)
			}
			if len(ids) != len(c.wantIDs) || more != c.wantMore {
				t.Fatalf("ids=%v more=%v, want %v more=%v", ids, more, c.wantIDs, c.wantMore)
			}
			for i := range ids {
				if ids[i] != c.wantIDs[i] {
					t.Fatalf("ids=%v, want %v", ids, c.wantIDs)
				}
			}
		})
	}
}

func TestMarkClampsAndOrders(t *testing.T) {
	s, _ := openTemp(t)
	_, _ = s.Post(FromUser, "a", "", "")
	_, _ = s.Post(FromAgent, "b", "", "")
	cases := []struct {
		kind  string
		upTo  int64
		moved bool
		want  Marks
	}{
		{MarkDelivered, 99, true, Marks{Delivered: 1}},
		{MarkDelivered, 1, false, Marks{Delivered: 1}},
		{MarkSeen, 1, true, Marks{Delivered: 1, Seen: 1}},
		{MarkRead, 1, true, Marks{Delivered: 1, Seen: 1, Read: 1}},
		{MarkRead, 5, true, Marks{Delivered: 1, Seen: 1, Read: 2}},
		{"bogus", 5, false, Marks{Delivered: 1, Seen: 1, Read: 2}},
	}
	for i, c := range cases {
		if moved := s.Mark(c.kind, c.upTo); moved != c.moved {
			t.Errorf("step %d: Mark(%s,%d) moved=%v, want %v", i, c.kind, c.upTo, moved, c.moved)
		}
		if got := s.Marks(); got != c.want {
			t.Errorf("step %d: marks=%+v, want %+v", i, got, c.want)
		}
	}
}

func TestSeenDragsDeliveredAndSurvivesReload(t *testing.T) {
	s, dir := openTemp(t)
	_, _ = s.Post(FromUser, "a", "", "")
	_, _ = s.Post(FromUser, "b", "", "")
	s.Mark(MarkSeen, 2)
	_ = s.Close()
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	if got := again.Marks(); got.Delivered != 2 || got.Seen != 2 {
		t.Errorf("marks after reload = %+v", got)
	}
}

// Unanswered is what rode on a reply and was not acknowledged: the user's own
// messages, not TODO list changes and not the agent's.
func TestUnansweredIsDeliveredButNotSeen(t *testing.T) {
	s, _ := openTemp(t)
	post := func(from, text string) Message {
		t.Helper()
		m, err := s.Post(from, text, "test", "")
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	first := post(FromUser, "one")
	post(FromAgent, "on it")
	if _, err := s.AddTodo(FromUser, "a request", "", ""); err != nil {
		t.Fatal(err)
	}
	third := post(FromUser, "three")
	ids := func() []int64 {
		t.Helper()
		msgs, _ := s.Unanswered(10)
		var out []int64
		for _, m := range msgs {
			out = append(out, m.ID)
		}
		return out
	}
	if got := ids(); len(got) != 0 {
		t.Fatalf("nothing delivered yet, unanswered = %v", got)
	}
	s.Mark(MarkDelivered, third.ID)
	if got := ids(); len(got) != 2 || got[0] != first.ID || got[1] != third.ID {
		t.Fatalf("unanswered = %v, want [%d %d]", got, first.ID, third.ID)
	}
	if msgs, more := s.Unanswered(1); len(msgs) != 1 || !more {
		t.Errorf("limit 1 = %v, more %v", msgs, more)
	}
	s.Mark(MarkSeen, first.ID)
	if got := ids(); len(got) != 1 || got[0] != third.ID {
		t.Fatalf("after the first was seen, unanswered = %v", got)
	}
	s.Mark(MarkSeen, third.ID)
	if got := ids(); len(got) != 0 {
		t.Fatalf("after all were seen, unanswered = %v", got)
	}
}

func TestDamagedLinesAreSkipped(t *testing.T) {
	dir := t.TempDir()
	content := `{"t":"epoch","epoch":"e1","at":"2026-01-01T00:00:00Z"}
not json
{"t":"msg","id":1,"from":"user","text":"kept","at":"2026-01-01T00:00:00Z"}
{"t":"msg","id":1,"from":"user","text":"duplicate id","at":"2026-01-01T00:00:00Z"}
{"t":"msg","id":2,"from":"user","text":"cut sh`
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.Epoch() != "e1" || s.LastID("") != 1 || s.Skipped() != 3 {
		t.Fatalf("epoch=%q last=%d skipped=%d", s.Epoch(), s.LastID(""), s.Skipped())
	}
	if m, err := s.Post(FromAgent, "after repair", "", ""); err != nil || m.ID != 2 {
		t.Fatalf("post after repair: id=%d err=%v", m.ID, err)
	}
	_ = s.Close()
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	if msgs, _ := again.After(1, "", 5); len(msgs) != 1 || msgs[0].Text != "after repair" {
		t.Fatalf("message after a cut line was lost: %+v", msgs)
	}
}

func TestCompactKeepsState(t *testing.T) {
	s, dir := openTemp(t)
	_, _ = s.Post(FromUser, "a", "", "")
	s.Mark(MarkSeen, 1)
	s.mu.Lock()
	err := s.compact()
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	// The open store keeps working, and what it writes now lands in the new
	// file rather than in the one the rename replaced.
	if _, err := s.Post(FromAgent, "after compaction", "", ""); err != nil {
		t.Fatalf("post after compaction: %v", err)
	}
	_ = s.Close()
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	if again.LastID(FromUser) != 1 || again.LastID("") != 2 || again.Marks().Seen != 1 || again.Epoch() != s.Epoch() {
		t.Fatalf("compaction lost state: user=%d last=%d marks=%+v", again.LastID(FromUser), again.LastID(""), again.Marks())
	}
	if _, err := os.Stat(filepath.Join(dir, FileName+".tmp")); !os.IsNotExist(err) {
		t.Errorf("compaction left its temporary file behind: %v", err)
	}
}

// A message to everyone that one agent got went from memory without a word
// for the agent still to have it. And once more old messages waited than a
// tenth of the bound, every post trimmed them all again, not once in a while.
func TestTheMemoryBoundTellsWhatWentAndTrimsInSteps(t *testing.T) {
	s, _ := openTemp(t)
	s.keep, s.maxKept = 100, 1000
	for _, name := range []string{"A", "B"} {
		if _, _, err := s.Join(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.PostTo(FromUser, "both of you", "test", "", ToAll); err != nil {
		t.Fatal(err)
	}
	s.TakeFor("A", s.MarksFor("A").Delivered, 50)
	// A reads what it takes: a message delivered and not acknowledged stays
	// in memory (TODO #865), which is not what this test is about.
	s.MarkFor("A", MarkSeen, s.MarksFor("A").Delivered)
	for i := 0; i < 120; i++ {
		if _, err := s.PostTo(FromUser, "for A", "test", "", "A"); err != nil {
			t.Fatal(err)
		}
	}
	for more := true; more; {
		_, more, _ = s.TakeFor("A", s.MarksFor("A").Delivered, 50)
		s.MarkFor("A", MarkSeen, s.MarksFor("A").Delivered)
	}
	if _, _, lost := s.TakeFor("B", s.MarksFor("B").Delivered, 50); lost != 1 {
		t.Errorf("B heard of %d messages lost, want the one to everyone", lost)
	}
	if _, _, lost := s.TakeFor("B", s.MarksFor("B").Delivered, 50); lost != 0 {
		t.Errorf("told twice: %d", lost)
	}

	// The lead's messages to the user wait while the user does not read.
	before := s.trims
	for i := 0; i < 300; i++ {
		if _, err := s.PostTo(FromAgent, "to the user", "mcp", "A", ""); err != nil {
			t.Fatal(err)
		}
	}
	if trims := s.trims - before; trims > 40 {
		t.Errorf("%d trims for 300 posts, want one a tenth of the bound apart", trims)
	}
	if msgs, _ := s.Before(0, 1000); len(msgs) < 300 {
		t.Errorf("unread messages to the user went: %d kept", len(msgs))
	}
}

// In a room nobody may be anonymous: its cursor, which no one moves, does not
// make every message to everyone owed, so a first call before joining hears
// of no room chatter it was never part of.
func TestNoAnonymousAgentIsOwedTheRoomsMessages(t *testing.T) {
	// The log the user runs: an agent before rooms left the anonymous cursor
	// at #5, and nobody has called anonymously since the restart.
	before, dir := openTemp(t)
	for i := 0; i < 5; i++ {
		if _, err := before.Post(FromUser, "before rooms", "test", ""); err != nil {
			t.Fatal(err)
		}
	}
	before.Mark(MarkDelivered, 5)
	_ = before.Close()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	s.keep, s.maxKept = 10, 100
	if _, _, err := s.Join("A", ""); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 30; i++ {
		if _, err := s.PostTo(FromUser, "to everyone", "test", "", ToAll); err != nil {
			t.Fatal(err)
		}
		s.TakeFor("A", s.MarksFor("A").Delivered, 50)
	}
	if _, _, lost := s.TakeFor("", 0, 50); lost != 0 {
		t.Errorf("a first anonymous call heard of %d lost messages", lost)
	}
	if n := len(s.lost); n != 0 {
		t.Errorf("%d messages noted as lost for nobody", n)
	}
}

// A message older than memory is read again from the log, as a TODO item's
// "from #N" needs: Message read memory only, so an old finding was gone. One
// taken back stays gone, and so does one a Clear deleted.
func TestAMessageOlderThanMemoryIsReadFromTheLog(t *testing.T) {
	s, _ := openTemp(t)
	s.keep, s.maxKept = 4, 10
	var ids []int64
	for i := 0; i < 12; i++ {
		m, err := s.Post(FromUser, "finding "+strconv.Itoa(i), "test", "")
		if err != nil {
			t.Fatal(err)
		}
		s.Mark(MarkDelivered, m.ID)
		ids = append(ids, m.ID)
	}
	if kept, _ := s.Before(0, 50); kept[0].ID == ids[0] {
		t.Fatal("the first message is still in memory: the test shows nothing")
	}
	if m, ok := s.Message(ids[0]); !ok || m.Text != "finding 0" || m.From != FromUser {
		t.Errorf("Message(#%d) = %+v, %v", ids[0], m, ok)
	}
	slip, _ := s.Post(FromUser, "slip", "test", "")
	if _, err := s.Retract(slip.ID); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		m, _ := s.Post(FromUser, "more", "test", "")
		s.Mark(MarkDelivered, m.ID)
	}
	if m, ok := s.Message(slip.ID); ok {
		t.Errorf("a message taken back came back from the log: %+v", m)
	}
	if _, ok := s.Message(s.LastID("") + 1); ok {
		t.Error("a message past the newest was found")
	}
	if _, err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	if m, ok := s.Message(ids[0]); ok {
		t.Errorf("a cleared message came back: %+v", m)
	}
}

// A retract line replayed for a message that already left memory (a log read
// with smaller bounds than the run that wrote it) still marks it taken back:
// Message read its text again from the log (Circe F16, TODO #82).
func TestARetractReplayedForAMessageOutOfMemoryKeepsItGone(t *testing.T) {
	s, _ := openTemp(t)
	s.keep, s.maxKept = 4, 10
	var first int64
	for i := 0; i < 12; i++ {
		m, err := s.Post(FromUser, "finding "+strconv.Itoa(i), "test", "")
		if err != nil {
			t.Fatal(err)
		}
		s.Mark(MarkDelivered, m.ID)
		if i == 0 {
			first = m.ID
		}
	}
	if kept, _ := s.Before(0, 50); kept[0].ID == first {
		t.Fatal("the first message is still in memory: the test shows nothing")
	}
	if _, ok := s.Message(first); !ok {
		t.Fatal("the first message is not read from the log: the test shows nothing")
	}
	s.mu.Lock()
	s.replay([]byte(`{"t":"retract","id":` + strconv.FormatInt(first, 10) + `,"at":"2026-12-05T20:00:00Z"}`))
	s.mu.Unlock()
	if m, ok := s.Message(first); ok {
		t.Errorf("a message taken back while out of memory came back from the log: %+v", m)
	}
}

// The scan for an old message reads each line's id without decoding it, and
// a line laid out otherwise is left to the decoder.
func TestAMessageLinesIDIsReadWithoutDecodingIt(t *testing.T) {
	for line, want := range map[string]int64{
		`{"t":"msg","id":12,"from":"user"}`:                  12,
		`{"t":"msg","id":7}`:                                 7,
		`{"t":"msg","from":"user","id":3}`:                   -1,
		`{"t":"msg","id":`:                                   -1,
		`{"t":"msg","id":4x,"from":"user"}`:                  -1,
		`{"t":"msg","id":"5"}`:                               -1,
		`{"t":"msg","id":1234567890123456789,"from":"user"}`: -1,
	} {
		id, ok := msgLineID([]byte(line))
		if !ok {
			id = -1
		}
		if id != want {
			t.Errorf("msgLineID(%s) = %d, want %d", line, id, want)
		}
	}
}

// A compaction whose log could not be opened again after the rename (out of
// file handles, say) still stands: the next write opens the log. Every write
// said "chat is closed" before, and Clear put back in memory the messages the
// file had already lost.
func TestACompactionThatCannotReopenTheLogStands(t *testing.T) {
	s, dir := openTemp(t)
	if _, err := s.Post(FromUser, "before", "", ""); err != nil {
		t.Fatal(err)
	}
	failing := errors.New("too many open files")
	s.openLog = func(string) (*os.File, error) { return nil, failing }
	n, err := s.Clear()
	if err != nil || n != 1 {
		t.Fatalf("Clear = %d, %v; want the one message gone", n, err)
	}
	if msgs, _ := s.Before(0, 10); len(msgs) != 0 {
		t.Errorf("memory kept what the file lost: %+v", msgs)
	}
	if _, err := s.Post(FromUser, "while it cannot open", "", ""); !errors.Is(err, failing) {
		t.Errorf("a write without a log = %v, want the open's error", err)
	}
	s.openLog = openForAppend
	if _, err := s.Post(FromUser, "after", "", ""); err != nil {
		t.Fatalf("the log was not opened again: %v", err)
	}
	_ = s.Close()
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	if msgs, _ := again.Before(0, 10); len(msgs) != 1 || msgs[0].Text != "after" {
		t.Errorf("after reopening: %+v", msgs)
	}
}

// A message waits until someone it is for has it, past the memory bound: a
// cursor older than the newest 5,000 messages skipped the rest without a
// word. Past the bound of all kept, the oldest go anyway, and the agents
// they were for are told how many, once.
func TestMessagesWaitPastTheMemoryBound(t *testing.T) {
	s, _ := openTemp(t)
	s.keep, s.maxKept = 4, 10
	post := func(n int, to string) {
		t.Helper()
		for i := 0; i < n; i++ {
			if _, err := s.PostTo(FromUser, "m", "test", "", to); err != nil {
				t.Fatal(err)
			}
		}
	}
	post(3, "")
	s.Mark(MarkDelivered, 3)
	post(8, "") // #4-#11, nobody has them
	if msgs, _ := s.AfterFor("", 3, 50); len(msgs) != 8 || msgs[0].ID != 4 {
		t.Fatalf("waiting messages went from memory: %d kept, first %+v", len(msgs), msgs)
	}
	if msgs, _ := s.Before(0, 50); len(msgs) != 8 {
		t.Errorf("what the agent had stayed past the bound: %d messages kept", len(msgs))
	}

	post(5, "") // #12-#16: 13 waiting, 10 kept at most
	msgs, _, lost := s.TakeFor("", 3, 50)
	if len(msgs) != 10 || msgs[0].ID != 7 || lost != 3 {
		t.Fatalf("past the bound: took %d from #%d, lost %d; want 10 from #7, 3 lost", len(msgs), msgs[0].ID, lost)
	}
	if _, _, lost := s.TakeFor("", 16, 50); lost != 0 {
		t.Errorf("the lost were told again: %d", lost)
	}

	// A named agent hears of its own only.
	if _, _, err := s.Join("Athena", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Join("Hermes", ""); err != nil {
		t.Fatal(err)
	}
	s.TakeFor("Athena", s.MarksFor("Athena").Delivered, 50) // Hermes's joining
	post(11, "Hermes")
	post(4, "Athena")
	if _, _, lost := s.TakeFor("Athena", s.MarksFor("Athena").Delivered, 50); lost != 0 {
		t.Errorf("Athena was told of Hermes's lost messages: %d", lost)
	}
	if msgs, _, lost := s.TakeFor("Hermes", s.MarksFor("Hermes").Delivered, 50); lost == 0 || len(msgs) == 0 {
		t.Errorf("Hermes took %d and heard of %d lost", len(msgs), lost)
	}
}

func TestWaitForWakesOnPostAndClose(t *testing.T) {
	s, _ := openTemp(t)
	cond := func() bool { return s.LastID(FromUser) > 0 }

	done := make(chan bool)
	go func() { done <- s.WaitFor(context.Background(), 5*time.Second, cond) }()
	time.Sleep(20 * time.Millisecond)
	_, _ = s.Post(FromUser, "wake", "", "")
	select {
	case got := <-done:
		if !got {
			t.Fatal("WaitFor returned false after a post")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitFor did not wake on a post")
	}

	if s.WaitFor(context.Background(), 10*time.Millisecond, func() bool { return false }) {
		t.Fatal("WaitFor reported a condition that never held")
	}

	go func() { done <- s.WaitFor(context.Background(), 5*time.Second, func() bool { return false }) }()
	time.Sleep(20 * time.Millisecond)
	_ = s.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not wake a waiter")
	}
}

func TestUserSignal(t *testing.T) {
	s, _ := openTemp(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signal := s.UserSignal(ctx, "", 0)
	_, _ = s.Post(FromAgent, "agent talk does not count", "", "")
	select {
	case <-signal:
		t.Fatal("an agent message fired the user signal")
	case <-time.After(30 * time.Millisecond):
	}
	_, _ = s.Post(FromUser, "now", "", "")
	select {
	case <-signal:
	case <-time.After(2 * time.Second):
		t.Fatal("a user message did not fire the signal")
	}
}

func TestImportHints(t *testing.T) {
	s, _ := openTemp(t)
	hints := t.TempDir()
	pending := filepath.Join(hints, "pending")
	if err := os.MkdirAll(pending, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"b.json":     `{"text":"second","createdAt":"2026-01-01T00:02:00Z"}`,
		"a.json":     `{"text":"first","createdAt":"2026-01-01T00:01:00Z"}`,
		"empty.json": `{"text":"  "}`,
		"notes.txt":  `ignored`,
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(pending, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n := s.ImportHints(hints); n != 2 {
		t.Fatalf("imported %d, want 2", n)
	}
	msgs, _ := s.After(0, FromUser, 10)
	if len(msgs) != 2 || msgs[0].Text != "first" || msgs[1].Via != "hint" {
		t.Fatalf("imported messages = %+v", msgs)
	}
	if n := s.ImportHints(hints); n != 0 {
		t.Fatalf("second import moved %d, want 0", n)
	}
	if _, err := os.Stat(filepath.Join(hints, "consumed", "a.json")); err != nil {
		t.Errorf("imported hint not moved to consumed: %v", err)
	}
}

func TestRetractTakesBackWhatTheAgentHasNotHad(t *testing.T) {
	s, dir := openTemp(t)
	first, _ := s.Post(FromUser, "delivered one", "", "")
	s.Mark(MarkDelivered, first.ID)
	slip, _ := s.Post(FromUser, "oops, wrong window", "", "")
	reply, _ := s.Post(FromAgent, "hello", "", "")

	if _, err := s.Retract(first.ID); err == nil {
		t.Error("a delivered message was taken back")
	}
	if _, err := s.Retract(reply.ID); err == nil {
		t.Error("the agent's message was taken back")
	}
	if _, err := s.Retract(slip.ID); err != nil {
		t.Fatal(err)
	}
	if msgs, _ := s.After(first.ID, FromUser, 10); len(msgs) != 0 {
		t.Errorf("the slip would still be delivered: %+v", msgs)
	}
	if s.LastID(FromUser) != first.ID {
		t.Errorf("newest user id = %d, want %d", s.LastID(FromUser), first.ID)
	}
	if got := s.Retracted(); len(got) != 1 || got[0] != slip.ID {
		t.Errorf("Retracted = %v", got)
	}

	// Gone after a reload and a compaction, and its id is never reused.
	_ = s.Close()
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if msgs, _ := again.After(0, "", 10); len(msgs) != 2 {
		t.Errorf("after reload %d messages, want 2", len(msgs))
	}
	last, _ := again.Post(FromUser, "last", "", "")
	if _, err := again.Retract(last.ID); err != nil {
		t.Fatal(err)
	}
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
	if next, _ := third.Post(FromUser, "next", "", ""); next.ID != last.ID+1 {
		t.Errorf("next id = %d, want %d: a taken-back id came back", next.ID, last.ID+1)
	}
}

func TestSearchFindsEveryWordNewestFirst(t *testing.T) {
	s, _ := openTemp(t)
	for _, text := range []string{"Drop caps render wrong", "book fonts are missing", "The Book FONTS setting", "unrelated"} {
		if _, err := s.Post(FromUser, text, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	got, total := s.Search("fonts book", 1)
	if total != 2 || len(got) != 1 || got[0].Text != "The Book FONTS setting" {
		t.Errorf("Search = %+v, %d", got, total)
	}
	if got, total := s.Search("   ", 10); got != nil || total != 0 {
		t.Errorf("an empty query found %+v", got)
	}
}

func TestClearDropsMessagesButKeepsTheListAndTheIDs(t *testing.T) {
	s, dir := openTemp(t)
	for _, c := range []struct{ from, text string }{{FromUser, "first"}, {FromAgent, "reply"}, {FromUser, "waiting"}} {
		if _, err := s.Post(c.from, c.text, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	item, err := s.AddTodo(FromUser, "keep me", "", "")
	if err != nil {
		t.Fatal(err)
	}
	s.Mark(MarkDelivered, 1)
	last, epoch := s.LastID(""), s.Epoch()
	changed := s.Changed()

	n, err := s.Clear()
	if err != nil || n != 4 {
		t.Fatalf("Clear = %d, %v; want the 3 messages and the TODO notice", n, err)
	}
	select {
	case <-changed:
	default:
		t.Error("Clear did not wake the waiters")
	}
	check := func(name string, s *Store) {
		t.Helper()
		if msgs, _ := s.Before(0, 10); len(msgs) != 0 {
			t.Errorf("%s: messages left: %+v", name, msgs)
		}
		if s.Epoch() == epoch {
			t.Errorf("%s: the epoch did not change", name)
		}
		if todos := s.Todos(); len(todos) != 1 || todos[0].ID != item.ID {
			t.Errorf("%s: TODO list = %+v", name, todos)
		}
		if s.LastID(FromUser) != 0 || s.Marks().Delivered != 1 {
			t.Errorf("%s: last user %d, marks %+v", name, s.LastID(FromUser), s.Marks())
		}
	}
	check("after Clear", s)
	_ = s.Close()

	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	check("after reopening", again)
	if m, _ := again.Post(FromUser, "new start", "", ""); m.ID != last+1 {
		t.Errorf("next id = %d, want %d: an id came back after the clear", m.ID, last+1)
	}
}
