package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"
	"mcp_coder/internal/agent"
	"mcp_coder/internal/chat"
	"mcp_coder/internal/config"
	"mcp_coder/internal/redact"
	"mcp_coder/internal/telegram"
)

// The Telegram bridge makes the chat reachable from a phone: what an allowed
// Telegram user writes to the bot is posted to the chat as the user's
// message, and what the agent says in the chat is sent back to them. The
// agent is whoever answers the chat: an MCP client calling chat {say}, or the
// built-in agent (agent.go), which turns this one MCP server into an
// OpenClaw-style assistant.

// telegramStateFile, in the state folder, keeps the bridge's cursors.
const telegramStateFile = "telegram.json"

// telegramPoll is how long one getUpdates waits for a message.
const telegramPoll = 50 * time.Second

type bridgeState struct {
	// Offset is the next update to ask Telegram for.
	Offset int64 `json:"offset"`
	// Chats are the chats an allowed user wrote from: where answers go.
	Chats []int64 `json:"chats"`
	// Sent is the last chat message forwarded to Telegram.
	Sent int64 `json:"sent"`
}

// telegramAPI is what the bridge needs of the Bot API (a test fakes it).
type telegramAPI interface {
	Me(ctx context.Context) (telegram.User, error)
	Updates(ctx context.Context, offset int64, wait time.Duration) ([]telegram.Update, error)
	Send(ctx context.Context, chatID int64, text string) error
	Typing(ctx context.Context, chatID int64) error
	React(ctx context.Context, chatID, messageID int64, emoji string) error
	SetCommands(ctx context.Context, commands map[string]string, order []string) error
	Download(ctx context.Context, fileID string, limit int64) ([]byte, error)
}

