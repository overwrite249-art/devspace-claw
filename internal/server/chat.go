package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp_coder/internal/chat"
	"mcp_coder/internal/tools"
	"mcp_coder/internal/workspace"
)

// This file is the agent's side of the chat: the chat tool, the hook that
// hands every waiting user message to the next tool reply, and the record of
// what the agent is doing that the chat page shows.

const (
	// chatMetaKey carries the delivery handshake in _meta, for clients that
	// keep their own inbox. Everyone else gets messages as text.
	chatMetaKey = "mcp-coder/chat"
	// maxChatDelivery bounds the messages one reply carries.
	maxChatDelivery = 10
	// maxChatWait bounds the chat tool's wait. It stays well inside the 100
	// second answer budget of the tunnel in front of this server.
	maxChatWait = 60
	// maxChatHistory bounds one history answer.
	maxChatHistory = 50
	// notifierGrace is how long after its last call a watcher still counts as
	// listening.
	notifierGrace = 90 * time.Second
	// deliveryBudget is how long a call may run and still carry messages. The
	// tunnel in front of this server gives up on an answer after 100 seconds,
	// and a message riding on an answer nobody receives would be lost; it
	// waits for the next call instead.
	deliveryBudget = 85 * time.Second
)

// chatHub ties the store to the activity record. A nil hub means chat is off.
type chatHub struct {
	store *chat.Store
	act   *activity
	// pres is what the lead was last told of who waits (TODO #151).
	pres presence
	// said is each agent's last say, so one repeated within sayAgain is
	// posted once (TODO #196); now is the clock it is timed by (nil:
	// time.Now).
	saidMu sync.Mutex
	said   map[string]lastSay
	now    func() time.Time
	// day watches a stopped day (day.go, TODO #373).
	day dayWatch
	// restart is what agents hear around a server restart (TODO #1221).
	restart restartNews
}

// sayAgain is how soon the same say from the same agent to the same
// addressee is a retry rather than a new message: a client that retried a
// whole batch posted its reply three times (Circe #4527-#4529, TODO #196).
const sayAgain = 10 * time.Second

// lastSay is an agent's last say: its text, to whom, its id and when.
type lastSay struct {
	text, to string
	id       int64
	at       time.Time
}

// postSay posts label's say to to, or, when label said the same to the
// same within sayAgain, returns that message's id and true instead; a
// message no longer in the log (the chat cleared, or taken back) is no
// retry's answer (Apollo on 5a82310).
func (h *chatHub) postSay(label, text, to string) (int64, bool, error) {
	now := time.Now
	if h.now != nil {
		now = h.now
	}
	h.saidMu.Lock()
	defer h.saidMu.Unlock()
	at := now()
	key, addressee := strings.ToLower(label), strings.ToLower(strings.TrimSpace(to))
	if last, ok := h.said[key]; ok && last.text == strings.TrimSpace(text) && last.to == addressee && at.Sub(last.at) < sayAgain {
		if _, kept := h.store.Message(last.id); kept && !slices.Contains(h.store.Retracted(), last.id) {
			return last.id, true, nil
		}
	}
	m, err := h.store.PostTo(chat.FromAgent, text, "mcp", label, to)
	if err != nil {
		return 0, false, err
	}
	if h.said == nil {
		h.said = map[string]lastSay{}
	}
	h.said[key] = lastSay{text: strings.TrimSpace(text), to: addressee, id: m.ID, at: at}
	return m.ID, false, nil
}

// A message that rode on a reply is not known to have been read: a client that
// runs several calls in one script may never look at that answer (the cause of
// messages missed before). So a message shows on every reply, short after the
// first time, until the agent says it read it: ack, or history (ackFor).

func newChatHub(store *chat.Store) *chatHub {
	return &chatHub{store: store, act: newActivity(store), restart: restartNews{started: time.Now(), told: map[string]bool{}}}
}

// chatMetaIn is what a client with its own inbox sends: the log it last saw,
// the newest message it holds, and the newest one it has shown.
type chatMetaIn struct {
	Epoch string `json:"epoch,omitempty"`
	Since *int64 `json:"since,omitempty"`
	Seen  int64  `json:"seen,omitempty"`
	Role  string `json:"role,omitempty"`
}

// chatMetaOut answers it.
type chatMetaOut struct {
	Epoch    string          `json:"epoch"`
	Cursor   int64           `json:"cursor"`
	Messages []chatMetaEntry `json:"messages,omitempty"`
	More     bool            `json:"more,omitempty"`
	// Lost counts messages for the client that went before it had them
	// (more waited than the chat keeps), told once.
	Lost int `json:"lost,omitempty"`
}

type chatMetaEntry struct {
	ID   int64     `json:"id"`
	At   time.Time `json:"at"`
	Text string    `json:"text"`
	// Kind is "todo" for a change the user made to the TODO list.
	Kind string `json:"kind,omitempty"`
	// Images counts the pictures it carries (chat image shows them).
	Images int `json:"images,omitempty"`
}

// chatCall is how one tool call takes part in the chat.
type chatCall struct {
	since  int64
	inBand bool
	role   string
	// shown is the newest unanswered message the tool's own answer printed
	// in full (chat wait does), so the reply does not repeat it.
	shown *int64
	// agent names the calling agent once it joined (agents.go in chat), empty
	// for the anonymous one; a call that joins sets it for its own delivery.
	agent *string
	// badKey is a key the call carried that belongs to nobody, and staleTag
	// a workspaceId whose tag names nobody (identify).
	badKey   bool
	staleTag string
	// byKey is whether the call named its agent by the key (as), not only by
	// the tag on a workspaceId: posting, acknowledging and changing the TODO
	// list take the key.
	byKey bool
}

// keyed reports whether the call may write as its agent: by its key, or as
// the anonymous agent, which has none.
func (c chatCall) keyed() bool {
	return c.who() == "" || c.byKey
}

// who is the calling agent's name, empty for the anonymous one.
func (c chatCall) who() string {
	if c.agent == nil {
		return ""
	}
	return *c.agent
}

type chatCallKey struct{}

func chatCallFrom(ctx context.Context) (chatCall, bool) {
	call, ok := ctx.Value(chatCallKey{}).(chatCall)
	return call, ok
}

// resolve works out who calls and which messages it already has. A named
// agent is known by the key it passes as "as" (chat, todo, open_workspace) or
// by the tag on the workspaceId open_workspace gave it; every other caller is
// the anonymous agent, as before rooms.
func (h *chatHub) resolve(meta mcp.Meta, args json.RawMessage) chatCall {
	switch id := h.identify(args); {
	case id.badKey:
		return chatCall{since: h.store.Marks().Delivered, role: "agent", badKey: true, agent: new(string)}
	case id.staleTag != "":
		return chatCall{since: h.store.Marks().Delivered, role: "agent", staleTag: id.staleTag, agent: new(string)}
	case id.named:
		call := h.namedCall(id.agent)
		call.byKey = id.byKey
		return call
	}
	raw, ok := meta[chatMetaKey]
	if !ok {
		return chatCall{since: h.store.Marks().Delivered, role: "agent", agent: new(string)}
	}
	var in chatMetaIn
	if data, err := json.Marshal(raw); err == nil {
		_ = json.Unmarshal(data, &in)
	}
	call := chatCall{inBand: true, role: strings.TrimSpace(in.Role), agent: new(string)}
	if call.role == "" {
		call.role = "agent"
	}
	if in.Epoch == h.store.Epoch() && in.Since != nil {
		call.since = *in.Since
		if in.Seen > 0 {
			h.store.Mark(chat.MarkSeen, in.Seen)
		}
		return call
	}
	// A client meeting this log for the first time gets what no agent has
	// seen yet, not the whole history.
	call.since = h.store.Marks().Seen
	return call
}

