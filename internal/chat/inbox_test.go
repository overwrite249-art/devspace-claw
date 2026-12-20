package chat

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// inboxRoom joins names and returns the store.
func inboxRoom(t *testing.T, names ...string) (*Store, string) {
	t.Helper()
	s, dir := openTemp(t)
	for _, name := range names {
		if _, _, err := s.Join(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	return s, dir
}

// waitingIDs are the ids an agent still has to acknowledge (delivered, not
// acknowledged).
func waitingIDs(s *Store, name string) []int64 {
	msgs, _ := s.UnansweredFor(name, 50)
	var ids []int64
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	return ids
}

// A burst of ten (the user's and another agent's) acknowledged one by one in
// any order loses none: each waits until its own ack, and only then goes
// (TODO #865, the test the item asks for).
func TestABurstAcknowledgedOneByOneLosesNone(t *testing.T) {
	s, _ := inboxRoom(t, "Zeus", "Apollo")
	var ids []int64
	for i := range 10 {
		var m Message
		var err error
		if i%3 == 0 {
			m, err = s.PostTo(FromAgent, fmt.Sprintf("agent %d", i), "test", "Zeus", "Apollo")
		} else {
			m, err = s.PostTo(FromUser, fmt.Sprintf("user %d", i), "test", "", "Apollo")
		}
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, m.ID)
	}
	s.MarkFor("Apollo", MarkDelivered, ids[len(ids)-1])
	order := slices.Clone(ids)
	rand.New(rand.NewPCG(7, 9)).Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
	for n, id := range order {
		res, err := s.AckFor("Apollo", []int64{id}, 0)
		if err != nil || !slices.Equal(res.Acked, []int64{id}) {
			t.Fatalf("ack #%d: %+v, %v", id, res, err)
		}
		left := waitingIDs(s, "Apollo")
		if len(left) != len(order)-n-1 || slices.Contains(left, id) {
			t.Fatalf("after %d acks the waiting are %v", n+1, left)
		}
		for _, other := range order[n+1:] {
			if !slices.Contains(left, other) {
				t.Fatalf("#%d went without its own ack (left %v)", other, left)
			}
		}
	}
	if got := s.MarksFor("Apollo").Seen; got != ids[len(ids)-1] {
		t.Errorf("Seen = %d once all are acknowledged, want %d", got, ids[len(ids)-1])
	}
}

// An 'up to' passes the agents' messages but not the user's: an agent that
// read the newest of a burst has not read the user's before it.
func TestAnUpToDoesNotAcknowledgeTheUsersMessages(t *testing.T) {
	s, _ := inboxRoom(t, "Zeus", "Apollo")
	u1, _ := s.PostTo(FromUser, "first", "test", "", "Apollo")
	a1, _ := s.PostTo(FromAgent, "from zeus", "test", "Zeus", "Apollo")
	u2, _ := s.PostTo(FromUser, "newest", "test", "", "Apollo")
	s.MarkFor("Apollo", MarkDelivered, u2.ID)
	s.MarkShown("Apollo", []int64{u1.ID, a1.ID, u2.ID})
	res, err := s.AckFor("Apollo", nil, u2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Acked, []int64{a1.ID, u2.ID}) || !slices.Equal(res.Skipped, []int64{u1.ID}) {
		t.Fatalf("ack up to #%d: %+v", u2.ID, res)
	}
	if left := waitingIDs(s, "Apollo"); !slices.Equal(left, []int64{u1.ID}) {
		t.Errorf("waiting %v, want only the user's first", left)
	}
	if res.Seen >= u1.ID {
		t.Errorf("Seen %d passed the unacknowledged #%d", res.Seen, u1.ID)
	}
}

// An 'up to' passes another agent's message only once a reply showed it in
// full: a preview is not a read (Iris on 0dfe082). And a name nobody has
// acknowledges nothing, not even the anonymous agent's messages.
func TestAnUpToNeedsTheAgentsMessageShownInFull(t *testing.T) {
	s, _ := inboxRoom(t, "Zeus", "Apollo")
	a1, _ := s.PostTo(FromAgent, "an assignment", "test", "Zeus", "Apollo")
	a2, _ := s.PostTo(FromAgent, "a later one", "test", "Zeus", "Apollo")
	s.MarkFor("Apollo", MarkDelivered, a2.ID)
	s.MarkShown("Apollo", []int64{a2.ID})
	res, err := s.AckFor("Apollo", nil, a2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Acked, []int64{a2.ID}) || !slices.Equal(res.Skipped, []int64{a1.ID}) {
		t.Fatalf("up to #%d with only #%d shown: %+v", a2.ID, a2.ID, res)
	}
	if _, err := s.AckFor("Nobody", []int64{a1.ID}, a2.ID); err == nil {
		t.Error("an unknown name acknowledged")
	}
	if s.Marks().Seen != 0 {
		t.Errorf("an unknown name moved the anonymous cursor: %+v", s.Marks())
	}
}

// An id that is not the agent's is refused and makes no receipt (Iris b):
// to someone else, its own, not posted yet, or not delivered to it yet.
func TestAnAckOfAnotherAgentsMessageIsRefused(t *testing.T) {
	s, _ := inboxRoom(t, "Zeus", "Apollo", "Circe")
	toCirce, _ := s.PostTo(FromAgent, "for circe", "test", "Zeus", "Circe")
	mine, _ := s.PostTo(FromAgent, "apollo says", "test", "Apollo", "Zeus")
	later, _ := s.PostTo(FromUser, "not delivered yet", "test", "", "Apollo")
	s.MarkFor("Apollo", MarkDelivered, mine.ID)
	res, err := s.AckFor("Apollo", []int64{toCirce.ID, mine.ID, later.ID, later.ID + 100}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Acked) != 0 || len(res.Refused) != 4 {
		t.Fatalf("refusals: %+v", res)
	}
	for _, id := range []int64{toCirce.ID, mine.ID, later.ID} {
		if by := s.AckedBy(id); len(by) != 0 {
			t.Errorf("#%d shows acked by %v", id, by)
		}
	}
	if rs := s.TakeReceipts("Zeus"); len(rs) != 0 {
		t.Errorf("Zeus got receipts for nothing: %+v", rs)
	}
}

// More than MaxAckIDs ids is an error, not a silent cut (Iris c).
func TestTooManyAcksAreRefused(t *testing.T) {
	s, _ := inboxRoom(t, "Apollo")
	ids := make([]int64, MaxAckIDs+1)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	if _, err := s.AckFor("Apollo", ids, 0); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("%d ids: %v", len(ids), err)
	}
}