type telegramBridge struct {
	api   telegramAPI
	cfg   config.TelegramConfig
	store *chat.Store
	path  string
	// agent is the built-in agent, nil when an MCP client answers.
	agent *agent.Agent
	// status is a line for /status.
	status func() string

	mu       sync.Mutex
	state    bridgeState
	refused  map[int64]time.Time
	username string

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func newTelegramBridge(api telegramAPI, cfg config.TelegramConfig, store *chat.Store, stateDir string) *telegramBridge {
	b := &telegramBridge{api: api, cfg: cfg, store: store, refused: map[int64]time.Time{}}
	if stateDir != "" {
		b.path = filepath.Join(stateDir, telegramStateFile)
	}
	b.load()
	return b
}

func (b *telegramBridge) load() {
	ok := false
	if b.path != "" {
		if data, err := os.ReadFile(b.path); err == nil && json.Unmarshal(data, &b.state) == nil {
			ok = true
		}
	}
	if !ok {
		// A first start forwards nothing the chat said before it.
		b.state.Sent = b.store.LastID("")
	}
}

func (b *telegramBridge) saveLocked() {
	if b.path == "" {
		return
	}
	data, err := json.Marshal(b.state)
	if err != nil {
		return
	}
	tmp := b.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err == nil {
		_ = os.Rename(tmp, b.path)
	}
}

// start runs the poll, the forwarder and the typing indicator.
func (b *telegramBridge) start() {
	b.ctx, b.cancel = context.WithCancel(context.Background())
	if me, err := b.api.Me(b.ctx); err != nil {
		console().Warn("Telegram: the bot token does not work: %v", err)
		log.Warn().Err(err).Msg("telegram_token_refused")
	} else {
		b.username = me.Username
		_ = b.api.SetCommands(b.ctx, telegramCommands, telegramCommandOrder)
	}
	b.wg.Add(3)
	go func() { defer b.wg.Done(); b.pollLoop() }()
	go func() { defer b.wg.Done(); b.forwardLoop() }()
	go func() { defer b.wg.Done(); b.typingLoop() }()
}

func (b *telegramBridge) stop() {
	if b.cancel != nil {
		b.cancel()
		b.wg.Wait()
	}
}

var telegramCommands = map[string]string{
	"new":    "Start a new conversation",
	"stop":   "Stop what the agent is doing",
	"status": "Server and agent status",
	"id":     "Your Telegram user id",
	"help":   "What this bot does",
}

var telegramCommandOrder = []string{"new", "stop", "status", "id", "help"}

func (b *telegramBridge) pollLoop() {
	backoff := time.Second
	for b.ctx.Err() == nil {
		b.mu.Lock()
		offset := b.state.Offset
		b.mu.Unlock()
		updates, err := b.api.Updates(b.ctx, offset, telegramPoll)
		if err != nil {
			if b.ctx.Err() != nil {
				return
			}
			wait := backoff
			var apiErr *telegram.APIError
			if errors.As(err, &apiErr) && apiErr.RetryAfter > 0 {
				wait = time.Duration(apiErr.RetryAfter) * time.Second
			}
			log.Warn().Err(err).Dur("retry_in", wait).Msg("telegram_poll_failed")
			if !sleepCtx(b.ctx, wait) {
				return
			}
			backoff = min(backoff*2, time.Minute)
			continue
		}
		backoff = time.Second
		for _, u := range updates {
			switch {
			case u.Message != nil:
				b.handle(u.Message)
			case u.EditedMessage != nil:
				b.handleEdit(u.EditedMessage)
			case u.MessageReaction != nil:
				b.handleReaction(u.MessageReaction)
			}
			b.mu.Lock()
			b.state.Offset = u.UpdateID + 1
			b.saveLocked()
			b.mu.Unlock()
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// handle takes one incoming message.
func (b *telegramBridge) handle(m *telegram.Message) {
	if m.From == nil || m.From.IsBot {
		return
	}
	if !b.cfg.Allowed(m.From.ID) {
		b.refuse(m)
		return
	}
	b.remember(m.Chat.ID)

	text := strings.TrimSpace(m.Text)
	if text == "" {
		text = strings.TrimSpace(m.Caption)
	}
	if cmd, ok := b.command(text); ok {
		b.reply(m.Chat.ID, b.runCommand(cmd, m))
		return
	}

	var images []string
	if len(m.Photo) > 0 {
		biggest := m.Photo[len(m.Photo)-1]
		if name, err := b.saveImage(biggest.FileID); err != nil {
			b.reply(m.Chat.ID, "The photo was not taken: "+err.Error())
		} else {
			images = append(images, name)
		}
	} else if m.Document != nil {
		if strings.HasPrefix(m.Document.MimeType, "image/") {
			if name, err := b.saveImage(m.Document.FileID); err != nil {
				b.reply(m.Chat.ID, "The image was not taken: "+err.Error())
			} else {
				images = append(images, name)
			}
		} else {
			note := fmt.Sprintf("[The user sent a file over Telegram, %q (%d bytes); files other than images are not taken over Telegram.]", m.Document.FileName, m.Document.FileSize)
			text = strings.TrimSpace(text + "\n" + note)
		}
	} else if note := mediaNote(m); note != "" {
		text = strings.TrimSpace(text + "\n" + note)
	}
	if text == "" && len(images) == 0 {
		return
	}
	if ctx := replyContext(m); ctx != "" {
		text = ctx + "\n" + text
	}
	var err error
	if len(images) > 0 {
		_, err = b.store.PostImages(chat.FromUser, text, "telegram", "", "", images)
	} else {
		_, err = b.store.Post(chat.FromUser, text, "telegram", "")
	}
	if err != nil {
		b.reply(m.Chat.ID, "Not delivered: "+err.Error())
		return
	}
	// 👀: it reached the chat. A refused reaction (an old client, a chat
	// without them) changes nothing.
	if err := b.api.React(b.ctx, m.Chat.ID, m.MessageID, "👀"); err != nil {
		log.Debug().Err(err).Msg("telegram_react_failed")
	}
}

// handleEdit passes an edited message on as an edit; commands are not run again.
func (b *telegramBridge) handleEdit(m *telegram.Message) {
	if m.From == nil || m.From.IsBot || !b.cfg.Allowed(m.From.ID) {
		return
	}
	text := strings.TrimSpace(m.Text)
	if text == "" {
		text = strings.TrimSpace(m.Caption)
	}
	if text == "" {
		return
	}
	if ctx := replyContext(m); ctx != "" {
		text = ctx + "\n" + text
	}
	b.remember(m.Chat.ID)
	if _, err := b.store.Post(chat.FromUser, "(edited a message, it now says) "+text, "telegram", ""); err != nil {
		log.Debug().Err(err).Msg("telegram_edit_not_posted")
	}
}

// handleReaction tells the agent about a reaction the user put on (or took
// off) a message: a 👍 on an answer is feedback too.
func (b *telegramBridge) handleReaction(r *telegram.ReactionUpdated) {
	if r.User == nil || r.User.IsBot || !b.cfg.Allowed(r.User.ID) {
		return
	}
	var text string
	if added := telegram.Emojis(r.NewReaction); added != "" {
		text = fmt.Sprintf("[reacted %s to Telegram message %d]", added, r.MessageID)
	} else if removed := telegram.Emojis(r.OldReaction); removed != "" {
		text = fmt.Sprintf("[removed their %s reaction from Telegram message %d]", removed, r.MessageID)
	} else {
		return
	}
	b.remember(r.Chat.ID)
	if _, err := b.store.Post(chat.FromUser, text, "telegram", ""); err != nil {
		log.Debug().Err(err).Msg("telegram_reaction_not_posted")
	}
}

// mediaNote says what a voice note, audio, video, round video, GIF or
// sticker was, so it is not dropped without a word: only images are taken
// over Telegram.
func mediaNote(m *telegram.Message) string {
	switch {
	case m.Voice != nil:
		return fmt.Sprintf("[The user sent a voice note (%ds); voice notes are not taken over Telegram: ask them to type it.]", m.Voice.Duration)
	case m.VideoNote != nil:
		return fmt.Sprintf("[The user sent a round video (%ds); videos are not taken over Telegram.]", m.VideoNote.Duration)
	case m.Video != nil:
		return fmt.Sprintf("[The user sent a video (%ds, %d bytes); videos are not taken over Telegram.]", m.Video.Duration, m.Video.FileSize)
	case m.Audio != nil:
		return fmt.Sprintf("[The user sent an audio file %q (%ds); audio is not taken over Telegram.]", m.Audio.FileName, m.Audio.Duration)
	case m.Animation != nil:
		return "[The user sent a GIF.]"
	case m.Sticker != nil:
		return strings.TrimSpace("[The user sent a sticker " + m.Sticker.Emoji + "]")
	}
	return ""
}

// replyContext quotes the message m answers, so "do this to that" keeps its
// "that": "" when m is not a reply.
func replyContext(m *telegram.Message) string {
	r := m.ReplyTo
	if r == nil {
		return ""
	}
	said := strings.Join(strings.Fields(r.Text+" "+r.Caption), " ")
	what := "a message"
	switch {
	case said != "":
		if runes := []rune(said); len(runes) > 300 {
			said = string(runes[:299]) + "…"
		}
		what = strconv.Quote(said)
	case len(r.Photo) > 0 || r.Document != nil:
		what = "a file"
	}
	whose := "their"
	if r.From != nil && r.From.IsBot {
		whose = "your"
	}
	return "(replying to " + whose + " message " + what + ")"
}

func (b *telegramBridge) saveImage(fileID string) (string, error) {
	data, err := b.api.Download(b.ctx, fileID, chat.MaxImage)
	if err != nil {
		return "", err
	}
	img, err := b.store.SaveImage(data)
	if err != nil {
		return "", err
	}
	return img.Name, nil
}

// refuse answers a stranger with their id, at most once an hour.
func (b *telegramBridge) refuse(m *telegram.Message) {
	b.mu.Lock()
	last, seen := b.refused[m.From.ID]
	if seen && time.Since(last) < time.Hour {
		b.mu.Unlock()
		return
	}
	b.refused[m.From.ID] = time.Now()
	b.mu.Unlock()
	log.Warn().Int64("user", m.From.ID).Str("username", m.From.Username).Msg("telegram_user_refused")
	console().Warn("Telegram: refused user %d (@%s); allow them with: mcp-coder config set telegram.allowedUsers %d", m.From.ID, m.From.Username, m.From.ID)
	b.reply(m.Chat.ID, fmt.Sprintf("This bot is private. Your Telegram user id is %d.\n\nIf this is your bot, allow yourself on the server:\nmcp-coder config set telegram.allowedUsers %d\nthen restart mcp-coder.", m.From.ID, m.From.ID))
}

func (b *telegramBridge) remember(chatID int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, id := range b.state.Chats {
		if id == chatID {
			return
		}
	}
	b.state.Chats = append(b.state.Chats, chatID)
	b.saveLocked()
}

func (b *telegramBridge) chats() []int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]int64(nil), b.state.Chats...)
}

// command reads "/name" or "/name@bot" at the start of text.
func (b *telegramBridge) command(text string) (string, bool) {
	if !strings.HasPrefix(text, "/") {
		return "", false
	}
	word := strings.Fields(text)[0][1:]
	if at := strings.IndexByte(word, '@'); at >= 0 {
		if b.username != "" && !strings.EqualFold(word[at+1:], b.username) {
			return "", false
		}
		word = word[:at]
	}
	word = strings.ToLower(word)
	if _, ok := telegramCommands[word]; ok || word == "start" {
		return word, true
	}
	return "", false
}

func (b *telegramBridge) runCommand(cmd string, m *telegram.Message) string {
	switch cmd {
	case "id":
		return fmt.Sprintf("Your Telegram user id is %d; this chat is %d.", m.From.ID, m.Chat.ID)
	case "new":
		if b.agent == nil {
			return "No built-in agent runs here: the MCP client that answers keeps its own context."
		}
		b.agent.Stop()
		b.agent.Reset()
		return "New conversation: the agent forgot the earlier one."
	case "stop":
		if b.agent == nil {
			if _, err := b.store.Post(chat.FromUser, "Stop what you are doing.", "telegram", ""); err != nil {
				return "Not delivered: " + err.Error()
			}
			return "Asked the agent to stop."
		}
		if b.agent.Stop() {
			return "Stopping."
		}
		return "Nothing is running."
	case "status":
		if b.status != nil {
			return b.status()
		}
		return "Running."
	default: // start, help
		who := "the agent connected to this server's chat"
		if b.agent != nil {
			who = "the built-in agent"
		}
		return "Hi! Messages you send here go to " + who + ", which works on your machine with its files, shell and jobs, and answers here.\n\n" +
			"/new starts a new conversation, /stop stops the work in progress, /status shows the server, /id your user id."
	}
}

func (b *telegramBridge) reply(chatID int64, text string) {
	if err := b.api.Send(b.ctx, chatID, redact.Known(text)); err != nil && b.ctx.Err() == nil {
		log.Warn().Err(err).Msg("telegram_send_failed")
	}
}

// sendAll sends text to every chat the allowed users wrote from.
func (b *telegramBridge) sendAll(text string) {
	for _, id := range b.chats() {
		b.reply(id, text)
	}
}

// forwardLoop sends the agent's chat messages to Telegram.
func (b *telegramBridge) forwardLoop() {
	for {
		changed := b.store.Changed()
		b.forward()
		select {
		case <-b.ctx.Done():
			return
		case <-changed:
		}
		if b.store.Closed() {
			return
		}
	}
}

func (b *telegramBridge) forward() {
	b.mu.Lock()
	sent := b.state.Sent
	b.mu.Unlock()
	for {
		msgs, more := b.store.After(sent, "", 50)
		for _, m := range msgs {
			if m.From == chat.FromAgent && m.Kind == "" && len(b.chats()) > 0 {
				b.sendAll(m.Text)
			}
			sent = m.ID
		}
		b.mu.Lock()
		if sent > b.state.Sent {
			b.state.Sent = sent
			b.saveLocked()
		}
		b.mu.Unlock()
		if !more {
			return
		}
	}
}

// typingLoop shows "typing…" while the built-in agent works.
func (b *telegramBridge) typingLoop() {
	if b.agent == nil {
		return
	}
	tick := time.NewTicker(4 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-b.ctx.Done():
			return
		case <-tick.C:
			if b.agent.Busy() {
				for _, id := range b.chats() {
					_ = b.api.Typing(b.ctx, id)
				}
			}
		}
	}
}

