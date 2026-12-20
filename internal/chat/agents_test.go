package chat

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// An agent taken out of the room gives its TODO items back: its name is free,
// and a newcomer that took it found them listed as given to it.
func TestAnAgentTakenOutGivesItsItemsBack(t *testing.T) {
	s, dir := openTemp(t)
	for _, name := range []string{"A", "B"} {
		if _, _, err := s.Join(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	item, err := s.AddTodoFor(FromUser, "parse", "", "", "b")
	if err != nil || item.Owner != "B" {
		t.Fatalf("AddTodoFor = %+v, %v", item, err)
	}
	if _, err := s.AddTodoFor(FromUser, "lost", "", "", "Nobody"); err == nil || len(s.Todos()) != 1 {
		t.Errorf("an item for no agent: %v, list %+v", err, s.Todos())
	}
	if err := s.RemoveAgent("B"); err != nil {
		t.Fatal(err)
	}
	msgs, _ := s.Before(0, 1)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "#1 go back to the list") {
		t.Errorf("the room was not told: %+v", msgs)
	}
	if _, _, err := s.Join("B", ""); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.Close() })
	if todos := again.Todos(); len(todos) != 1 || todos[0].Owner != "" {
		t.Errorf("the newcomer called B got the item: %+v", todos)
	}
}

// A key offered with a name nobody has is refused: it registered any name it
// came with, past the pool, a lead's look-alike included ("Ζeus", with a
// Greek Zeta). And an agent taken out of the room that comes back with its
// key is told to join afresh, not quietly given a new one.
func TestAKeyForANameNobodyHasIsRefused(t *testing.T) {
	s, _ := openTemp(t)
	_, key, err := s.Join("Zeus", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"\u0396eus", "Zeus2", "Moonbeam-7"} {
		if _, _, err := s.Join(name, "ak-0000000000000000"); !errors.Is(err, ErrNoAgent) {
			t.Errorf("Join(%q) with a key = %v, want ErrNoAgent", name, err)
		}
	}
	if len(s.Agents()) != 1 {
		t.Errorf("agents = %+v", s.Agents())
	}
	if _, fresh, err := s.Join("zeus", key); err != nil || fresh != "" {
		t.Errorf("Zeus coming back with his key: %q, %v", fresh, err)
	}
	if err := s.RemoveAgent("Zeus"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Join("Zeus", key); !errors.Is(err, ErrNoAgent) {
		t.Errorf("a removed agent's key came back as a new agent: %v", err)
	}
}

// Newcomers asking for any name at once each get one of their own: the pick
// and the join took two locks, so a burst of joins (ten agents this morning)
// handed two of them the same name, and the second was refused it.
func TestJoinPoolHandsOutEachNameOnce(t *testing.T) {
	s, _ := openTemp(t)
	pool := []string{"Athena", "Apollo", "Artemis", "Boreas", "Circe", "Demeter", "Dionysus", "Eos"}
	var wg sync.WaitGroup
	names, keys := make([]string, len(pool)), make([]string, len(pool))
	errs := make([]error, len(pool))
	for i := range pool {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, key, err := s.JoinPool("any", pool)
			names[i], keys[i], errs[i] = a.Name, key, err
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for i := range pool {
		if errs[i] != nil {
			t.Errorf("join %d: %v", i, errs[i])
		}
		if seen[names[i]] || seen[keys[i]] {
			t.Errorf("handed out twice: %q", names[i])
		}
		seen[names[i]], seen[keys[i]] = true, true
	}
	if _, _, err := s.JoinPool("any", pool); err == nil {
		t.Error("a ninth newcomer got a name from a pool of eight")
	}
	if _, _, err := s.JoinPool("athena", pool); !errors.Is(err, ErrNameTaken) {
		t.Errorf("a taken pool name: %v", err)
	}
}

// FreeNames is the pool less the names taken, in the pool's order, so a
// newcomer picks one before it joins (Mike #5523, TODO #228).
func TestFreeNamesLeaveOutTheTakenOnes(t *testing.T) {
	s, _ := openTemp(t)
	pool := []string{"Athena", "Apollo", "Artemis"}
	if got := strings.Join(s.FreeNames(pool), ","); got != "Athena,Apollo,Artemis" {
		t.Errorf("an empty room: %s", got)
	}
	if _, _, err := s.JoinPool("athena", pool); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.FreeNames(pool), ","); got != "Apollo,Artemis" {
		t.Errorf("with Athena taken: %s", got)
	}
}

func TestJoinNamesAnAgentOnceAndItsKeyResumesIt(t *testing.T) {
	s, dir := openTemp(t)
	first, key, err := s.Join("  Neiro  Claude ", "")
	if err != nil || first.Name != "Neiro Claude" || !strings.HasPrefix(key, keyPrefix) {
		t.Fatalf("join = %+v %q %v", first, key, err)
	}
	if _, _, err := s.Join("neiro claude", ""); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("a taken name without its key: %v", err)
	}
	if _, _, err := s.Join("Neiro Claude", "ak-0000000000000000"); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("a taken name with another key: %v", err)
	}
	again, none, err := s.Join("NEIRO CLAUDE", key)
	if err != nil || none != "" || again.Name != "Neiro Claude" {
		t.Fatalf("resume = %+v %q %v", again, none, err)
	}
	if a, ok := s.AgentByKey(key); !ok || a.Name != "Neiro Claude" {
		t.Fatalf("by key = %+v %v", a, ok)
	}
	if _, ok := s.AgentByKey("ak-nope"); ok {
		t.Fatal("an unknown key found an agent")
	}
	for _, bad := range []string{"", "  ", "all", "user", "agent", "a/b", strings.Repeat("x", 33)} {
		if _, _, err := s.Join(bad, ""); !errors.Is(err, ErrBadName) {
			t.Errorf("name %q: %v", bad, err)
		}
	}

	if err := s.SetLead("neiro claude"); err != nil {
		t.Fatal(err)
	}
	s.MarkFor("Neiro Claude", MarkSeen, 0)
	_ = s.Close()
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	agents := reopened.Agents()
	if len(agents) != 1 || !agents[0].Lead || agents[0].Name != "Neiro Claude" {
		t.Fatalf("after reopening = %+v", agents)
	}
	if _, _, err := reopened.Join("Neiro Claude", key); err != nil {
		t.Fatalf("the key outlives a restart: %v", err)
	}
}

