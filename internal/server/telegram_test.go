package server

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"regexp"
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
	mu        sync.Mutex
	sent      map[int64][]string
	typing    int
	reactions []string
	cleared   int // ClearCommands calls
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
func (f *fakeTelegram) React(_ context.Context, chatID, messageID int64, emoji string) error {
	f.mu.Lock()
	f.reactions = append(f.reactions, strconv.FormatInt(chatID, 10)+"/"+strconv.FormatInt(messageID, 10)+" "+emoji)
	f.mu.Unlock()
	return nil
}
func (f *fakeTelegram) ClearCommands(context.Context) error {
	f.mu.Lock()
	f.cleared++
	f.mu.Unlock()
	return nil
}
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

func TestTelegramStartClearsTheCommandMenu(t *testing.T) {
	srv, _ := chatServer(t)
	api := &fakeTelegram{}
	b := newTelegramBridge(api, config.TelegramConfig{Token: "x:y", AllowedUsers: []int64{42}}, srv.chat.store, srv.cfg.StateDir)
	b.start()
	defer b.stop()
	api.mu.Lock()
	cleared := api.cleared
	api.mu.Unlock()
	if cleared != 1 {
		t.Fatalf("start cleared the command menu %d times, want 1", cleared)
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

func TestTelegramKeepsRepliesMediaAndAcksWhatItDelivered(t *testing.T) {
	srv, _ := chatServer(t)
	api := &fakeTelegram{}
	b := newTelegramBridge(api, config.TelegramConfig{Token: "x:y", AllowedUsers: []int64{42}}, srv.chat.store, srv.cfg.StateDir)
	b.ctx = context.Background()

	reply := textMessage(42, 4200, "make it blue")
	reply.MessageID = 9
	reply.ReplyTo = &telegram.Message{MessageID: 8, From: &telegram.User{ID: 1, IsBot: true}, Text: "Here is  the\nlogo"}
	voice := &telegram.Message{MessageID: 10, From: &telegram.User{ID: 42}, Chat: telegram.Chat{ID: 4200}, Voice: &telegram.Media{FileID: "v", Duration: 7}}
	sticker := &telegram.Message{MessageID: 11, From: &telegram.User{ID: 42}, Chat: telegram.Chat{ID: 4200}, Sticker: &telegram.Media{Emoji: "🔥"}}
	for _, m := range []*telegram.Message{reply, voice, sticker} {
		b.handle(m)
	}

	msgs, _ := srv.chat.store.After(0, chat.FromUser, 10)
	want := []string{
		"(replying to your message \"Here is the logo\")\nmake it blue",
		"[The user sent a voice note (7s); voice notes are not taken over Telegram: ask them to type it.]",
		"[The user sent a sticker 🔥]",
	}
	if len(msgs) != len(want) {
		t.Fatalf("the chat got %d messages: %+v", len(msgs), msgs)
	}
	for i, w := range want {
		if msgs[i].Text != w {
			t.Errorf("message %d = %q, want %q", i, msgs[i].Text, w)
		}
	}
	api.mu.Lock()
	reactions := strings.Join(api.reactions, ",")
	api.mu.Unlock()
	if reactions != "4200/9 👀,4200/10 👀,4200/11 👀" {
		t.Errorf("reactions = %q", reactions)
	}
}

func TestReplyContext(t *testing.T) {
	long := strings.Repeat("a", 400)
	for _, c := range []struct {
		name string
		m    *telegram.Message
		want string
	}{
		{"not a reply", &telegram.Message{Text: "hi"}, ""},
		{"to the user's own photo", &telegram.Message{ReplyTo: &telegram.Message{From: &telegram.User{ID: 42}, Photo: []telegram.PhotoSize{{FileID: "p"}}}}, "(replying to their message a file)"},
		{"to an empty message", &telegram.Message{ReplyTo: &telegram.Message{}}, "(replying to their message a message)"},
		{"long text is cut", &telegram.Message{ReplyTo: &telegram.Message{Caption: long}}, "(replying to their message \"" + strings.Repeat("a", 299) + "…\")"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := replyContext(c.m); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestMemoryToolSavesListsUpdatesAndForgets(t *testing.T) {
	_, session := chatServer(t)
	list := callTool(t, session, "memory", map[string]any{}, nil)
	if res := resultText(list); !strings.Contains(res, "m_telegram_loop") || !strings.Contains(res, "chat {wait: 60}") {
		t.Fatalf("a fresh memory lists %q", res)
	}
	saved := resultText(callTool(t, session, "memory", map[string]any{"save": "User likes dark themes", "tags": []string{"prefs"}}, nil))
	id := regexp.MustCompile(`m_[0-9a-f]+`).FindString(saved)
	if !strings.HasPrefix(saved, "Saved ") || id == "" {
		t.Fatalf("save answered %q", saved)
	}
	if res := resultText(callTool(t, session, "memory", map[string]any{"query": "dark", "tag": "prefs"}, nil)); !strings.Contains(res, id) {
		t.Fatalf("query answered %q", res)
	}
	if res := resultText(callTool(t, session, "memory", map[string]any{"id": id, "save": "User likes dark themes, no purple", "pinned": true}, nil)); !strings.HasPrefix(res, "Updated "+id+" (pinned).") {
		t.Fatalf("update answered %q", res)
	}
	if res := callTool(t, session, "memory", map[string]any{"save": "x", "forget": id}, nil); !res.IsError {
		t.Fatal("save and forget in one call was accepted")
	}
	if res := resultText(callTool(t, session, "memory", map[string]any{"forget": id}, nil)); !strings.HasPrefix(res, "Forgot "+id+".") {
		t.Fatalf("forget answered %q", res)
	}
	if res := callTool(t, session, "memory", map[string]any{"forget": id}, nil); !res.IsError {
		t.Fatal("forgetting twice succeeded")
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

func TestTelegramPassesOnTheUsersReactionsAndEdits(t *testing.T) {
	srv, _ := chatServer(t)
	api := &fakeTelegram{}
	b := newTelegramBridge(api, config.TelegramConfig{Token: "x:y", AllowedUsers: []int64{42}}, srv.chat.store, srv.cfg.StateDir)
	b.ctx = context.Background()

	thumbs := []telegram.Reaction{{Type: "emoji", Emoji: "👍"}}
	b.handleReaction(&telegram.ReactionUpdated{Chat: telegram.Chat{ID: 4200}, MessageID: 8, User: &telegram.User{ID: 42}, NewReaction: thumbs})
	b.handleReaction(&telegram.ReactionUpdated{Chat: telegram.Chat{ID: 4200}, MessageID: 8, User: &telegram.User{ID: 42}, OldReaction: thumbs})
	b.handleReaction(&telegram.ReactionUpdated{Chat: telegram.Chat{ID: 700}, MessageID: 8, User: &telegram.User{ID: 7}, NewReaction: thumbs})
	edit := textMessage(42, 4200, "/status")
	b.handleEdit(edit)

	msgs, _ := srv.chat.store.After(0, chat.FromUser, 10)
	want := []string{
		"[reacted 👍 to Telegram message 8]",
		"[removed their 👍 reaction from Telegram message 8]",
		"(edited a message, it now says) /status",
	}
	if len(msgs) != len(want) {
		t.Fatalf("the chat got %d messages: %+v", len(msgs), msgs)
	}
	for i, w := range want {
		if msgs[i].Text != w {
			t.Errorf("message %d = %q, want %q", i, msgs[i].Text, w)
		}
	}
	if len(api.to(4200)) != 0 || len(api.to(700)) != 0 {
		t.Errorf("the bridge answered: %v %v", api.to(4200), api.to(700))
	}
	if got := telegram.Emojis([]telegram.Reaction{{Type: "emoji", Emoji: "🔥"}, {Type: "paid"}}); got != "🔥⭐" {
		t.Errorf("Emojis = %q", got)
	}
}