// startBridges starts the built-in agent and the Telegram bridge that the
// config asks for. Start calls it once the chat is open.
func (s *Server) startBridges() {
	if s.chat == nil {
		if s.cfg.Telegram.Enabled() || s.cfg.Agent.Enabled {
			console().Warn("Telegram and the built-in agent need the chat, which is unavailable (see the log).")
		}
		return
	}
	store := s.chat.store
	if s.cfg.Agent.Enabled {
		s.agent = s.newAgent()
	}
	if s.cfg.Telegram.Enabled() {
		b := newTelegramBridge(telegram.New(s.cfg.Telegram.Token, os.Getenv("MCP_CODER_TELEGRAM_API")), s.cfg.Telegram, store, s.cfg.StateDir)
		b.agent = s.agent
		b.status = s.bridgeStatus
		if len(s.cfg.Telegram.AllowedUsers) == 0 {
			console().Warn("Telegram: no allowed users yet; message the bot and it tells you your id, then: mcp-coder config set telegram.allowedUsers <id>")
		}
		s.telegram = b
		if s.agent != nil && s.cfg.Telegram.ToolLines() {
			s.agent.OnTool = func(name string, args json.RawMessage) {
				if name == "chat" {
					return // its say reaches Telegram on its own
				}
				b.sendAll("🔧 " + agent.Summary(name, args))
			}
		}
		b.start()
	}
	if s.agent != nil {
		s.agentCtx, s.agentStop = context.WithCancel(context.Background())
		s.agentDone = make(chan struct{})
		go s.agentLoop()
	}
}

