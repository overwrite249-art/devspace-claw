package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"mcp_coder/internal/chat"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Rooms: several agents share one conversation (agents.go in chat). These
// tests drive them through the tools, one in-memory client playing every
// agent, which is how a harness looks to the server: one connection, many
// chats.

// joinAs joins the chat under name and returns the key it was given.
func joinAs(t *testing.T, session *mcp.ClientSession, name string) string {
	t.Helper()
	res := callTool(t, session, "chat", map[string]any{"join": name}, nil)
	if res.IsError {
		t.Fatalf("join %s: %s", name, resultText(res))
	}
	var out ChatOutput
	raw, _ := json.Marshal(res.StructuredContent)
	_ = json.Unmarshal(raw, &out)
	if !strings.HasPrefix(out.Key, "ak-") || !strings.Contains(resultText(res), out.Key) {
		t.Fatalf("join %s gave no key: %s", name, raw)
	}
	return out.Key
}

// A call with a key nobody has (a stale one, after the state was reset) names
// nobody: it got the anonymous agent's messages and moved its cursor, even
// on chat, where the call itself fails.
func TestACallWithAnUnknownKeyGetsNoMessages(t *testing.T) {
	srv, session := chatServer(t)
	postUser(t, srv, "for whoever is anonymous")
	for _, tool := range []string{"list_roots", "chat"} {
		res := callTool(t, session, tool, map[string]any{"as": "ak-0000000000000000"}, nil)
		if strings.Contains(resultText(res), "for whoever is anonymous") {
			t.Errorf("%s with an unknown key carried the message:\n%s", tool, resultText(res))
		}
	}
	if marks := srv.chat.store.Marks(); marks.Delivered != 0 {
		t.Errorf("the anonymous agent's cursor moved: %+v", marks)
	}
	if text := resultText(callTool(t, session, "list_roots", nil, nil)); !strings.Contains(text, "for whoever is anonymous") {
		t.Errorf("the anonymous agent did not get its message:\n%s", text)
	}
}

// A request sent from the page as a TODO item to an agent that is no longer
// in the room adds nothing: it was added, then refused the owner, and the
// page said "Not sent" for an item on the list (a retry added it twice).
func TestThePageAddsNoItemForAnAgentNobodyIs(t *testing.T) {
	srv, _ := chatServer(t)
	handler := srv.routes(http.NewServeMux())
	r := httptest.NewRequest("POST", "/chat/api/send", strings.NewReader(`{"text":"Fix the page","asTodo":true,"to":"Nobody"}`))
	r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
	r.Header.Set("Origin", "http://127.0.0.1:7676")
	r.Header.Set("X-Chat", "1")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || len(srv.chat.store.Todos()) != 0 {
		t.Errorf("%d %s; list %+v", w.Code, w.Body.String(), srv.chat.store.Todos())
	}
}