// Who hears what in a room.
func TestMessagesGoToTheirAudience(t *testing.T) {
	s, _ := openTemp(t)
	for _, name := range []string{"A", "B"} {
		if _, _, err := s.Join(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	post := func(from, agent, to, text string) Message {
		t.Helper()
		m, err := s.PostTo(from, text, "test", agent, to)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	// A joined first, so A leads: the room talks through it.
	if s.Lead() != "A" {
		t.Fatalf("lead = %q, want the first agent", s.Lead())
	}
	toLead := post(FromUser, "", "", "to the lead")
	toAll := post(FromUser, "", "all", "everyone")
	toB := post(FromUser, "", "@b", "only B")
	aToUser := post(FromAgent, "A", "", "A to the user")
	bToLead := post(FromAgent, "B", "", "B to the lead")
	bToUser := post(FromAgent, "B", "user", "B to the user")
	aToB := post(FromAgent, "A", "B", "A to B")
	aToAll := post(FromAgent, "A", "all", "A to everyone")
	for _, c := range []struct {
		m    Message
		want string
	}{{toLead, "A"}, {toAll, ToAll}, {toB, "B"}, {aToUser, ""}, {bToLead, "A"}, {bToUser, ""}, {aToB, "B"}, {aToAll, ToAll}} {
		if c.m.To != c.want {
			t.Errorf("%q went to %q, want %q", c.m.Text, c.m.To, c.want)
		}
	}
	if _, err := s.PostTo(FromAgent, "x", "test", "A", "Nobody"); err == nil {
		t.Error("an unknown addressee was accepted")
	}
	if _, err := s.PostTo(FromUser, "x", "test", "", "user"); err == nil {
		t.Error("the user wrote to the user")
	}
	// Messages only: the room's notices (B joined) are checked below.
	ids := func(name string) []int64 {
		t.Helper()
		msgs, _ := s.AfterFor(name, 0, 50)
		var out []int64
		for _, m := range msgs {
			if m.Kind == "" {
				out = append(out, m.ID)
			}
		}
		return out
	}
	if msgs, _ := s.AfterFor("A", s.MarksFor("A").Delivered, 50); len(msgs) == 0 || msgs[0].Kind != KindRoom || msgs[0].Text != "B joined the chat." {
		t.Errorf("A was not told that B joined: %+v", msgs)
	}
	want := map[string][]int64{
		"A": {toLead.ID, toAll.ID, bToLead.ID},
		"B": {toAll.ID, toB.ID, aToB.ID, aToAll.ID},
		"":  {toAll.ID},
	}
	for name, wanted := range want {
		if got := ids(name); fmt.Sprint(got) != fmt.Sprint(wanted) {
			t.Errorf("%q hears %v, want %v", name, got, wanted)
		}
	}
	if got := s.LastFor("B"); got != aToAll.ID {
		t.Errorf("B's newest = %d, want %d", got, aToAll.ID)
	}
}

// Each agent has its own cursors: one acknowledging leaves the other's
// messages waiting.
func TestEachAgentHasItsOwnCursors(t *testing.T) {
	s, dir := openTemp(t)
	for _, name := range []string{"A", "B"} {
		if _, _, err := s.Join(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	m, err := s.PostTo(FromUser, "both of you", "test", "", ToAll)
	if err != nil {
		t.Fatal(err)
	}
	s.MarkFor("A", MarkDelivered, m.ID)
	s.MarkFor("B", MarkDelivered, m.ID)
	s.MarkFor("A", MarkSeen, m.ID)
	if waiting, _ := s.UnansweredFor("A", 10); len(waiting) != 0 {
		t.Errorf("A acknowledged it: %v", waiting)
	}
	if waiting, _ := s.UnansweredFor("B", 10); len(waiting) != 1 {
		t.Errorf("B did not: %v", waiting)
	}
	if marks := s.PageMarks(); marks.Seen != m.ID {
		t.Errorf("the page shows it seen once any agent saw it: %+v", marks)
	}
	if marks := s.Marks(); marks.Delivered != 0 {
		t.Errorf("named agents moved the anonymous agent's cursor: %+v", marks)
	}
	_ = s.Close()
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.Close() })
	if a, b := again.MarksFor("A"), again.MarksFor("B"); a.Seen != m.ID || b.Seen >= m.ID || b.Delivered != m.ID {
		t.Errorf("after reopening A %+v, B %+v", a, b)
	}
}

// A newcomer starts at the present: earlier messages are history, not news,
// except what the user wrote that no agent has received yet.
func TestANewAgentStartsAtThePresent(t *testing.T) {
	s, dir := openTemp(t)
	old, err := s.Post(FromUser, "an agent had this one", "test", "")
	if err != nil {
		t.Fatal(err)
	}
	s.Mark(MarkSeen, old.ID)
	unread, err := s.Post(FromUser, "said before anyone joined", "test", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Join("Late", ""); err != nil {
		t.Fatal(err)
	}
	marks := s.MarksFor("Late")
	if marks.Delivered != old.ID || marks.Seen != old.ID {
		t.Fatalf("newcomer marks = %+v, want both at #%d", marks, old.ID)
	}
	if msgs, _ := s.AfterFor("Late", marks.Delivered, 10); len(msgs) != 1 || msgs[0].ID != unread.ID {
		t.Errorf("the message nobody had should come to the newcomer: %v", msgs)
	}
	if page := s.PageMarks(); page.Delivered != old.ID {
		t.Errorf("joining is not receiving: page marks %+v", page)
	}

	// Once a named agent has it, the page shows it, also after reopening.
	s.MarkFor("Late", MarkDelivered, unread.ID)
	if page := s.PageMarks(); page.Delivered != unread.ID || s.Waiting() != 0 {
		t.Fatalf("after delivery page marks %+v, waiting %d", page, s.Waiting())
	}
	if _, err := s.Retract(unread.ID); err == nil {
		t.Error("a message a named agent has was taken back")
	}
	_ = s.Close()
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if page := again.PageMarks(); page.Delivered != unread.ID {
		t.Errorf("after reopening page marks %+v", page)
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
	t.Cleanup(func() { _ = third.Close() })
	if page := third.PageMarks(); page.Delivered != unread.ID || third.MarksFor("Late").Delivered != unread.ID || third.Marks().Delivered != old.ID {
		t.Errorf("after compaction page %+v, Late %+v, anonymous %+v", page, third.MarksFor("Late"), third.Marks())
	}
}

// A named agent's TODO changes carry its name, an item can be given to an agent,
// and both survive a compaction.
func TestTodoItemsKnowTheirAgents(t *testing.T) {
	s, dir := openTemp(t)
	if _, _, err := s.Join("Lead", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Join("Builder", ""); err != nil {
		t.Fatal(err)
	}
	item, err := s.AddTodo(AgentAuthor("Lead"), "build the page", "", "")
	if err != nil || item.By != FromAgent || item.Agent != "Lead" {
		t.Fatalf("added %+v %v", item, err)
	}
	owner := "@builder"
	item, changed, err := s.ChangeTodo(AgentAuthor("Lead"), item.ID, Change{Owner: &owner})
	if err != nil || !changed || item.Owner != "Builder" {
		t.Fatalf("given %+v %v %v", item, changed, err)
	}
	nobody := "Nobody"
	if _, _, err := s.ChangeTodo(AgentAuthor("Lead"), item.ID, Change{Owner: &nobody}); err == nil {
		t.Error("an item was given to an agent that never joined")
	}
	// The new owner is told; the item's other changes go to the user only.
	told, _ := s.AfterFor("Builder", s.MarksFor("Builder").Delivered, 10)
	if len(told) != 1 || told[0].Agent != "Lead" || !strings.Contains(told[0].Text, "Gave TODO #1 to Builder") {
		t.Fatalf("Builder was told %+v", told)
	}
	if _, err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.Close() })
	kept, ok := again.Todo(item.ID)
	if !ok || kept.Agent != "Lead" || kept.Owner != "Builder" {
		t.Fatalf("after compaction %+v", kept)
	}
}

// The first agent to join leads; when the lead goes, the agent here longest
// takes over, and the room is told.
func TestTheFirstAgentLeadsAndTheEldestTakesOver(t *testing.T) {
	s, _ := openTemp(t)
	for _, name := range []string{"First", "Second", "Third"} {
		if _, _, err := s.Join(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	if s.Lead() != "First" {
		t.Fatalf("lead = %q, want First", s.Lead())
	}
	if err := s.SetLead("Third"); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveAgent("Third"); err != nil {
		t.Fatal(err)
	}
	if s.Lead() != "First" {
		t.Fatalf("after the lead left the lead is %q, want First, here longest", s.Lead())
	}
	msgs, _ := s.Before(0, 1)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "Third was taken out of the chat. First leads now.") {
		t.Errorf("the room was not told: %+v", msgs)
	}
	if err := s.RemoveAgent("Second"); err != nil || s.Lead() != "First" {
		t.Errorf("removing another agent moved the lead: %q %v", s.Lead(), err)
	}
}

func TestRemoveAgentFreesItsName(t *testing.T) {
	s, _ := openTemp(t)
	if _, _, err := s.Join("A", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLead("A"); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveAgent("a"); err != nil {
		t.Fatal(err)
	}
	// The room hears of both, once: notices are not waiting for an answer.
	msgs, _ := s.AfterFor("", 0, 10)
	if len(msgs) != 2 || msgs[0].Kind != KindRoom || !strings.Contains(msgs[0].Text, "A leads now") || !strings.Contains(msgs[1].Text, "A was taken out") {
		t.Fatalf("room notices = %+v", msgs)
	}
	s.Mark(MarkDelivered, msgs[1].ID)
	if waiting, _ := s.Unanswered(10); len(waiting) != 0 {
		t.Errorf("notices wait for an answer: %+v", waiting)
	}
	if _, key, err := s.Join("A", ""); err != nil || key == "" {
		t.Fatalf("the name should be free again: %q %v", key, err)
	}
	if err := s.RemoveAgent("nobody"); err == nil {
		t.Error("removing an unknown agent succeeded")
	}
}

// A delivery takes its messages and counts them delivered under one lock, so
// the user cannot take one back in between: under load, messages were taken
// back on the page and delivered all the same.
func TestTakeForCountsWhatItHandsOutAsDelivered(t *testing.T) {
	s, _ := openTemp(t)
	first, _ := s.Post(FromUser, "one", "", "")
	second, _ := s.Post(FromUser, "two", "", "")
	msgs, more, _ := s.TakeFor("", 0, 1)
	if len(msgs) != 1 || msgs[0].ID != first.ID || !more {
		t.Fatalf("TakeFor = %+v, more %v; want #%d and more", msgs, more, first.ID)
	}
	if got := s.Marks().Delivered; got != first.ID {
		t.Errorf("delivered = %d, want %d", got, first.ID)
	}
	if _, err := s.Retract(first.ID); err == nil {
		t.Error("a message handed out was taken back")
	}
	if _, err := s.Retract(second.ID); err != nil {
		t.Errorf("the message not handed out could not be taken back: %v", err)
	}
	if msgs, _, _ := s.TakeFor("", first.ID, 10); len(msgs) != 0 {
		t.Errorf("nothing is left, yet TakeFor = %+v", msgs)
	}
	if got := s.Marks().Delivered; got != first.ID {
		t.Errorf("an empty take moved delivered to %d", got)
	}

	// A named agent's own cursor, the same way.
	if _, _, err := s.Join("Athena", ""); err != nil {
		t.Fatal(err)
	}
	m, _ := s.Post(FromUser, "for the lead", "", "")
	if msgs, _, _ := s.TakeFor("Athena", s.MarksFor("Athena").Delivered, 10); len(msgs) != 1 || msgs[0].ID != m.ID {
		t.Fatalf("Athena took %+v, want #%d", msgs, m.ID)
	}
	if got := s.MarksFor("Athena").Delivered; got != m.ID {
		t.Errorf("Athena's delivered = %d, want %d", got, m.ID)
	}
	if _, err := s.Retract(m.ID); err == nil {
		t.Error("a message Athena took was taken back")
	}
}

// The page's ticks and the waiting count follow each message's own audience:
// another agent's cursor passing the user's message to the lead showed it
// delivered and seen, and no longer waiting, while the lead had not had it.
func TestThePageTicksFollowTheAgentsAMessageIsFor(t *testing.T) {
	s, dir := openTemp(t)
	for _, name := range []string{"Athena", "Hermes"} {
		if _, _, err := s.Join(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	toLead, _ := s.Post(FromUser, "for the lead", "test", "")
	toHermes, _ := s.PostTo(FromAgent, "take the parser", "mcp", "Athena", "Hermes")
	s.MarkFor("Hermes", MarkSeen, toHermes.ID)
	if page := s.PageMarks(); page.Delivered >= toLead.ID || page.Seen >= toLead.ID {
		t.Errorf("Hermes's cursor shows the lead's message reached: %+v", page)
	}
	if n := s.Waiting(); n != 1 {
		t.Errorf("waiting = %d, want 1: the lead has not had it", n)
	}

	s.MarkFor("Athena", MarkDelivered, toLead.ID)
	if page := s.PageMarks(); page.Delivered != toLead.ID || page.Seen >= toLead.ID || s.Waiting() != 0 {
		t.Errorf("delivered to the lead: page %+v, waiting %d", page, s.Waiting())
	}
	s.MarkFor("Athena", MarkSeen, toLead.ID)
	if page := s.PageMarks(); page.Seen != toLead.ID {
		t.Errorf("acknowledged by the lead: page %+v", page)
	}

	// A message to an agent holds the ticks back until it has it, unless it
	// leaves the room.
	toHermesOnly, _ := s.PostTo(FromUser, "Hermes, a word", "test", "", "Hermes")
	later, _ := s.Post(FromUser, "for the lead again", "test", "")
	s.MarkFor("Athena", MarkDelivered, later.ID)
	if page := s.PageMarks(); page.Delivered >= toHermesOnly.ID {
		t.Errorf("a message Hermes has not had shows delivered: %+v", page)
	}
	if err := s.RemoveAgent("Hermes"); err != nil {
		t.Fatal(err)
	}
	if page := s.PageMarks(); page.Delivered != later.ID {
		t.Errorf("Hermes left, yet the ticks stop at %+v, want delivered #%d", page, later.ID)
	}

	// Worked out again on reopening; a page cursor an older log kept, ahead
	// of the agents, is not believed.
	_ = s.Close()
	f, err := os.OpenFile(filepath.Join(dir, FileName), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"t":"mark","k":"reach-delivered","upTo":999,"at":"2026-01-01T00:00:00Z"}` + "\n")
	_ = f.Close()
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = again.Close() })
	if page := again.PageMarks(); page.Delivered != later.ID || page.Seen != toLead.ID {
		t.Errorf("after reopening page %+v, want delivered #%d, seen #%d", page, later.ID, toLead.ID)
	}
}

// One message still waiting for an agent that has not called holds the
// page's cursors back; what reached other agents past it is named, so the
// page ticks it all the same.
func TestPageTicksNameWhatGotThereOnItsOwn(t *testing.T) {
	s, _ := openTemp(t)
	for _, name := range []string{"Athena", "Hermes"} {
		if _, _, err := s.Join(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	stuck, _ := s.PostTo(FromUser, "Hermes, a word", "test", "", "Hermes")
	toLead, _ := s.Post(FromUser, "for the lead", "test", "")
	s.MarkFor("Athena", MarkDelivered, toLead.ID)
	ticks := s.PageTicks()
	if ticks.Delivered >= stuck.ID || len(ticks.Reached) != 1 || ticks.Reached[0] != toLead.ID || len(ticks.Acked) != 0 {
		t.Fatalf("delivered past a waiting one: %+v", ticks)
	}
	s.MarkFor("Athena", MarkSeen, toLead.ID)
	if ticks := s.PageTicks(); len(ticks.Acked) != 1 || ticks.Acked[0] != toLead.ID {
		t.Fatalf("acknowledged past a waiting one: %+v", ticks)
	}
	// Once Hermes has its message, the cursors pass both and nothing is named.
	s.MarkFor("Hermes", MarkSeen, stuck.ID)
	if ticks := s.PageTicks(); ticks.Delivered != toLead.ID || ticks.Seen != toLead.ID || ticks.Reached != nil || ticks.Acked != nil {
		t.Fatalf("after Hermes had it: %+v", ticks)
	}
}

// The lead names a helper, who may stop any agent's job as the lead may; the
// choice survives a reopen and a compaction, and the room is told.
func TestTheHelperIsKeptAndTold(t *testing.T) {
	s, dir := openTemp(t)
	for _, name := range []string{"Lead", "Help"} {
		if _, _, err := s.Join(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetHelper("nobody"); err == nil {
		t.Error("an agent that never joined was made the helper")
	}
	if err := s.SetHelper("help"); err != nil {
		t.Fatal(err)
	}
	if s.Helper() != "Help" {
		t.Fatalf("helper = %q, want Help", s.Helper())
	}
	msgs, _ := s.Before(0, 1)
	if len(msgs) != 1 || msgs[0].Kind != KindRoom || !strings.Contains(msgs[0].Text, "Help helps the lead now") {
		t.Errorf("the room was not told: %+v", msgs)
	}
	_ = s.Close()
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again.Helper() != "Help" || again.Lead() != "Lead" {
		t.Fatalf("after reopening helper %q, lead %q", again.Helper(), again.Lead())
	}
	if _, err := again.Clear(); err != nil {
		t.Fatal(err)
	}
	_ = again.Close()
	third, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = third.Close() })
	if third.Helper() != "Help" {
		t.Fatalf("after compaction helper %q", third.Helper())
	}
	if err := third.SetHelper(""); err != nil || third.Helper() != "" {
		t.Errorf("clearing the helper: %q %v", third.Helper(), err)
	}
}