// stopBridges stops what startBridges started; safe to call twice.
func (s *Server) stopBridges() {
	if s.agentStop != nil {
		s.agentStop()
		if s.agent != nil {
			s.agent.Stop()
		}
		<-s.agentDone
		s.agentStop = nil
	}
	if s.telegram != nil {
		s.telegram.stop()
		s.telegram = nil
	}
}

// agentMCPURL is the one MCP server the built-in agent uses, and its token.
func (s *Server) agentMCPURL() (string, string) {
	if u := strings.TrimSpace(s.cfg.Agent.MCPURL); u != "" {
		return u, s.cfg.Agent.MCPToken
	}
	return s.localBase() + "/mcp", s.cfg.AuthToken
}

func (s *Server) newAgent() *agent.Agent {
	a := s.cfg.Agent
	url, token := s.agentMCPURL()
	model := agent.NewModel(a.ProviderName(), a.BaseURL, a.APIKey, a.ModelName())
	path := ""
	if s.cfg.StateDir != "" {
		path = filepath.Join(s.cfg.StateDir, "agent-session.json")
	}
	ag := agent.New(model, agent.MCPConnector(url, token), a.Prompt, a.Steps(), path)
	store := s.chat.store
	ag.AfterStep = func() { ackUserMessages(store) }
	mem := s.memoryStore()
	ag.Memories = func() string { return mem.Brief(20) }
	if a.APIKey == "" && a.BaseURL == "" {
		console().Warn("Agent: no API key is set (agent.apiKey or MCP_CODER_AGENT_API_KEY); calls to %s will fail", a.ProviderName())
	}
	return ag
}