// The page speaks to the room: it lists the agents, sends to one of them,
// gives TODO items out, picks the lead and takes an agent out.
func TestChatPageRooms(t *testing.T) {
	srv, _ := chatServer(t)
	handler := srv.routes(http.NewServeMux())
	do := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
		if method == "POST" {
			r.Header.Set("Origin", "http://127.0.0.1:7676")
			r.Header.Set("X-Chat", "1")
			r.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	store := srv.chat.store
	for _, name := range []string{"Athena", "Hermes"} {
		if _, _, err := store.Join(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	var poll chatPollAnswer
	if err := json.Unmarshal(do("GET", "/chat/api/poll?init=1", "").Body.Bytes(), &poll); err != nil || len(poll.Agents) != 2 {
		t.Fatalf("poll agents = %+v %v", poll.Agents, err)
	}

	if w := do("POST", "/chat/api/send", `{"text":"only you","to":"Hermes"}`); w.Code != http.StatusOK {
		t.Fatalf("send to Hermes: %d %s", w.Code, w.Body.String())
	}
	heard := func(name, text string) bool {
		msgs, _ := store.AfterFor(name, 0, 50)
		for _, m := range msgs {
			if m.Text == text {
				return true
			}
		}
		return false
	}
	if !heard("Hermes", "only you") || heard("Athena", "only you") {
		t.Error("a message to Hermes went elsewhere")
	}
	if w := do("POST", "/chat/api/send", `{"text":"hello?","to":"Nobody"}`); w.Code != http.StatusBadRequest {
		t.Errorf("a message to an agent that never joined: %d", w.Code)
	}
	var sent struct {
		Todo chat.Item `json:"todo"`
	}
	w := do("POST", "/chat/api/send", `{"text":"Fix the page","asTodo":true,"to":"Hermes"}`)
	if err := json.Unmarshal(w.Body.Bytes(), &sent); err != nil || sent.Todo.Owner != "Hermes" {
		t.Fatalf("a TODO sent to Hermes: %d %s", w.Code, w.Body.String())
	}
	if w := do("POST", "/chat/api/todo", `{"op":"set","id":`+jsonInt(sent.Todo.ID)+`,"owner":""}`); w.Code != http.StatusOK {
		t.Fatalf("take it back: %d %s", w.Code, w.Body.String())
	}
	if item, _ := store.Todo(sent.Todo.ID); item.Owner != "" {
		t.Errorf("owner after taking it back = %q", item.Owner)
	}

	if w := do("POST", "/chat/api/agents", `{"op":"lead","name":"athena"}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"lead":true`) {
		t.Fatalf("make lead: %d %s", w.Code, w.Body.String())
	}
	if !heard("Hermes", "Athena leads now: it splits the work into TODO items, gives them out and settles conflicts.") {
		t.Error("the room was not told who leads")
	}
	if w := do("POST", "/chat/api/agents", `{"op":"remove","name":"Hermes"}`); w.Code != http.StatusOK || len(store.Agents()) != 1 {
		t.Fatalf("remove: %d %s", w.Code, w.Body.String())
	}
	for _, body := range []string{`{"op":"remove","name":"Hermes"}`, `{"op":"crown","name":"Athena"}`} {
		if w := do("POST", "/chat/api/agents", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", body, w.Code)
		}
	}
	if w := do("GET", "/chat/api/agents", ""); w.Code == http.StatusOK {
		t.Error("the agents endpoint took a GET")
	}
}

// The page hears which of the user's messages reached an agent past one still
// waiting for another, and its script ticks them.
func TestThePageTicksAMessagePastOneStillWaiting(t *testing.T) {
	srv, _ := chatServer(t)
	store := srv.chat.store
	for _, name := range []string{"Athena", "Hermes"} {
		if _, _, err := store.Join(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	stuck, _ := store.PostTo(chat.FromUser, "Hermes, a word", "test", "", "Hermes")
	toLead, _ := store.Post(chat.FromUser, "for the lead", "test", "")
	store.MarkFor("Athena", chat.MarkDelivered, toLead.ID)

	handler := srv.routes(http.NewServeMux())
	r := httptest.NewRequest("GET", "/chat/api/poll?init=1", nil)
	r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var poll struct {
		Marks struct {
			Delivered int64   `json:"delivered"`
			Reached   []int64 `json:"reached"`
		} `json:"marks"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &poll); err != nil {
		t.Fatal(err)
	}
	if poll.Marks.Delivered >= stuck.ID || len(poll.Marks.Reached) != 1 || poll.Marks.Reached[0] != toLead.ID {
		t.Errorf("poll marks = %+v, want #%d reached past #%d", poll.Marks, toLead.ID, stuck.ID)
	}
	script, err := chatUI.ReadFile("chatui/chat.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, uses := range []string{"state.marks.reached", "state.marks.acked"} {
		if !strings.Contains(string(script), uses) {
			t.Errorf("chat.js does not read %s", uses)
		}
	}
}

// clientNamed connects another client to srv, one that names itself name in
// its clientInfo and never joins the chat.
func clientNamed(t *testing.T, srv *Server, name string) *mcp.ClientSession {
	t.Helper()
	clientT, serverT := mcp.NewInMemoryTransports()
	ss, err := srv.createMcpServer().Connect(context.Background(), serverT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: name, Version: "1"}, nil).Connect(context.Background(), clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}