// identity is who a call's arguments name.
type identity struct {
	agent chat.Agent
	// named is whether they name an agent, by its key (byKey) or its tag.
	named, byKey bool
	// badKey is a key nobody has; staleTag a workspaceId whose tag names
	// nobody.
	badKey   bool
	staleTag string
}

// identify names the agent a call's arguments name: by its key (as), or by
// the tag on its workspaceId. A key nobody has is bad, and a tag nobody has
// is stale: from before a restart that changed the tags, or of an agent taken
// out since.
func (h *chatHub) identify(args json.RawMessage) identity {
	if key := stringArgument(args, "as"); key != "" {
		agent, ok := h.store.AgentByKey(key)
		return identity{agent: agent, named: ok, byKey: ok, badKey: !ok}
	}
	id := stringArgument(args, "workspaceId")
	if _, tag := workspace.SplitAgentTag(id); tag != "" {
		if agent, ok := h.store.AgentByTag(tag); ok {
			return identity{agent: agent, named: true}
		}
		return identity{staleTag: id}
	}
	return identity{}
}

// staleTagError is the answer to a call with a stale tag: served as the
// anonymous agent's, it got no messages, and its jobs and locks went under
// another name, without a word.
func staleTagError(id string) error {
	return fmt.Errorf("workspaceId %s is from before the restart, or its agent was taken out: nothing was done. Call open_workspace with your folder and your key (as) for one that names you", id)
}

// namedCall is a call of the agent, from where it left off.
func (h *chatHub) namedCall(agent chat.Agent) chatCall {
	h.store.Touched(agent.Name)
	name := agent.Name
	return chatCall{since: h.store.MarksFor(name).Delivered, role: "agent", agent: &name}
}

// resolveSteps settles who a batch runs as: the agent its own arguments
// name, else the one its steps name. Every step runs as that agent, so a
// batch whose steps name different agents (or another than the batch) is
// refused: one batch is one agent's. A step with a key nobody has makes the
// batch's key bad, as it would its own.
func (h *chatHub) resolveSteps(cc chatCall, raw json.RawMessage) (chatCall, error) {
	if cc.inBand || cc.badKey {
		return cc, nil
	}
	for _, step := range batchStepArguments(raw) {
		id := h.identify(step)
		switch {
		case id.badKey:
			cc.badKey = true
			return cc, nil
		case id.staleTag != "":
			return cc, staleTagError(id.staleTag)
		case !id.named:
		case cc.who() == "":
			cc = h.namedCall(id.agent)
			cc.byKey = id.byKey
		case !strings.EqualFold(id.agent.Name, cc.who()):
			return cc, fmt.Errorf("batch: its steps name %s and %s, and one batch runs as one agent: split it", cc.who(), id.agent.Name)
		default:
			// A step's key stands for the batch it is in.
			cc.byKey = cc.byKey || id.byKey
		}
	}
	return cc, nil
}

// batchStepArguments are the arguments of a batch's steps, as sent (an
// object, or the same encoded as a JSON string by a lenient client).
func batchStepArguments(raw json.RawMessage) []json.RawMessage {
	var batch struct {
		Calls []struct {
			Arguments json.RawMessage `json:"arguments"`
		} `json:"calls"`
	}
	if json.Unmarshal(raw, &batch) != nil {
		var encoded string
		if json.Unmarshal(raw, &encoded) != nil || json.Unmarshal([]byte(encoded), &batch) != nil {
			return nil
		}
	}
	out := make([]json.RawMessage, 0, len(batch.Calls))
	for _, call := range batch.Calls {
		out = append(out, call.Arguments)
	}
	return out
}

// chatMiddleware is the outermost layer: one delivery per top-level call, so a
// batch carries messages once rather than once per step.
func (s *Server) chatMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		hub := s.chat
		if !ok || call.Params == nil || hub == nil {
			return next(ctx, method, req)
		}
		cc := hub.resolve(call.Params.Meta, call.Params.Arguments)
		if call.Params.Name == batchToolName && cc.staleTag == "" {
			// A batch that names nobody runs as the agent its steps name.
			var err error
			if cc, err = hub.resolveSteps(cc, call.Params.Arguments); err != nil {
				result := &mcp.CallToolResult{}
				result.SetError(err)
				return result, nil
			}
		}
		if cc.staleTag != "" {
			result := &mcp.CallToolResult{}
			result.SetError(staleTagError(cc.staleTag))
			return result, nil
		}
		cc.shown = new(int64)
		// A key passed to a tool that takes none named the caller; it is not
		// the tool's to refuse.
		if !takesKey[call.Params.Name] {
			if args, ok := withoutArgument(call.Params.Arguments, "as"); ok {
				call.Params.Arguments = args
			}
		}
		// The caller layer inside names the agent for locks and jobs.
		ctx = context.WithValue(ctx, chatCallKey{}, cc)
		joined := cc.who()
		// Signed off: nothing more but a join, which takes the name back
		// (TODO #373).
		if joined != "" && hub.store.SignedOff(joined) && (call.Params.Name != "chat" || stringArgument(call.Params.Arguments, "join") == "") {
			result := &mcp.CallToolResult{}
			result.SetError(fmt.Errorf("%s signed off for today: make no more calls; tomorrow's agent takes the name back with chat {join}", joined))
			return result, nil
		}

		started := time.Now()
		done := hub.act.begin(call.Params.Name, summarizeCall(call.Params.Name, call.Params.Arguments), cc.role, joined)
		result, err := next(ctx, method, req)
		toolResult, isTool := result.(*mcp.CallToolResult)
		done(err != nil || (isTool && toolResult != nil && toolResult.IsError))
		if err == nil && isTool && toolResult != nil && !cc.badKey {
			// Around a restart (TODO #1221): first, before the delivery's
			// budget, so a long wait cut by the shutdown carries it too.
			line := hub.restartLine(cc.who())
			if hub.restart.stopping.Load() {
				line = stoppingLine
			}
			switch {
			case line == "":
			case call.Params.Name == "chat":
				toolResult.Content = append([]mcp.Content{&mcp.TextContent{Text: line}}, toolResult.Content...)
			default:
				// Last: a client reading another tool's first text block as
				// its answer (JSON) still finds it there (Iris n1 on 365a9ff).
				toolResult.Content = append(toolResult.Content, &mcp.TextContent{Text: line})
			}
		}
		if err != nil || !isTool || toolResult == nil || time.Since(started) > deliveryBudget {
			// Undelivered messages wait for the next call that gets an answer
			// in time.
			return result, err
		}
		if cc.badKey {
			// A key nobody has names nobody: the anonymous agent's messages
			// are not its to take. The tools that take a key say to join
			// again.
			return result, err
		}
		if name := cc.who(); name != joined {
			// The call joined: deliver to the agent it is now.
			cc.since = hub.store.MarksFor(name).Delivered
		}
		hub.deliver(toolResult, cc)
		if name := cc.who(); name != "" && strings.EqualFold(name, hub.store.Lead()) {
			hub.tellLead(toolResult, time.Now())
		} else if name != "" && strings.EqualFold(name, hub.store.Helper()) {
			hub.tellFree(toolResult, name, time.Now()) // the helper hears of free agents too (Mike #8602)
		}
		return result, err
	}
}