// The sender hears who acknowledged its message, once; the page keeps who did,
// and both the acknowledgements and the receipts outlive a restart (the log
// and a compaction).
func TestReceiptsReachTheSenderAndOutliveARestart(t *testing.T) {
	s, dir := inboxRoom(t, "Zeus", "Apollo", "Circe")
	m, _ := s.PostTo(FromAgent, "both of you", "test", "Zeus", ToAll)
	u, _ := s.PostTo(FromUser, "and from me", "test", "", ToAll)
	for _, name := range []string{"Apollo", "Circe"} {
		s.MarkFor(name, MarkDelivered, u.ID)
	}
	if _, err := s.AckFor("Apollo", []int64{m.ID}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AckFor("Circe", []int64{m.ID, u.ID}, 0); err != nil {
		t.Fatal(err)
	}
	rs := s.TakeReceipts("Zeus")
	if len(rs) != 2 || rs[0] != (Receipt{ID: m.ID, Agent: "Apollo"}) || rs[1] != (Receipt{ID: m.ID, Agent: "Circe"}) {
		t.Fatalf("Zeus's receipts: %+v", rs)
	}
	if again := s.TakeReceipts("Zeus"); len(again) != 0 {
		t.Errorf("receipts came twice: %+v", again)
	}
	check := func(st *Store, when string) {
		t.Helper()
		if by := st.AckedBy(m.ID); !slices.Equal(by, []string{"Apollo", "Circe"}) {
			t.Errorf("%s: #%d acked by %v", when, m.ID, by)
		}
		if left := waitingIDs(st, "Apollo"); !slices.Equal(left, []int64{u.ID}) {
			t.Errorf("%s: Apollo still has %v, want [%d]", when, left, u.ID)
		}
		if left := waitingIDs(st, "Circe"); len(left) != 0 {
			t.Errorf("%s: Circe still has %v", when, left)
		}
	}
	check(s, "live")
	_ = s.Close()
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	check(again, "reopened")
	if rs := again.TakeReceipts("Zeus"); len(rs) != 0 {
		t.Errorf("a restart told old receipts again: %+v", rs)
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
	check(third, "compacted")
}

// A message delivered and not acknowledged stays in memory when the log
// trims, so it can be shown again in full.
func TestAnUnacknowledgedMessageOutlivesTheTrim(t *testing.T) {
	s, _ := inboxRoom(t, "Zeus", "Apollo")
	s.keep = 5
	old, _ := s.PostTo(FromUser, "read me", "test", "", "Apollo")
	s.MarkFor("Apollo", MarkDelivered, old.ID)
	for i := range 20 {
		m, _ := s.PostTo(FromUser, fmt.Sprintf("later %d", i), "test", "", "Zeus")
		s.MarkFor("Zeus", MarkSeen, m.ID)
	}
	if left := waitingIDs(s, "Apollo"); !slices.Equal(left, []int64{old.ID}) {
		t.Fatalf("after the trim Apollo has %v, want [%d]", left, old.ID)
	}
}
