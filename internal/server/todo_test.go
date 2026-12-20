package server

import (
	"encoding/json"
	"strings"
	"testing"

	"mcp_coder/internal/chat"
)

// The tool hands expect and restore to the store: a set naming the wrong
// item by its first words changes nothing, and an earlier note comes back
// (Mike #7639, TODO #364).
func TestTodoToolChecksTheItemAndRestoresANote(t *testing.T) {
	_, session := chatServer(t)
	callTool(t, session, "todo", map[string]any{"add": []string{"Neiro hunt"}}, nil)
	callTool(t, session, "todo", map[string]any{"set": []map[string]any{{"id": 1, "note": "the finding"}}}, nil)
	callTool(t, session, "todo", map[string]any{"set": []map[string]any{{"id": 1, "note": "overwritten"}}}, nil)
	res := callTool(t, session, "todo", map[string]any{"set": []map[string]any{{"id": 1, "expect": "Sayumi review", "status": "done", "addNote": "fixed in abc1234"}}}, nil)
	if text := contentText(res); !res.IsError || !strings.Contains(text, "check the id") {
		t.Fatalf("a wrong item was changed:\n%s", text)
	}
	res = callTool(t, session, "todo", map[string]any{"set": []map[string]any{{"id": 1, "expect": "neiro HUNT", "restore": 1}}}, nil)
	if res.IsError {
		t.Fatalf("restore: %s", contentText(res))
	}
	if text := contentText(callTool(t, session, "todo", map[string]any{"all": true}, nil)); !strings.Contains(text, "note: the finding") {
		t.Errorf("the earlier note did not come back:\n%s", text)
	}
}

func TestTodoToolAddsChangesAndLists(t *testing.T) {
	srv, session := chatServer(t)

	res := callTool(t, session, "todo", map[string]any{"add": []string{"Fix the drop cap", "Book fonts"}}, nil)
	text := contentText(res)
	if res.IsError || !strings.Contains(text, "added #1; added #2") || !strings.Contains(text, "TODO list: 0 in work, 2 pending, 0 finished.") {
		t.Fatalf("add:\n%s", text)
	}
	if strings.Contains(text, "Book fonts") {
		t.Errorf("a change should be confirmed with the counts, not the whole list again:\n%s", text)
	}
	if text := contentText(callTool(t, session, "todo", map[string]any{}, nil)); !strings.Contains(text, "#2 pending: Book fonts (agent)") {
		t.Fatalf("list:\n%s", text)
	}
	var out TodoOutput
	raw, _ := json.Marshal(res.StructuredContent)
	_ = json.Unmarshal(raw, &out)
	if out.Pending != 2 || len(out.Changed) != 2 {
		t.Errorf("structured = %s", raw)
	}

	res = callTool(t, session, "todo", map[string]any{
		"set":    []map[string]any{{"id": 1, "status": "in work", "note": "half done"}},
		"remove": []int{2},
	}, nil)
	text = contentText(res)
	if !strings.Contains(text, "#1 is in work") || !strings.Contains(text, "deleted #2") {
		t.Fatalf("set and remove:\n%s", text)
	}
	if text := contentText(callTool(t, session, "todo", map[string]any{"all": true}, nil)); !strings.Contains(text, "note: half done") {
		t.Fatalf("list after set:\n%s", text)
	}

	// One value where a list goes is read as a list of one.
	res = callTool(t, session, "todo", map[string]any{"add": "Third", "remove": 9}, nil)
	text = contentText(res)
	if res.IsError || !strings.Contains(text, "added #3") || !strings.Contains(text, "#9 not deleted") {
		t.Fatalf("single values:\n%s", text)
	}

	res = callTool(t, session, "todo", map[string]any{"set": []map[string]any{{"id": 7, "status": "done"}}}, nil)
	if !res.IsError {
		t.Errorf("a call whose every change failed should be an error:\n%s", contentText(res))
	}

	// The agent's own changes are told in the chat, but not back to it.
	if strings.Contains(contentText(callTool(t, session, "list_roots", nil, nil)), "TODO") {
		t.Error("the agent was told of its own TODO changes")
	}
	msgs, _ := srv.chat.store.After(0, chat.FromAgent, 50)
	if len(msgs) < 4 || msgs[0].Kind != chat.KindTodo {
		t.Errorf("agent TODO notices = %+v", msgs)
	}
}

func TestUserTodoChangesReachTheAgent(t *testing.T) {
	srv, session := chatServer(t)
	if _, err := srv.chat.store.AddTodo(chat.FromUser, "Rewrite the chat page", "", ""); err != nil {
		t.Fatal(err)
	}
	text := contentText(callTool(t, session, "list_roots", nil, nil))
	if !strings.Contains(text, "[TODO list] Added TODO #1: Rewrite the chat page") {
		t.Fatalf("the user's change did not arrive:\n%s", text)
	}
	list := contentText(callTool(t, session, "todo", nil, nil))
	if !strings.Contains(list, "#1 pending: Rewrite the chat page (user)") {
		t.Errorf("list:\n%s", list)
	}
}

// A message handed to an agent is delivered at once and seen only when the
// agent acknowledges it: further calls, the TODO list's included, prove nothing.
func TestSeenWaitsForAnAck(t *testing.T) {
	srv, session := chatServer(t)
	postUser(t, srv, "are you there?")
	callTool(t, session, "list_roots", nil, nil)
	if marks := srv.chat.store.Marks(); marks.Delivered != 1 || marks.Seen != 0 {
		t.Fatalf("after delivery marks = %+v, want delivered 1, seen 0", marks)
	}
	callTool(t, session, "list_roots", nil, nil)
	callTool(t, session, "todo", nil, nil)
	if marks := srv.chat.store.Marks(); marks.Seen != 0 {
		t.Fatalf("after more calls marks = %+v, want seen 0", marks)
	}
	callTool(t, session, "chat", map[string]any{"ack": 5}, nil)
	if marks := srv.chat.store.Marks(); marks.Seen != 1 {
		t.Fatalf("after the ack marks = %+v, want seen 1 (an ack never passes what was delivered)", marks)
	}
}

// The user's changes to the TODO list are told once: they ask nothing, so they
// are not shown again.
func TestTodoChangesAreToldOnce(t *testing.T) {
	srv, session := chatServer(t)
	if _, err := srv.chat.store.AddTodo(chat.FromUser, "Rewrite the chat page", "", ""); err != nil {
		t.Fatal(err)
	}
	if first := contentText(callTool(t, session, "list_roots", nil, nil)); !strings.Contains(first, "Rewrite the chat page") {
		t.Fatalf("first reply:\n%s", first)
	}
	if second := contentText(callTool(t, session, "list_roots", nil, nil)); strings.Contains(second, "Rewrite") {
		t.Fatalf("a TODO change came back:\n%s", second)
	}
}
