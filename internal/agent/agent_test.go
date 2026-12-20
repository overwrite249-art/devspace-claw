package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// scripted is a model that answers from a list, recording what it was sent.
type scripted struct {
	mu      sync.Mutex
	replies []Reply
	seen    [][]Turn
	block   chan struct{}
}

func (m *scripted) Complete(ctx context.Context, _ string, turns []Turn, _ []ToolSpec) (Reply, error) {
	m.mu.Lock()
	m.seen = append(m.seen, append([]Turn(nil), turns...))
	if len(m.replies) == 0 {
		m.mu.Unlock()
		if m.block != nil {
			<-ctx.Done()
			return Reply{}, ctx.Err()
		}
		return Reply{Text: "out of script"}, nil
	}
	r := m.replies[0]
	m.replies = m.replies[1:]
	m.mu.Unlock()
	return r, nil
}

// fakeSession answers every tool with its name and arguments.
type fakeSession struct{ calls []string }

func (f *fakeSession) Tools() []ToolSpec {
	return []ToolSpec{{Name: "bash", Description: "run", Schema: json.RawMessage(`{"type":"object"}`)}}
}
func (f *fakeSession) Instructions() string { return "server rules" }
func (f *fakeSession) Close() error         { return nil }
func (f *fakeSession) Call(_ context.Context, name string, args json.RawMessage) (string, bool, error) {
	f.calls = append(f.calls, name+" "+string(args))
	return strings.Repeat("o", 5000), false, nil
}

func connectTo(s Session) Connector {
	return func(context.Context) (Session, error) { return s, nil }
}

func TestAnswerRunsToolsUntilTheModelAnswers(t *testing.T) {
	model := &scripted{replies: []Reply{
		{Calls: []Call{{ID: "c1", Name: "bash", Arguments: json.RawMessage(`{"command":"ls"}`)}}},
		{Text: "two files"},
	}}
	session := &fakeSession{}
	a := New(model, connectTo(session), "", 10, "")
	var told []string
	a.OnTool = func(name string, args json.RawMessage) { told = append(told, Summary(name, args)) }
	steps := 0
	a.AfterStep = func() { steps++ }

	got, err := a.Answer(context.Background(), "what is here?")
	if err != nil || got != "two files" {
		t.Fatalf("Answer = %q, %v", got, err)
	}
	if len(session.calls) != 1 || session.calls[0] != `bash {"command":"ls"}` {
		t.Errorf("tool calls = %q", session.calls)
	}
	if len(told) != 1 || told[0] != "bash: ls" || steps != 1 {
		t.Errorf("told %q, %d steps", told, steps)
	}
	// The second model call saw the tool's answer, in full.
	last := model.seen[1][len(model.seen[1])-1]
	if last.Role != "tool" || last.CallID != "c1" || len(last.Text) != 5000 {
		t.Errorf("the model saw %+v", last)
	}
	// The kept conversation shortens old tool answers.
	if a.Turns() != 4 {
		t.Fatalf("kept %d turns, want 4", a.Turns())
	}
	for _, turn := range a.history {
		if turn.Role == "tool" && len(turn.Text) > keptToolText+64 {
			t.Errorf("an old tool answer is kept whole: %d bytes", len(turn.Text))
		}
	}
	// The next message continues the conversation.
	model.replies = []Reply{{Text: "sure"}}
	if _, err := a.Answer(context.Background(), "thanks"); err != nil {
		t.Fatal(err)
	}
	if n := len(model.seen[2]); n != 5 || model.seen[2][0].Text != "what is here?" {
		t.Errorf("the second answer saw %d turns: %+v", n, model.seen[2])
	}
	a.Reset()
	if a.Turns() != 0 {
		t.Errorf("Reset kept %d turns", a.Turns())
	}
}

func TestAnswerStopsAtMaxSteps(t *testing.T) {
	call := Reply{Calls: []Call{{ID: "c", Name: "bash", Arguments: json.RawMessage(`{}`)}}}
	model := &scripted{replies: []Reply{call, call, call}}
	a := New(model, connectTo(&fakeSession{}), "", 2, "")
	got, err := a.Answer(context.Background(), "loop")
	if err != nil || !strings.Contains(got, "stopped after 2 steps") {
		t.Fatalf("Answer = %q, %v", got, err)
	}
}

func TestStopCancelsTheAnswerAndKeepsAValidConversation(t *testing.T) {
	model := &scripted{block: make(chan struct{})}
	a := New(model, connectTo(&fakeSession{}), "", 5, "")
	done := make(chan error, 1)
	go func() {
		_, err := a.Answer(context.Background(), "long job")
		done <- err
	}()
	for !a.Busy() {
	}
	for !a.Stop() {
	}
	if err := <-done; !errors.Is(err, ErrStopped) {
		t.Fatalf("err = %v, want ErrStopped", err)
	}
	if a.Busy() || a.Stop() {
		t.Error("still busy after the stop")
	}
	if h := a.history; len(h) != 2 || h[0].Role != "user" || h[1].Role != "assistant" {
		t.Errorf("history after a stop: %+v", h)
	}
}