// ackUserMessages acknowledges the user messages delivered to the anonymous
// agent: the built-in agent read them on its tool answers.
func ackUserMessages(store *chat.Store) {
	pending, _ := store.UnansweredFor("", 50)
	var ids []int64
	for _, m := range pending {
		if m.From == chat.FromUser {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) > 0 {
		_, _ = store.AckFor("", ids, 0)
	}
}

// agentLoop answers the user's messages with the built-in agent, one batch
// at a time: messages that arrive while it works ride on its tool answers,
// as they would for any MCP client, and later ones start the next answer.
func (s *Server) agentLoop() {
	defer close(s.agentDone)
	store := s.chat.store
	for {
		changed := store.Changed()
		for s.agentCtx.Err() == nil && s.agentTurn(store) {
		}
		select {
		case <-s.agentCtx.Done():
			return
		case <-changed:
		}
		if store.Closed() {
			return
		}
	}
}

// agentTurn answers the messages waiting, if any, and reports whether it
// found some.
func (s *Server) agentTurn(store *chat.Store) bool {
	msgs, _, _ := store.TakeFor("", store.MarksFor("").Delivered, 50)
	var parts []string
	var ids []int64
	for _, m := range msgs {
		if m.From != chat.FromUser {
			continue
		}
		ids = append(ids, m.ID)
		if m.Kind != "" {
			continue // a TODO change: the todo tool shows it
		}
		text := m.Text
		if n := len(m.Images); n > 0 {
			text = strings.TrimSpace(text + fmt.Sprintf("\n[%d image(s) attached to message #%d: chat {image: %d} shows them.]", n, m.ID, m.ID))
		}
		parts = append(parts, text)
	}
	if len(ids) > 0 {
		_, _ = store.AckFor("", ids, 0)
	}
	if len(parts) == 0 {
		return len(msgs) > 0
	}
	text := strings.Join(parts, "\n\n")
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "/new":
		s.agent.Reset()
		_, _ = store.Post(chat.FromAgent, "New conversation: I forgot the earlier one.", "agent", "")
		return true
	case "/stop":
		_, _ = store.Post(chat.FromAgent, "Nothing is running.", "agent", "")
		return true
	}
	answer, err := s.agent.Answer(s.agentCtx, text)
	switch {
	case errors.Is(err, agent.ErrStopped):
		if s.agentCtx.Err() == nil {
			_, _ = store.Post(chat.FromAgent, "Stopped.", "agent", "")
		}
	case err != nil:
		log.Warn().Err(err).Msg("agent_answer_failed")
		_, _ = store.Post(chat.FromAgent, "⚠️ "+redact.Known(err.Error()), "agent", "")
	default:
		if _, perr := store.Post(chat.FromAgent, clipMessage(answer), "agent", ""); perr != nil {
			log.Warn().Err(perr).Msg("agent_post_failed")
		}
	}
	return true
}