// takesKey names the tools whose schema has "as".
var takesKey = map[string]bool{"chat": true, "todo": true, "open_workspace": true, "worktree": true, "train": true}

// withoutArgument drops one argument from a call's raw arguments, and reports
// whether it was there.
func withoutArgument(raw json.RawMessage, key string) (json.RawMessage, bool) {
	var args map[string]json.RawMessage
	if json.Unmarshal(raw, &args) != nil {
		var encoded string
		if json.Unmarshal(raw, &encoded) != nil || json.Unmarshal([]byte(encoded), &args) != nil {
			return raw, false
		}
	}
	if _, ok := args[key]; !ok {
		return raw, false
	}
	delete(args, key)
	out, err := json.Marshal(args)
	if err != nil {
		return raw, false
	}
	return out, true
}

// stringArgument reads one string argument from a call's raw arguments (an
// object, or the same encoded as a JSON string by a lenient client).
func stringArgument(raw json.RawMessage, key string) string {
	var args map[string]any
	if json.Unmarshal(raw, &args) != nil {
		var encoded string
		if json.Unmarshal(raw, &encoded) != nil || json.Unmarshal([]byte(encoded), &args) != nil {
			return ""
		}
	}
	if inner, ok := args["arguments"].(map[string]any); ok && len(args) <= 3 {
		args = inner
	}
	value, _ := args[key].(string)
	return strings.TrimSpace(value)
}

// deliver puts the caller's unread messages on a reply: the user's, and, for a
// named agent, those other agents sent it.
func (h *chatHub) deliver(result *mcp.CallToolResult, cc chatCall) {
	who := cc.who()
	if cc.inBand {
		// Taken and counted as delivered at once (TakeFor), so a message the
		// user takes back meanwhile never rides on the answer.
		msgs, more, lost := h.store.TakeFor(who, cc.since, maxChatDelivery)
		out := chatMetaOut{Epoch: h.store.Epoch(), Cursor: cc.since, More: more, Lost: lost}
		for _, m := range msgs {
			out.Messages = append(out.Messages, chatMetaEntry{ID: m.ID, At: m.At, Text: m.Text, Kind: m.Kind, Images: len(m.Images)})
			out.Cursor = m.ID
		}
		h.store.MarkShown(who, messageIDs(msgs))
		if result.Meta == nil {
			result.Meta = mcp.Meta{}
		}
		result.Meta[chatMetaKey] = out
		return
	}
	// Shown before and not acknowledged: again, in short, unless this very
	// answer prints them, in its own text (chat wait does) or in full below:
	// a call running beside another can meet a message the other delivered.
	pending, morePending := h.store.UnansweredFor(who, maxChatDelivery)
	msgs, more, lost := h.store.TakeFor(who, cc.since, maxChatDelivery)
	inFull := make(map[int64]bool, len(msgs))
	for _, m := range msgs {
		inFull[m.ID] = true
	}
	var again []chat.Message
	for _, m := range pending {
		if m.ID > *cc.shown && !inFull[m.ID] {
			again = append(again, m)
		}
	}
	// A named agent gets them in full until it acknowledges each, the user's
	// first, as many as the budget holds; and its receipts (TODO #865).
	opts := noticeOptions{}
	if who != "" {
		opts.full = true
		again, opts.queued, opts.alone = budgetAgain(again)
		opts.morePending = morePending
		opts.receipts = h.store.TakeReceipts(who)
	}
	if len(msgs) == 0 && len(again) == 0 && lost == 0 && len(opts.receipts) == 0 {
		return
	}
	notice := chatNotice(msgs, more, again, morePending && len(again) > 0, h.anonymousIn(who), time.Now(), opts)
	if opts.full {
		h.store.MarkShown(who, append(messageIDs(msgs), messageIDs(again)...))
	}
	if lost > 0 {
		notice = strings.TrimSpace(lostNotice(lost) + "\n" + notice)
	}
	// The pictures come right under the words that show them.
	blocks := append([]mcp.Content{&mcp.TextContent{Text: notice}}, h.imageBlocks(msgs, result.Content)...)
	result.Content = append(blocks, result.Content...)
}

// lostNotice tells an agent that n messages for it went before it had them.
func lostNotice(n int) string {
	what := fmt.Sprintf("%d older messages for you are", n)
	if n == 1 {
		what = "1 older message for you is"
	}
	return fmt.Sprintf("[%s no longer kept: more were waiting than the chat keeps (%d). chat {\"history\": 50} shows what it has.]", what, chat.MaxKept)
}

// previewRunes bounds a message shown again in short.
const previewRunes = 160

const (
	// maxReplyImages and maxReplyImageBytes bound the pictures one reply
	// carries; the rest are a chat image call away.
	maxReplyImages     = 4
	maxReplyImageBytes = 4 << 20
)

// imageBlocks are the pictures msgs carry, as image content, within the
// bounds of one reply, counting the blocks already on it (have): a batch
// carries its steps' pictures too.
func (h *chatHub) imageBlocks(msgs []chat.Message, have []mcp.Content) []mcp.Content {
	var blocks []mcp.Content
	var total int64
	var left []string
	count := 0
	for _, block := range have {
		if size := blockBytes(block); size > 0 {
			count++
			total += int64(size)
		}
	}
	for _, m := range msgs {
		skipped := false
		for _, img := range m.Images {
			if count+len(blocks) >= maxReplyImages || total+img.Bytes > maxReplyImageBytes {
				skipped = true
				continue
			}
			data, kind, err := h.store.ImageData(img.Name)
			if err != nil {
				skipped = true
				continue
			}
			total += int64(len(data))
			blocks = append(blocks, &mcp.ImageContent{Data: data, MIMEType: kind})
		}
		if skipped {
			left = append(left, fmt.Sprintf("chat {\"image\": %d}", m.ID))
		}
	}
	if len(left) > 0 {
		blocks = append(blocks, &mcp.TextContent{Text: "[More images than one reply carries: " + strings.Join(left, ", ") + "]"})
	}
	return blocks
}