func TestCloseCallsAnswersDanglingCalls(t *testing.T) {
	turns := []Turn{{Role: "user", Text: "x"}, {Role: "assistant", Calls: []Call{{ID: "a"}, {ID: "b"}}}, {Role: "tool", CallID: "a"}}
	got := closeCalls(turns)
	if len(got) != 4 || got[3].CallID != "b" || !got[3].IsError {
		t.Fatalf("closeCalls = %+v", got)
	}
}

func TestTheHistoryOutlivesARestart(t *testing.T) {
	path := t.TempDir() + "/session.json"
	a := New(&scripted{replies: []Reply{{Text: "hi"}}}, connectTo(&fakeSession{}), "", 3, path)
	if _, err := a.Answer(context.Background(), "hello"); err != nil {
		t.Fatal(err)
	}
	b := New(&scripted{}, connectTo(&fakeSession{}), "", 3, path)
	if b.Turns() != 2 {
		t.Fatalf("a new agent read %d turns, want 2", b.Turns())
	}
}

// The wire formats, against fake APIs.
func TestOpenAIWireFormat(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("request %s %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":null,"tool_calls":[{"id":"x","function":{"name":"read","arguments":"{\"path\":\"a\"}"}}]}}]}`))
	}))
	defer srv.Close()
	m := NewModel("openai", srv.URL+"/v1", "k", "gpt-test")
	turns := []Turn{
		{Role: "user", Text: "hi"},
		{Role: "assistant", Calls: []Call{{ID: "p", Name: "ls", Arguments: json.RawMessage(`{}`)}}},
		{Role: "tool", CallID: "p", Text: "a b"},
	}
	r, err := m.Complete(context.Background(), "sys", turns, []ToolSpec{{Name: "read", Schema: json.RawMessage(`{"properties":{}}`)}})
	if err != nil || len(r.Calls) != 1 || r.Calls[0].Name != "read" || string(r.Calls[0].Arguments) != `{"path":"a"}` {
		t.Fatalf("reply %+v, %v", r, err)
	}
	msgs := body["messages"].([]any)
	if len(msgs) != 4 || msgs[0].(map[string]any)["role"] != "system" || msgs[3].(map[string]any)["tool_call_id"] != "p" {
		t.Errorf("messages %v", msgs)
	}
	fn := body["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)
	if fn["parameters"].(map[string]any)["type"] != "object" {
		t.Errorf("a schema without a type was sent as %v", fn["parameters"])
	}
}

func TestAnthropicWireFormat(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "k" || r.Header.Get("anthropic-version") == "" {
			t.Errorf("request %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"ok"},{"type":"tool_use","id":"t1","name":"bash","input":{"command":"ls"}}]}`))
	}))
	defer srv.Close()
	m := NewModel("anthropic", srv.URL, "k", "claude-test")
	turns := []Turn{
		{Role: "user", Text: "hi"},
		{Role: "assistant", Calls: []Call{{ID: "a", Name: "ls"}, {ID: "b", Name: "ls"}}},
		{Role: "tool", CallID: "a", Text: "1"},
		{Role: "tool", CallID: "b", Text: "2", IsError: true},
	}
	r, err := m.Complete(context.Background(), "sys", turns, nil)
	if err != nil || r.Text != "ok" || len(r.Calls) != 1 || r.Calls[0].ID != "t1" {
		t.Fatalf("reply %+v, %v", r, err)
	}
	msgs := body["messages"].([]any)
	// The two tool answers go back as one user message.
	if len(msgs) != 3 || len(msgs[2].(map[string]any)["content"].([]any)) != 2 || body["system"] != "sys" {
		t.Errorf("messages %v", msgs)
	}
}

func TestAModelErrorSaysTheStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"bad key"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	_, err := NewModel("openai", srv.URL, "k", "m").Complete(context.Background(), "", nil, nil)
	if err == nil || !strings.Contains(err.Error(), "401") || !strings.Contains(err.Error(), "bad key") {
		t.Fatalf("err = %v", err)
	}
}

func TestTheSystemPromptCarriesTheMemories(t *testing.T) {
	a := New(&scripted{}, connectTo(&fakeSession{}), "call me bro", 10, "")
	if got := a.system("server rules"); strings.Contains(got, "memories") {
		t.Fatalf("no Memories func, yet the prompt has some:\n%s", got)
	}
	a.Memories = func() string { return "Your saved memories:\n[m_1] likes dark themes" }
	got := a.system("server rules")
	for _, want := range []string{"call me bro", "server rules", "[m_1] likes dark themes"} {
		if !strings.Contains(got, want) {
			t.Errorf("the system prompt lacks %q", want)
		}
	}
	a.Memories = func() string { return "  " }
	if got := a.system(""); strings.HasSuffix(got, "\n\n") {
		t.Error("an empty memory left a blank section")
	}
}