// clipMessage keeps an answer within the chat's limit.
func clipMessage(text string) string {
	if len(text) <= chat.MaxText {
		return text
	}
	cut := chat.MaxText - 64
	for cut > 0 && (text[cut]&0xC0) == 0x80 {
		cut--
	}
	return text[:cut] + "\n\n[cut: " + strconv.Itoa(len(text)-cut) + " more bytes]"
}

// bridgeStatus is the /status answer.
func (s *Server) bridgeStatus() string {
	lines := []string{"mcp-coder " + s.serverStatus(0).Version + ", up " + time.Since(s.startedAt).Round(time.Second).String()}
	if url := s.publicURL(); url != "" {
		lines = append(lines, "MCP: "+url+"/mcp")
	}
	if s.agent != nil {
		state := "idle"
		if s.agent.Busy() {
			state = "working"
		}
		lines = append(lines, fmt.Sprintf("Agent: %s (%s %s), %d turns kept", state, s.cfg.Agent.ProviderName(), s.cfg.Agent.ModelName(), s.agent.Turns()))
	} else {
		lines = append(lines, "Agent: an MCP client answers the chat")
	}
	lines = append(lines, "Roots: "+strings.Join(s.cfg.AllowedRoots, ", "))
	return strings.Join(lines, "\n")
}

// telegramSummary is the startup screen's Telegram row.
func (s *Server) telegramSummary() string {
	t := s.cfg.Telegram
	switch {
	case !t.Enabled():
		return "off; mcp-coder config set telegram.token <token from @BotFather> turns it on"
	case len(t.AllowedUsers) == 0:
		return "on, but nobody is allowed yet: message the bot, then mcp-coder config set telegram.allowedUsers <your id>"
	}
	name := "the bot"
	if s.telegram != nil && s.telegram.username != "" {
		name = "@" + s.telegram.username
	}
	return fmt.Sprintf("%s answers %d allowed user(s)", name, len(t.AllowedUsers))
}

// agentSummary is the startup screen's Agent row.
func (s *Server) agentSummary() string {
	a := s.cfg.Agent
	if !a.Enabled {
		return "off: an MCP client answers the chat; mcp-coder config set agent.enabled true runs the built-in one"
	}
	url, _ := s.agentMCPURL()
	return fmt.Sprintf("built-in, %s %s, tools from %s", a.ProviderName(), a.ModelName(), url)
}