// imagesLine says what pictures a message carries, after its text.
func imagesLine(m chat.Message) string {
	if len(m.Images) == 0 {
		return ""
	}
	sizes := make([]string, 0, len(m.Images))
	for _, img := range m.Images {
		sizes = append(sizes, fmt.Sprintf("%dx%d", img.Width, img.Height))
	}
	noun := "image"
	if len(m.Images) > 1 {
		noun = "images"
	}
	return fmt.Sprintf(" [%d %s (%s); chat {\"image\": %d} shows them]", len(m.Images), noun, strings.Join(sizes, ", "), m.ID)
}

// chatNotice renders user messages for a client without its own inbox: the
// new ones in full (a change the user made to the TODO list is told the same
// way, marked so), then the ones shown before and not acknowledged, in short.
func chatNotice(msgs []chat.Message, more bool, again []chat.Message, moreAgain, anonymous bool, now time.Time, opts noticeOptions) string {
	var b strings.Builder
	if line := receiptsLine(opts.receipts); line != "" {
		b.WriteString(line + "\n")
	}
	label := func(m chat.Message) string {
		var parts []string
		switch m.Kind {
		case chat.KindTodo:
			parts = append(parts, "[TODO list] ")
		case chat.KindRoom:
			parts = append(parts, "[room] ")
		}
		// Another agent writing to this one says so; the user's messages are
		// for it anyway.
		if m.From == chat.FromAgent && m.To != "" && m.To != chat.ToAll {
			parts = append(parts, "(to you) ")
		}
		return strings.Join(parts, "")
	}
	// Who wrote, for the headline; who asks something (notices of the TODO
	// list and the room do not), for the closing line.
	fromAgents, userAsks, agentsAsk := false, false, false
	for _, m := range append(append([]chat.Message(nil), msgs...), again...) {
		fromAgents = fromAgents || m.From != chat.FromUser
		if m.Kind == "" {
			userAsks = userAsks || m.From == chat.FromUser
			agentsAsk = agentsAsk || m.From != chat.FromUser
		}
	}
	sender := func(m chat.Message) string {
		if m.From == chat.FromUser {
			return "the user"
		}
		if m.Agent == "" {
			return "an agent"
		}
		return m.Agent
	}
	switch {
	case len(msgs) == 0:
	case len(msgs) == 1:
		m := msgs[0]
		fmt.Fprintf(&b, "Message from %s (#%d, %s ago):\n%s%s%s\n", sender(m), m.ID, chatAge(now.Sub(m.At)), label(m), m.Text, imagesLine(m))
	case !fromAgents:
		fmt.Fprintf(&b, "%d messages from the user:\n", len(msgs))
		for _, m := range msgs {
			fmt.Fprintf(&b, "#%d (%s ago): %s%s%s\n", m.ID, chatAge(now.Sub(m.At)), label(m), m.Text, imagesLine(m))
		}
	default:
		fmt.Fprintf(&b, "%d messages:\n", len(msgs))
		for _, m := range msgs {
			fmt.Fprintf(&b, "#%d from %s (%s ago): %s%s%s\n", m.ID, sender(m), chatAge(now.Sub(m.At)), label(m), m.Text, imagesLine(m))
		}
	}
	if more {
		b.WriteString("[More are waiting: chat {\"history\":20}]\n")
	}
	newest := int64(0)
	for _, m := range msgs {
		newest = max(newest, m.ID)
	}
	if len(again) > 0 && opts.full {
		b.WriteString("Not acknowledged yet (in full until you acknowledge each):\n")
		for _, m := range again {
			from := "the user"
			if m.From == chat.FromAgent {
				from = cmp.Or(m.Agent, "an agent")
			}
			fmt.Fprintf(&b, "#%d from %s (%s ago):\n%s%s\n", m.ID, from, chatAge(now.Sub(m.At)), m.Text, imagesLine(m))
			newest = max(newest, m.ID)
		}
		if opts.alone {
			fmt.Fprintf(&b, "[#%d is longer than one reply's budget (%d bytes): it came alone]\n", again[0].ID, againBudget)
		}
		if opts.queued > 0 || opts.morePending {
			more := ""
			if opts.morePending {
				more = "+"
			}
			fmt.Fprintf(&b, "[%d%s more queued: they come on your next replies, oldest first]\n", opts.queued, more)
		}
	} else if len(again) > 0 {
		b.WriteString("Not acknowledged yet (shown before):\n")
		for _, m := range again {
			from := ""
			if m.From == chat.FromAgent {
				from = " from " + cmp.Or(m.Agent, "an agent")
			}
			pictures := ""
			if len(m.Images) > 0 {
				pictures = fmt.Sprintf(" [+%d image(s)]", len(m.Images))
			}
			fmt.Fprintf(&b, "#%d%s (%s ago): %s%s\n", m.ID, from, chatAge(now.Sub(m.At)), clipLine(m.Text, previewRunes), pictures)
			newest = max(newest, m.ID)
		}
		if moreAgain {
			b.WriteString("[and more: chat {\"history\":20}]\n")
		}
	}
	ackHow := fmt.Sprintf("ack:%d", newest)
	if opts.full {
		ackHow = acksArgument(append(append([]chat.Message(nil), msgs...), again...))
	}
	switch {
	case userAsks:
		fmt.Fprintf(&b, "[From the user: it outranks your plan. Answer with chat say; add %s once read, else it is shown again.]", ackHow)
	case agentsAsk:
		fmt.Fprintf(&b, "[From other agents: answer with chat say and to; add %s once read.]", ackHow)
	}
	if anonymous {
		b.WriteString("\n" + anonymousLine)
	}
	return strings.TrimRight(b.String(), "\n")
}

// anonymousLine closes what a call with no key gets in a room of named
// agents: those messages are the anonymous agent's, which a joined agent
// meets when it forgets its key, and acks with its own key do not clear.
const anonymousLine = "These are the anonymous agent's (a call with no key and no tagged workspaceId). Joined? Pass as; else ack with chat ack and no as."

// anonymousIn reports whether who is the anonymous agent in a room that has
// named ones.
func (h *chatHub) anonymousIn(who string) bool {
	return who == "" && len(h.store.Agents()) > 0
}

func chatAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(0, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%.1fh", d.Hours())
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// ChatInput is the chat tool's input.
type ChatInput struct {
	Say     string  `json:"say,omitempty" jsonschema:"Message (Markdown): to the user, in a room to the lead, unless to says otherwise."`
	To      string  `json:"to,omitempty" jsonschema:"With say: an agent's name, all, or user."`
	Ack     int64   `json:"ack,omitempty" jsonschema:"Agents' up to N read."`
	Acks    []int64 `json:"acks,omitempty" jsonschema:"Ids you read."`
	Wait    int     `json:"wait,omitempty" jsonschema:"Seconds (max 60) to wait for a message or your job's end."`
	History int     `json:"history,omitempty" jsonschema:"The last N messages (max 50)."`
	Before  int64   `json:"before,omitempty" jsonschema:"With history: messages before #N."`
	Message int64   `json:"message,omitempty" jsonschema:"Message N in full."`
	Join    string  `json:"join,omitempty" jsonschema:"Your room name: a free one or any; once. Returns your key."`
	Key     string  `json:"key,omitempty" jsonschema:"With join: your key."`
	As      string  `json:"as,omitempty" jsonschema:"Your key, once you joined."`
	Image   int64   `json:"image,omitempty" jsonschema:"Images of message N."`
	Helper  *string `json:"helper,omitempty" jsonschema:"Lead only: who may stop any job; empty clears."`
	Signoff bool    `json:"signoff,omitempty" jsonschema:"Sign off, after the user's stop."`
	Handoff bool    `json:"handoff,omitempty" jsonschema:"Lead, with say: the hand-off."`
	Free    *bool   `json:"free,omitempty" jsonschema:"true: nothing to do."`
}

// ChatOutput is the chat tool's structured answer.
type ChatOutput struct {
	Posted  int64    `json:"posted,omitempty" jsonschema:"Id of the message this call posted."`
	Arrived bool     `json:"arrived,omitempty" jsonschema:"Whether a message arrived during the wait."`
	Key     string   `json:"key,omitempty" jsonschema:"Your key, when join gave you a new name."`
	Images  []string `json:"images,omitempty" jsonschema:"Files of the images image showed."`
	// ImageData are those images' bytes (TODO #868), for a client that
	// shows only the structured half and cannot open the files.
	ImageData []imageCopy `json:"imageData,omitempty"`
	Result    string      `json:"-"`
}

const chatToolDescription = `Talk with the user (and, once joined, agents): say posts Markdown; acks [ids] marks them read; wait blocks for the next message. Replies carry messages: do not poll. Takes no workspaceId.`

func (s *Server) chatTool(ctx context.Context, req *mcp.CallToolRequest, in ChatInput) (*mcp.CallToolResult, ChatOutput, error) {
	hub := s.chat
	fail := func(err error) (*mcp.CallToolResult, ChatOutput, error) {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, ChatOutput{}, nil
	}
	if hub == nil {
		return fail(fmt.Errorf("chat is unavailable on this server (its log could not be opened; see the server log)"))
	}
	cc, _ := chatCallFrom(ctx)
	if cc.agent == nil {
		cc.agent = new(string)
	}
	if !cc.inBand && cc.since == 0 {
		cc.since = hub.store.MarksFor(cc.who()).Delivered
	}
	var out ChatOutput
	var lines []string

	if strings.TrimSpace(in.Join) != "" {
		stopped := !hub.store.Day().Stopped.IsZero()
		joined, err := hub.join(in.Join, in.Key, &out)
		if err != nil {
			return fail(err)
		}
		if stopped && hub.store.Day().Stopped.IsZero() {
			// The first of the next day: the held runs go.
			s.holdForDay(false)
		}
		*cc.agent = joined.name
		cc.since = hub.store.MarksFor(joined.name).Delivered
		// The join itself proved the key.
		cc.byKey = true
		lines = append(lines, joined.text)
	} else if cc.badKey {
		return fail(errors.New(badKeyText))
	}
	who := cc.who()
	writes := strings.TrimSpace(in.Say) != "" || in.Ack > 0 || len(in.Acks) > 0
	if writes && !cc.keyed() {
		return fail(fmt.Errorf("to post or acknowledge as %s, pass your key as \"as\": a workspaceId's tag only says who calls", who))
	}

	if in.Helper != nil {
		// The helper may stop anyone's job, so only the lead, by its key,
		// names one (the user does it on the page).
		lead := hub.store.Lead()
		if !cc.keyed() || who == "" || !strings.EqualFold(who, lead) {
			return fail(fmt.Errorf("only the lead (%s), with its key as \"as\", names the helper; ask them in chat", lead))
		}
		if err := hub.store.SetHelper(strings.TrimSpace(*in.Helper)); err != nil {
			return fail(fmt.Errorf("helper not changed: %w", err))
		}
		if name := hub.store.Helper(); name != "" {
			lines = append(lines, name+" helps you now: it may stop any agent's background job.")
		} else {
			lines = append(lines, "No helper now.")
		}
	}

	if in.Handoff {
		if strings.TrimSpace(in.Say) == "" {
			return fail(errors.New("handoff goes with say: the hand-off's text"))
		}
		text, err := hub.store.SetHandoff(who, in.Say)
		if err != nil {
			return fail(err)
		}
		in.Say = text
		if strings.TrimSpace(in.To) == "" {
			in.To = chat.ToUser
		}
	}

	if strings.TrimSpace(in.Say) != "" {
		label := who
		if label == "" {
			_, label = callerIdentity(req)
		}
		to := in.To
		if who == "" && strings.TrimSpace(to) != "" {
			return fail(fmt.Errorf("to needs a name: join first (chat {join: \"YourName\"})"))
		}
		id, again, err := hub.postSay(label, in.Say, to)
		if err != nil {
			return fail(fmt.Errorf("message not sent: %w", err))
		}
		out.Posted = id
		if again {
			lines = append(lines, fmt.Sprintf("Sent #%d already: the same message within %s is posted once.", id, chatAge(sayAgain)))
		} else {
			lines = append(lines, fmt.Sprintf("Sent #%d.", id))
		}
	}

	if in.Free != nil {
		if who == "" || !cc.keyed() {
			return fail(fmt.Errorf("to say you are free, join and pass your key as \"as\""))
		}
		hub.setFree(who, *in.Free, time.Now())
		if *in.Free {
			lines = append(lines, "Marked free: the lead and the helper are told; your next item in work or job clears it.")
		} else {
			lines = append(lines, "No longer marked free.")
		}
	}

	if in.Signoff {
		line, err := s.signOff(cc, who)
		if err != nil {
			return fail(err)
		}
		lines = append(lines, line)
	}

	if in.Ack > 0 || len(in.Acks) > 0 {
		line, err := hub.acknowledge(who, in.Acks, in.Ack)
		if err != nil {
			return fail(err)
		}
		lines = append(lines, line)
	}

	if in.Message > 0 {
		// However far back it is: a finding in an old message stays
		// readable while the log keeps it.
		m, ok := hub.store.Message(in.Message)
		if !ok {
			return fail(fmt.Errorf("message #%d is not in the chat (taken back, cleared, or never written); history with before pages back", in.Message))
		}
		lines = append(lines, formatHistory([]chat.Message{m}, false, hub.store.Marks()))
		hub.store.MarkShown(who, []int64{m.ID})
	}

	if in.History > 0 {
		n := min(in.History, maxChatHistory)
		msgs, more := hub.store.Before(max(in.Before, 0), n)
		lines = append(lines, formatHistory(msgs, more, hub.store.Marks()))
		if cc.keyed() {
			hub.ackShown(who, msgs)
		}
	}

	// A wait also ends when one of the caller's background jobs does: an
	// agent waits for a message or its build in one call, and the reply
	// carries the job's news (jobNoticeMiddleware).
	owner := tools.CallerID(ctx)
	if in.Wait > 0 && tools.EndedJobsWaiting(owner) {
		lines = append(lines, "A job of yours ended; its news is above.")
		in.Wait = 0
	}

	// Messages shown before and not acknowledged come back at once, in full:
	// the agent is waiting for exactly those.
	if in.Wait > 0 && !cc.inBand {
		if pending, _ := hub.store.UnansweredFor(who, maxChatDelivery); len(pending) > 0 {
			out.Arrived = true
			lines = append(lines, formatUnanswered(pending, hub.anonymousIn(who), who != "", time.Now()))
			hub.store.MarkShown(who, messageIDs(pending))
			if cc.shown != nil {
				*cc.shown = pending[len(pending)-1].ID
			}
			in.Wait = 0
		}
	}

	if in.Wait > 0 {
		wait := time.Duration(min(in.Wait, maxChatWait)) * time.Second
		since := cc.since
		jobEnded := false
		out.Arrived = hub.store.WaitFor(ctx, wait, func() bool {
			jobEnded = tools.EndedJobsWaiting(owner)
			return hub.store.LastFor(who) > since || jobEnded
		})
		if hub.restart.stopping.Load() {
			// Woken by the shutdown: not "no message" (TODO #1221); the
			// middleware says what it is.
			out.Arrived = false
			in.Wait = 0
		}
		if jobEnded && hub.store.LastFor(who) <= since {
			out.Arrived = false
			lines = append(lines, "A job of yours ended; its news is above.")
			in.Wait = 0
		}
		from := "from the user "
		if who != "" {
			from = ""
		}
		switch {
		case in.Wait == 0:
		case !out.Arrived:
			lines = append(lines, fmt.Sprintf("No message %sin %ds.", from, int(wait.Seconds())))
		case cc.inBand:
			lines = append(lines, "The user wrote.")
		case who == "":
			lines = append(lines, "The user wrote; their message is above.")
		default:
			lines = append(lines, "A message came; it is above.")
		}
	}

	var pictures []mcp.Content
	if in.Image > 0 {
		m, ok := hub.store.Message(in.Image)
		switch {
		case !ok:
			lines = append(lines, fmt.Sprintf("No message #%d is kept.", in.Image))
		case len(m.Images) == 0:
			lines = append(lines, fmt.Sprintf("Message #%d has no images.", in.Image))
		default:
			// A client that shows only text can still open the files.
			for _, img := range m.Images {
				out.Images = append(out.Images, hub.store.ImagePath(img.Name))
			}
			lines = append(lines, fmt.Sprintf("The images of #%d:%s\nFiles: %s", m.ID, imagesLine(m), strings.Join(out.Images, ", ")))
			pictures = hub.imageBlocks([]chat.Message{m}, nil)
			// The files sit in the server's state, which read and download
			// refuse, and a client that shows only the structured half never
			// sees the image blocks: each picture's bytes come there too, to
			// save and open (TODO #868).
			var note string
			out.ImageData, note = hub.imageCopies(m)
			if note != "" {
				lines = append(lines, note)
			} else {
				lines = append(lines, "Their bytes are also in the structured output (imageData: dataBase64 each), to save and open.")
			}
		}
	}

	if len(lines) == 0 {
		lines = append(lines, fmt.Sprintf("Chat: %d messages; %d from the user waiting. Use say, wait or history. %s",
			hub.store.LastID(""), hub.store.Waiting(), todoCounts(hub.store.Todos())))
	}
	if line := s.notJoinedLine(cc); line != "" {
		lines = append(lines, line)
	}
	out.Result = strings.Join(lines, "\n")
	return &mcp.CallToolResult{Content: append([]mcp.Content{&mcp.TextContent{Text: out.Result}}, pictures...)}, out, nil
}

// joined is the outcome of a join: the agent's name and what to tell it.
type joined struct {
	name string
	text string
}

// namePool is what a new agent may call itself: names far apart, so no two
// agents look alike in the chat ("Moonbeam-7" and "MoonClaude-7" did).
var namePool = []string{"Athena", "Apollo", "Artemis", "Boreas", "Circe", "Demeter", "Dionysus", "Eos", "Gaia", "Hermes",
	"Hestia", "Iris", "Leto", "Nike", "Orpheus", "Persephone", "Poseidon", "Rhea", "Theseus", "Zeus"}

// notJoinedLine tells a caller that has not joined a room of agents the
// names it may take, before its first join (Mike #5523, TODO #228): empty
// for a joined agent, or while no agent has joined (one agent alone).
func (s *Server) notJoinedLine(cc chatCall) string {
	if s.chat == nil || cc.who() != "" || s.chat.store.Lead() == "" {
		return ""
	}
	if off := s.chat.store.ToTakeBack(); len(off) > 0 {
		// The next day: names to take back, their work first (TODO #373).
		return fmt.Sprintf("Not joined yet: signed off, to take back with their items: %s; chat {join: \"any\"} takes the one with work waiting, else a free name.", strings.Join(off, ", "))
	}
	free := s.chat.store.FreeNames(namePool)
	if len(free) == 0 {
		return "Not joined yet: every name is taken; the user can remove an agent on the chat page."
	}
	return fmt.Sprintf("Not joined yet: free names %s (or any): chat {join: \"<name>\"}.", strings.Join(free, ", "))
}

// join names the calling agent and tells it its key (new names only), the
// room and the lead. A new agent takes a name from the pool, picked and
// registered at once (JoinPool); one coming back with its key keeps the name
// it has.
func (h *chatHub) join(name, key string, out *ChatOutput) (joined, error) {
	var (
		agent chat.Agent
		fresh string
		err   error
	)
	if strings.TrimSpace(key) == "" {
		agent, fresh, err = h.store.JoinPool(name, namePool)
	} else {
		agent, fresh, err = h.store.Join(name, key)
	}
	if err != nil {
		return joined{}, err
	}
	var b strings.Builder
	if fresh != "" {
		out.Key = fresh
		fmt.Fprintf(&b, "Joined as %s. Your key is %s: pass it as \"as\" to chat, todo and open_workspace (its workspaceId then names you), and keep it in your notes; after a context reset, join again with this name and the key.", agent.Name, fresh)
	} else {
		fmt.Fprintf(&b, "Welcome back, %s: you are where you left off.", agent.Name)
	}
	// A name taken back the next day starts from its items and, for the
	// lead, the hand-off (TODO #373).
	b.WriteString(openItemsLine(agent.Name, h.store.OpenItems(agent.Name)))
	if day := h.store.Day(); fresh != "" && agent.Lead && day.Handoff != "" {
		fmt.Fprintf(&b, "\nThe last hand-off (%s):\n%s", day.HandoffAt.Local().Format("01-02 15:04"), day.Handoff)
	}
	var others []string
	lead := ""
	for _, a := range h.store.Agents() {
		if a.Lead {
			lead = a.Name
		}
		if a.Name != agent.Name {
			others = append(others, a.Name)
		}
	}
	if len(others) > 0 {
		fmt.Fprintf(&b, " Also here: %s.", strings.Join(others, ", "))
	}
	switch lead {
	case "":
		b.WriteString(" No lead is set: the user chooses one on the chat page. Your say goes to the user; with to, to another agent or all.")
	case agent.Name:
		b.WriteString(" You lead: the user talks to you and your say goes to the user. Split the work into TODO items and give them out (todo set owner), talk to the others with say and to (a name or all), check their work, settle conflicts, do the commits and report to the user.")
	default:
		fmt.Fprintf(&b, " %s leads: your say goes to %s unless to names someone (to user reaches the user; only when %s cannot help). Take the TODO items %s gives you, mark them working and done, and ask %s before work outside them.", lead, lead, lead, lead, lead)
	}
	b.WriteString(" Messages for you arrive on your replies.")
	if lead == agent.Name {
		b.WriteString("\n" + leadRules)
	}
	b.WriteString("\n" + teamRules())
	return joined{name: agent.Name, text: b.String()}, nil
}

// teamRules are what several agents on one repository learned the hard way,
// past the server's instructions (teamWorkflow): each line is a mix-up that
// happened, said once and short (TODO #158, #372).
func teamRules() string {
	desktop := "test windows on a hidden desktop or minimized without focus, no message boxes, toasts, sounds or clipboard writes"
	if runtime.GOOS != "windows" {
		desktop = "run windows off-screen (Xvfb), D-Bus programs on a bus of their own (dbus-run-session), sound to a null device, with XDG folders of your own and GIO_USE_VFS=local; stop what you start (trap EXIT)"
	}
	return `Team rules (each line is a mix-up that happened; the server's instructions have the workflow):
- Be very, very concise: a chat message is ≤3 lines (item, hash, result, next); details go in the item's note (Mike, TODO #1013).
- Pass your key (as), or the workspaceId open_workspace gave you with it, on every call: a call with neither is the anonymous agent's.
- Build into your worktree's own target (CARGO_TARGET_DIR per worktree); a merged, idle worktree's target goes (the helper calls it when the disk runs low). Big outputs stay in your worktree, never /tmp or the temp folder.
- Nothing of yours reaches the user's screen, sound or session: ` + desktop + `; never touch the user's own profiles or data; stop only processes you started, by PID, never by name.
- Before a server restart let builds finish and stop your jobs; after it, stop what of yours outlived it. Your key and workspaceIds outlive it: nothing to rejoin.
- Ask the lead before touching files outside your area; prove a bug or a speed-up with a test or a measurement.
- Never idle on a build or a review: queue it and keep coding; one chat call at least every 5 minutes, long runs in the background.
- Build only what you test (the touched modules' targets and their tests), one heavy run queued at a time; the full matrix is the train's check. Reviewers read the diff and the owner's results; they don't rebuild.
- A sandbox is scratch: commit WIP in your worktree on this machine at least every 30 minutes and before a long run; sync through git.
- Before code for a user's request, a short design note in the item: how good tools do it, what you chose and why.
- Every finding or handed-over task is a TODO item, "<project> <area> (<Finder> F<n>): <one line>", the whole finding in its note (file:line, how to show it, the test); the owner marks it working, then done with addNote "fixed in <hash>"; the finder re-checks and adds "OK <hash>", or files what is left; commits name it (TODO #N). The todo tool's description has the whole rule; a note holds 4000 characters.`
}

// leadRules are the lead's side of the team rules.
const leadRules = `Setting up a team: give each agent its own area, a git worktree and branch (git worktree add -b <branch> <folder>) and its own build folder; in a fresh worktree copy what git ignores but the tests need (fixtures, local config), or they pass on nothing. Everyone's join answer has the team rules: add only the project's lines (gate, data folders, devices). Give out the work as TODO items with owners. The server grants build slots (bash {slot}) by the machine's free memory, commit and disk, your runs first; name a helper (chat {helper}) who watches the chat page's machine line and job_status's board, settles conflicts, asks the owner of an unclaimed build to run it through the queue, and may stop any job. Merge a branch only when each of its commits has its finder's OK and the whole check passed in an integration worktree, with the user's OK, then tell everyone to merge main. Before a server restart get everyone's "ready". Batch READYs into trains and start one when the queue is short; keep each agent on at most two active items and rebalance as they free up; turn each user idea into an item with an owner at once. Do not stop or send a final report without the user's OK; while they are away, decide (or let the team vote) and tell them when they are back.`

// ackFor records that the agent called name (empty: the anonymous one) has
// read its messages up to id; only what rode on its replies counts.
func (h *chatHub) ackFor(name string, upTo int64) int64 {
	upTo = min(upTo, h.store.MarksFor(name).Delivered)
	if upTo > 0 {
		h.store.MarkFor(name, chat.MarkSeen, upTo)
	}
	return upTo
}

// readInHistory is how far a history answer showing msgs lets the agent's
// messages count as read: up to the newest message for it shown, but not past
// an unacknowledged one older than what it shows.
func readInHistory(msgs []chat.Message, store *chat.Store, who string) int64 {
	var first, last int64
	for _, m := range msgs {
		if first == 0 {
			first = m.ID
		}
		if chat.For(m, who) {
			last = m.ID
		}
	}
	if pending, _ := store.UnansweredFor(who, 1); len(pending) > 0 && pending[0].ID < first {
		return min(last, pending[0].ID-1)
	}
	return last
}

// formatUnanswered prints messages shown before and not acknowledged, in full.
func formatUnanswered(msgs []chat.Message, anonymous, named bool, now time.Time) string {
	var b strings.Builder
	b.WriteString("Not acknowledged yet:\n")
	for _, m := range msgs {
		from := "the user"
		if m.From == chat.FromAgent {
			from = cmp.Or(m.Agent, "an agent")
		}
		fmt.Fprintf(&b, "#%d from %s (%s ago):\n%s%s\n", m.ID, from, chatAge(now.Sub(m.At)), m.Text, imagesLine(m))
	}
	if named {
		fmt.Fprintf(&b, "Answer with chat say; add %s once read.", acksArgument(msgs))
	} else {
		fmt.Fprintf(&b, "Answer with chat say; add ack:%d once read.", msgs[len(msgs)-1].ID)
	}
	if anonymous {
		b.WriteString("\n" + anonymousLine)
	}
	return b.String()
}

// formatHistory lists messages oldest first.
func formatHistory(msgs []chat.Message, more bool, marks chat.Marks) string {
	if len(msgs) == 0 {
		return "No messages yet."
	}
	var b strings.Builder
	if more {
		b.WriteString("[older messages omitted]\n")
	}
	for _, m := range msgs {
		who := "user"
		state := ""
		if m.From == chat.FromAgent {
			// A named agent's messages carry its name: "agent Builder".
			who = strings.TrimSpace("agent " + m.Agent)
			if m.Agent == "" || m.Via != "mcp" {
				who = "agent"
			}
			if m.ID <= marks.Read {
				state = ", read"
			}
		}
		if m.To != "" {
			state += ", to " + m.To
		}
		switch m.Kind {
		case chat.KindTodo:
			state += ", TODO list"
		case chat.KindRoom:
			state += ", room"
		}
		fmt.Fprintf(&b, "#%d %s %s%s:\n%s%s\n", m.ID, who, m.At.Local().Format("01-02 15:04"), state, m.Text, imagesLine(m))
	}
	return strings.TrimRight(b.String(), "\n")
}

// --- activity ---

// activity records what the agent is doing, for the chat page.
type activity struct {
	mu       sync.Mutex
	store    *chat.Store
	seq      int64
	inflight map[int64]activityCall
	last     *activityCall
	watching int
	watchAt  time.Time
	now      func() time.Time
}

type activityCall struct {
	Tool string `json:"tool"`
	// Agent names the agent that made the call, when a named one did.
	Agent   string    `json:"agent,omitempty"`
	Summary string    `json:"summary,omitempty"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended,omitzero"`
	Failed  bool      `json:"failed,omitempty"`
}

// activityView is what the chat page shows.
type activityView struct {
	Working  []activityCall     `json:"working,omitempty"`
	Last     *activityCall      `json:"last,omitempty"`
	Notifier bool               `json:"notifier"`
	Jobs     []tools.JobSummary `json:"jobs,omitempty"`
	// Waiting are the agents waiting on a long run of theirs (TODO #151).
	Waiting []waitingAgent `json:"waiting,omitempty"`
	// Free are the agents with nothing to do (TODO #422).
	Free []freeAgent `json:"free,omitempty"`
	// Tunnel is the tunnel while a try at it failed (TODO #189).
	Tunnel *tunnelPage `json:"tunnel,omitempty"`
}

func newActivity(store *chat.Store) *activity {
	return &activity{store: store, inflight: map[int64]activityCall{}, now: time.Now}
}

// begin records a call and returns the function that records its end. Calls
// a client makes on its own (role "watch" for a watcher's long poll, anything
// else but "agent" for chores such as reporting messages seen) are not the
// agent's work and stay off the activity line.
func (a *activity) begin(tool, summary, role, agent string) func(failed bool) {
	a.mu.Lock()
	if role != "agent" {
		watch := role == "watch"
		if watch {
			a.watching++
			a.watchAt = a.now()
		}
		a.mu.Unlock()
		return func(bool) {
			if !watch {
				return
			}
			a.mu.Lock()
			a.watching--
			a.watchAt = a.now()
			a.mu.Unlock()
		}
	}
	a.seq++
	id := a.seq
	a.inflight[id] = activityCall{Tool: tool, Agent: agent, Summary: summary, Started: a.now()}
	a.mu.Unlock()
	a.touch()
	return func(failed bool) {
		a.mu.Lock()
		call := a.inflight[id]
		delete(a.inflight, id)
		call.Ended = a.now()
		call.Failed = failed
		a.last = &call
		a.mu.Unlock()
		if agent != "" && a.store != nil {
			// Seen is set when a call starts; set again at its end, the
			// Agents tab's "idle for" starts there, not before the call.
			a.store.Touched(agent)
		}
		a.touch()
	}
}

// inflightByAgent is the calls in flight, by the agent making them.
func (a *activity) inflightByAgent() map[string][]activityCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := map[string][]activityCall{}
	for _, c := range a.inflight {
		if c.Agent != "" {
			out[c.Agent] = append(out[c.Agent], c)
		}
	}
	return out
}

