package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"mcp_coder/internal/agent"
	"mcp_coder/internal/chat"
	"mcp_coder/internal/config"
	"mcp_coder/internal/telegram"
)

// fakeTelegram records what the bridge sends.
type fakeTelegram struct {
	mu     sync.Mutex
	sent   map[int64][]string
	typing int
}

func (f *fakeTelegram) Me(context.Context) (telegram.User, error) {
	return telegram.User{ID: 1, IsBot: true, Username: "clawbot"}, nil
}
func (f *fakeTelegram) Updates(ctx context.Context, _ int64, _ time.Duration) ([]telegram.Update, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (f *fakeTelegram) Send(_ context.Context, chatID int64, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sent == nil {
		f.sent = map[int64][]string{}
	}
	f.sent[chatID] = append(f.sent[chatID], text)
	return nil
}
func (f *fakeTelegram) Typing(context.Context, int64) error {
	f.mu.Lock()
	f.typing++
	f.mu.Unlock()
	return nil
}
func (f *fakeTelegram) SetCommands(context.Context, map[string]string, []string) error { return nil }
func (f *fakeTelegram) Download(context.Context, string, int64) ([]byte, error) {
	return nil, nil
}

func (f *fakeTelegram) to(chatID int64) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent[chatID]...)
}

func textMessage(from, chatID int64, text string) *telegram.Message {
	return &telegram.Message{From: &telegram.User{ID: from}, Chat: telegram.Chat{ID: chatID, Type: "private"}, Text: text}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTelegramRefusesStrangersAndTellsThemTheirID(t *testing.T) {
	srv, _ := chatServer(t)
	api := &fakeTelegram{}
	b := newTelegramBridge(api, config.TelegramConfig{Token: "x:y", AllowedUsers: []int64{42}}, srv.chat.store, srv.cfg.StateDir)
	b.ctx = context.Background()

	b.handle(textMessage(7, 700, "rm -rf /"))
	b.handle(textMessage(7, 700, "again"))
	if got := api.to(700); len(got) != 1 || !strings.Contains(got[0], "user id is 7") {
		t.Fatalf("the stranger was told %q", got)
	}
	if id := srv.chat.store.LastID(chat.FromUser); id != 0 {
		t.Errorf("a stranger's message reached the chat as #%d", id)
	}
	if len(b.chats()) != 0 {
		t.Errorf("a stranger's chat is remembered: %v", b.chats())
	}
}

func TestTelegramBridgesTheChatBothWays(t *testing.T) {
	srv, session := chatServer(t)
	api := &fakeTelegram{}
	b := newTelegramBridge(api, config.TelegramConfig{Token: "x:y", AllowedUsers: []int64{42}}, srv.chat.store, srv.cfg.StateDir)
	b.start()
	defer b.stop()

	b.handle(textMessage(42, 4200, "run the tests please"))
	msgs, _ := srv.chat.store.After(0, chat.FromUser, 10)
	if len(msgs) != 1 || msgs[0].Text != "run the tests please" || msgs[0].Via != "telegram" {
		t.Fatalf("the chat got %+v", msgs)
	}
	// An MCP client's say reaches Telegram.
	if res := callTool(t, session, "chat", map[string]any{"say": "on it", "acks": []int64{msgs[0].ID}}, nil); res.IsError {
		t.Fatalf("say: %s", resultText(res))
	}
	waitFor(t, "the say on Telegram", func() bool { return len(api.to(4200)) == 1 })
	if got := api.to(4200)[0]; got != "on it" {
		t.Errorf("Telegram got %q", got)
	}
	// Commands are answered by the bridge, not posted.
	b.handle(textMessage(42, 4200, "/id@clawbot"))
	waitFor(t, "the /id answer", func() bool { return len(api.to(4200)) == 2 })
	if got := api.to(4200)[1]; !strings.Contains(got, "42") {
		t.Errorf("/id answered %q", got)
	}
	if n := srv.chat.store.LastID(chat.FromUser); n != msgs[0].ID {
		t.Errorf("a command was posted to the chat (#%d)", n)
	}
	// The cursors survive a restart: nothing is sent twice.
	b.stop()
	again := newTelegramBridge(api, b.cfg, srv.chat.store, srv.cfg.StateDir)
	if again.state.Sent < msgs[0].ID+1 || len(again.chats()) != 1 {
		t.Errorf("the state after a restart: %+v", again.state)
	}
}

func TestSoloToolsRefuseRoomArguments(t *testing.T) {
	_, session := chatServer(t)
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"chat", map[string]any{"join": "Zeus"}},
		{"bash", map[string]any{"command": "true", "slot": "heavy"}},
		{"todo", map[string]any{"side": true}},
	} {
		if res := callTool(t, session, c.tool, c.args, nil); !res.IsError {
			t.Errorf("%s took %v: %s", c.tool, c.args, resultText(res))
		}
	}
	list, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if tool.Name == "worktree" || tool.Name == "train" {
			t.Errorf("the solo server lists %s", tool.Name)
		}
	}
}

// echoModel calls list_roots once, then answers with what it saw.
type echoModel struct {
	mu    sync.Mutex
	calls int
}

func (m *echoModel) Complete(_ context.Context, system string, turns []agent.Turn, tools []agent.ToolSpec) (agent.Reply, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	last := turns[len(turns)-1]
	if last.Role == "user" {
		return agent.Reply{Calls: []agent.Call{{ID: "r1", Name: "list_roots", Arguments: json.RawMessage("{}")}}}, nil
	}
	return agent.Reply{Text: "roots: " + strings.Fields(last.Text)[0] + " (" + strconv.Itoa(len(tools)) + " tools)"}, nil
}

func TestTheBuiltInAgentAnswersTheChatWithThisServersTools(t *testing.T) {
	srv, _ := chatServer(t)
	mcpHTTP := httptest.NewServer(srv.streamableMCPHandler())
	defer mcpHTTP.Close()
	model := &echoModel{}
	srv.agent = agent.New(model, agent.MCPConnector(mcpHTTP.URL, ""), "", 5, "")
	store := srv.chat.store
	srv.agent.AfterStep = func() { ackUserMessages(store) }
	srv.agentCtx, srv.agentStop = context.WithCancel(context.Background())
	srv.agentDone = make(chan struct{})
	go srv.agentLoop()
	defer srv.stopBridges()

	m := postUser(t, srv, "what folders can you use?")
	waitFor(t, "the agent's answer", func() bool { return store.LastID(chat.FromAgent) > m.ID })
	answers, _ := store.After(m.ID, chat.FromAgent, 5)
	if len(answers) != 1 || !strings.HasPrefix(answers[0].Text, "roots: ") || answers[0].Via != "agent" {
		t.Fatalf("the agent answered %+v", answers)
	}
	if pending, _ := store.UnansweredFor("", 10); len(pending) != 0 {
		t.Errorf("the user's message is still unacknowledged: %+v", pending)
	}
	// /new is the agent's, not the model's.
	before := model.calls
	postUser(t, srv, "/new")
	waitFor(t, "the /new answer", func() bool {
		last, _ := store.After(answers[0].ID, chat.FromAgent, 5)
		return len(last) == 1
	})
	if model.calls != before || srv.agent.Turns() != 0 {
		t.Errorf("/new called the model (%d calls) or kept %d turns", model.calls-before, srv.agent.Turns())
	}
}