func (a *activity) touch() {
	if a.store != nil {
		a.store.Touch()
	}
}

func (a *activity) view() activityView {
	a.mu.Lock()
	defer a.mu.Unlock()
	var v activityView
	for _, call := range a.inflight {
		v.Working = append(v.Working, call)
	}
	sort.Slice(v.Working, func(i, j int) bool { return v.Working[i].Started.Before(v.Working[j].Started) })
	if a.last != nil {
		last := *a.last
		v.Last = &last
	}
	v.Notifier = a.watching > 0 || (!a.watchAt.IsZero() && a.now().Sub(a.watchAt) < notifierGrace)
	v.Jobs = tools.RunningJobs()
	for i := range v.Jobs {
		v.Jobs[i].Command = pageCommand(v.Jobs[i].Command) // TODO #1003
	}
	return v
}

// summarizeCall names what a call works on, for the activity line.
func summarizeCall(tool string, raw json.RawMessage) string {
	var args map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &args) != nil {
		return ""
	}
	if inner, ok := args["arguments"].(map[string]any); ok && len(args) <= 3 {
		args = inner
	}
	switch tool {
	case "batch":
		calls, _ := args["calls"].([]any)
		var names []string
		for _, c := range calls {
			if m, ok := c.(map[string]any); ok {
				if name, ok := m["tool"].(string); ok {
					names = append(names, name)
				} else if name, ok := m["name"].(string); ok {
					names = append(names, name)
				}
			}
		}
		return clipLine(fmt.Sprintf("%d calls: %s", len(calls), strings.Join(names, ", ")), 120)
	case "job_status":
		// A wait on a job is waiting, for presence (TODO #151).
		if wait, ok := args["wait"].(float64); ok && wait > 0 {
			if id, _ := args["jobId"].(string); id != "" {
				return clipLine("waiting on "+id, 120)
			}
			return "waiting on its jobs"
		}
	case "chat":
		switch {
		case args["say"] != nil && args["wait"] != nil:
			return "asked you and is waiting for the answer"
		case args["say"] != nil:
			return "posted a message"
		case args["wait"] != nil:
			return "waiting for your message"
		}
		return ""
	case "todo":
		var parts []string
		for _, key := range []string{"add", "set", "remove"} {
			if list, ok := args[key].([]any); ok && len(list) > 0 {
				parts = append(parts, fmt.Sprintf("%s %d", key, len(list)))
			} else if args[key] != nil {
				parts = append(parts, key)
			}
		}
		if len(parts) == 0 {
			return "read the list"
		}
		return strings.Join(parts, ", ")
	}
	for _, key := range []string{"command", "path", "paths", "pattern", "query", "jobId", "url", "from", "filter"} {
		switch v := args[key].(type) {
		case string:
			if v != "" {
				return clipLine(v, 120)
			}
		case []any:
			var parts []string
			for _, item := range v {
				if s, ok := item.(string); ok {
					parts = append(parts, s)
				}
			}
			if len(parts) > 0 {
				return clipLine(strings.Join(parts, ", "), 120)
			}
		}
	}
	return ""
}

// openItemsLine tells a joining agent its open items, each with its note's
// last line; empty when it has none.
func openItemsLine(name string, items []chat.Item) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\nYou are %s: your open items:", name)
	for _, item := range items {
		fmt.Fprintf(&b, "\n- #%d (%s) %s", item.ID, item.Status, clipLine(item.Text, 120))
		lines := strings.Split(strings.TrimSpace(item.Note), "\n")
		if last := lines[len(lines)-1]; last != "" {
			fmt.Fprintf(&b, "\n  last note line: %s", clipLine(last, 300))
		}
	}
	return b.String()
}

// clipLine collapses whitespace and cuts s to n runes.
func clipLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}
