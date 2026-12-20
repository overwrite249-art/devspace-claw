package server

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"mcp_coder/internal/chat"
	"mcp_coder/internal/config"
	"mcp_coder/internal/workspace"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// chatServer is a server with an open chat log and an in-memory client.
func chatServer(t *testing.T) (*Server, *mcp.ClientSession) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{t.TempDir()}
	cfg.StateDir = t.TempDir()
	t.Setenv("MCP_CODER_HINT_DIR", filepath.Join(t.TempDir(), "no-hints"))
	srv := &Server{cfg: cfg, registry: workspace.NewRegistry(cfg)}
	srv.openChat()
	if srv.chat == nil {
		t.Fatal("chat did not open")
	}
	t.Cleanup(srv.closeChat)

	ctx := context.Background()
	clientT, serverT := mcp.NewInMemoryTransports()
	ss, err := srv.createMcpServer().Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "chat-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return srv, session
}

func callTool(t *testing.T, session *mcp.ClientSession, name string, args map[string]any, meta mcp.Meta) *mcp.CallToolResult {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args, Meta: meta})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return res
}

func postUser(t *testing.T, srv *Server, text string) chat.Message {
	t.Helper()
	m, err := srv.chat.store.Post(chat.FromUser, text, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// A message rides on the next reply in full, then in short on every reply until
// the agent acknowledges it: an agent whose script never looked at the first
// answer still meets it (messages were missed that way).
func TestChatNoticeComesBackUntilAcknowledged(t *testing.T) {
	srv, session := chatServer(t)
	postUser(t, srv, "please run the tests first")

	first := resultText(callTool(t, session, "list_roots", nil, nil))
	if !strings.Contains(first, "please run the tests first") || !strings.Contains(first, "Message from the user (#1") {
		t.Fatalf("first reply lacks the message:\n%s", first)
	}
	if !strings.HasPrefix(first, "Message from the user") || !strings.Contains(first, "ack:1") {
		t.Errorf("the message should come first and say how to acknowledge it:\n%s", first)
	}
	second := resultText(callTool(t, session, "list_roots", nil, nil))
	if !strings.Contains(second, "Not acknowledged yet") || !strings.Contains(second, "#1") || strings.Contains(second, "Message from the user") {
		t.Fatalf("the second reply should remind, in short:\n%s", second)
	}
	if marks := srv.chat.store.Marks(); marks.Delivered != 1 || marks.Seen != 0 {
		t.Errorf("before the ack marks = %+v, want delivered 1, seen 0", marks)
	}
	acked := resultText(callTool(t, session, "chat", map[string]any{"say": "on it", "ack": 1}, nil))
	if !strings.Contains(acked, "Read up to #1") {
		t.Errorf("ack answer: %s", acked)
	}
	if third := resultText(callTool(t, session, "list_roots", nil, nil)); strings.Contains(third, "#1") {
		t.Fatalf("an acknowledged message came back:\n%s", third)
	}
	if marks := srv.chat.store.Marks(); marks.Seen != 1 {
		t.Errorf("after the ack marks = %+v, want seen 1", marks)
	}
}

// A long message comes back as a one-line preview, not whole.
func TestChatReminderIsShort(t *testing.T) {
	srv, session := chatServer(t)
	postUser(t, srv, "start "+strings.Repeat("word ", 200)+"end")
	callTool(t, session, "list_roots", nil, nil)
	again := resultText(callTool(t, session, "list_roots", nil, nil))
	if strings.Contains(again, " end") || len(again) > 1200 {
		t.Fatalf("the reminder should be a preview (%d bytes):\n%s", len(again), again)
	}
}

// Waiting returns at once with what was shown before and never acknowledged,
// whole, and the reply does not repeat it.
func TestChatWaitReturnsUnacknowledgedMessagesAtOnce(t *testing.T) {
	srv, session := chatServer(t)
	postUser(t, srv, "the brief: "+strings.Repeat("details ", 60)+"the end")
	callTool(t, session, "list_roots", nil, nil) // the reply nobody read

	start := time.Now()
	waited := resultText(callTool(t, session, "chat", map[string]any{"wait": 30}, nil))
	if time.Since(start) > 5*time.Second {
		t.Fatalf("wait blocked for %s with a message waiting", time.Since(start))
	}
	if !strings.Contains(waited, "the end") || !strings.Contains(waited, "Not acknowledged yet") {
		t.Fatalf("wait should print the message whole:\n%s", waited)
	}
	if n := strings.Count(waited, "the brief"); n != 1 {
		t.Errorf("the message appears %d times:\n%s", n, waited)
	}
}

// History acknowledges what it shows, but not past an older message it left out.
func TestChatHistoryAcknowledgesWhatItShows(t *testing.T) {
	srv, session := chatServer(t)
	postUser(t, srv, "older")
	postUser(t, srv, "newer")
	callTool(t, session, "list_roots", nil, nil)
	callTool(t, session, "chat", map[string]any{"history": 1}, nil)
	if seen := srv.chat.store.Marks().Seen; seen != 0 {
		t.Errorf("history of the newest only: seen = %d, want 0 (#1 was not shown)", seen)
	}
	callTool(t, session, "chat", map[string]any{"history": 10}, nil)
	if seen := srv.chat.store.Marks().Seen; seen != 2 {
		t.Errorf("full history: seen = %d, want 2", seen)
	}
}

func TestChatInBandDeliveryUsesTheClientCursor(t *testing.T) {
	srv, session := chatServer(t)
	postUser(t, srv, "note-one")
	postUser(t, srv, "note-two")

	read := func(res *mcp.CallToolResult) chatMetaOut {
		t.Helper()
		var out chatMetaOut
		raw, _ := json.Marshal(res.Meta[chatMetaKey])
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("no chat _meta in %+v", res.Meta)
		}
		return out
	}

	res := callTool(t, session, "list_roots", nil, mcp.Meta{chatMetaKey: map[string]any{"role": "agent"}})
	got := read(res)
	if len(got.Messages) != 2 || got.Cursor != 2 || got.Epoch != srv.chat.store.Epoch() {
		t.Fatalf("first in-band answer = %+v", got)
	}
	if strings.Contains(resultText(res), "note-one") {
		t.Errorf("an in-band client also got the message as text:\n%s", resultText(res))
	}
	if marks := srv.chat.store.Marks(); marks.Delivered != 2 || marks.Seen != 0 {
		t.Errorf("after delivery marks = %+v, want delivered 2 and nothing seen yet", marks)
	}

	cases := []struct {
		name      string
		meta      map[string]any
		wantCount int
		wantSeen  int64
	}{
		{"caught up and reports seen", map[string]any{"epoch": got.Epoch, "since": 2, "seen": 2}, 0, 2},
		{"cursor behind gets the rest", map[string]any{"epoch": got.Epoch, "since": 1}, 1, 2},
		{"unknown log falls back to what nobody has seen", map[string]any{"epoch": "other", "since": 0}, 0, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := read(callTool(t, session, "list_roots", nil, mcp.Meta{chatMetaKey: c.meta}))
			if len(out.Messages) != c.wantCount {
				t.Errorf("messages = %+v, want %d", out.Messages, c.wantCount)
			}
			if seen := srv.chat.store.Marks().Seen; seen != c.wantSeen {
				t.Errorf("seen = %d, want %d", seen, c.wantSeen)
			}
		})
	}
}

func TestChatBatchCarriesMessagesOnce(t *testing.T) {
	srv, session := chatServer(t)
	postUser(t, srv, "batch-note")
	res := callTool(t, session, "batch", map[string]any{
		"workspaceId": "latest",
		"calls": []map[string]any{
			{"tool": "list_roots", "arguments": map[string]any{}},
			{"tool": "list_roots", "arguments": map[string]any{}},
		},
		"continueOnError": true,
	}, nil)
	if n := strings.Count(resultText(res), "batch-note"); n != 1 {
		t.Fatalf("message appeared %d times in a batch answer:\n%s", n, resultText(res))
	}
}

// Two calls of one agent in flight (a script making several at once) both read
// the cursor as they began, and the second to end met the message the first
// delivered twice: in full, and again as "shown before". Each shows it once.
func TestChatParallelCallsShowAMessageOnceEach(t *testing.T) {
	srv, _ := chatServer(t)
	hub := srv.chat
	postUser(t, srv, "parallel-note")
	first, second := hub.resolve(nil, nil), hub.resolve(nil, nil)
	first.shown, second.shown = new(int64), new(int64)
	replies := []*mcp.CallToolResult{{}, {}}
	hub.deliver(replies[0], first)
	hub.deliver(replies[1], second)
	for i, res := range replies {
		text := resultText(res)
		if n := strings.Count(text, "parallel-note"); n != 1 {
			t.Errorf("reply %d shows the message %d times:\n%s", i+1, n, text)
		}
		if strings.Contains(text, "shown before") {
			t.Errorf("reply %d shows the message in full and as shown before:\n%s", i+1, text)
		}
	}
}

// An agent hears how many messages for it went before it had them, in its
// own words: more waited than the chat keeps.
func TestLostNoticeCountsWhatWentUnread(t *testing.T) {
	for _, c := range []struct {
		name string
		n    int
		want string
	}{
		{"one", 1, "[1 older message for you is no longer kept"},
		{"several", 3, "[3 older messages for you are no longer kept"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := lostNotice(c.n)
			if !strings.HasPrefix(got, c.want) || !strings.Contains(got, "history") {
				t.Errorf("lostNotice(%d) = %q", c.n, got)
			}
		})
	}
}

func TestChatToolSayHistoryAndWait(t *testing.T) {
	srv, session := chatServer(t)

	said := callTool(t, session, "chat", map[string]any{"say": "**Done** with step 1"}, nil)
	if said.IsError || !strings.Contains(resultText(said), "Sent #1") {
		t.Fatalf("say: %s", resultText(said))
	}
	if msgs, _ := srv.chat.store.After(0, chat.FromAgent, 5); len(msgs) != 1 || msgs[0].Agent != "chat-test" {
		t.Fatalf("agent message = %+v, want it attributed to the client", msgs)
	}

	quiet := callTool(t, session, "chat", map[string]any{"wait": 1}, nil)
	if !strings.Contains(resultText(quiet), "No message from the user in 1s") {
		t.Fatalf("empty wait: %s", resultText(quiet))
	}

	go func() {
		time.Sleep(100 * time.Millisecond)
		_, _ = srv.chat.store.Post(chat.FromUser, "go ahead", "test", "")
	}()
	start := time.Now()
	answered := resultText(callTool(t, session, "chat", map[string]any{"wait": 30}, nil))
	if time.Since(start) > 10*time.Second || !strings.Contains(answered, "go ahead") {
		t.Fatalf("wait did not return the message promptly (%s):\n%s", time.Since(start), answered)
	}
	if note := strings.Index(answered, "their message is above"); note < 0 || note < strings.Index(answered, "go ahead") {
		t.Errorf("the wait's own line should follow the message and point up to it:\n%s", answered)
	}

	history := resultText(callTool(t, session, "chat", map[string]any{"history": 10}, nil))
	for _, want := range []string{"#1 agent", "**Done** with step 1", "#2 user", "go ahead"} {
		if !strings.Contains(history, want) {
			t.Errorf("history lacks %q:\n%s", want, history)
		}
	}
}

// The status line counts user messages, not ids: agent messages and taken-back
// messages use ids too.
func TestChatToolCountsWaitingUserMessages(t *testing.T) {
	srv, _ := chatServer(t)
	first := postUser(t, srv, "one")
	for _, text := range []string{"working on it", "still working"} {
		if _, err := srv.chat.store.Post(chat.FromAgent, text, "test", ""); err != nil {
			t.Fatal(err)
		}
	}
	postUser(t, srv, "two")
	status := func() string {
		t.Helper()
		res, _, err := srv.chatTool(context.Background(), &mcp.CallToolRequest{}, ChatInput{})
		if err != nil {
			t.Fatal(err)
		}
		return resultText(res)
	}
	if got := status(); !strings.Contains(got, "4 messages; 2 from the user waiting") {
		t.Errorf("before delivery: %s", got)
	}
	srv.chat.store.Mark(chat.MarkDelivered, first.ID)
	if got := status(); !strings.Contains(got, "1 from the user waiting") {
		t.Errorf("after the first was delivered: %s", got)
	}
}

func TestChatToolWithoutALogSaysSo(t *testing.T) {
	srv := &Server{cfg: config.DefaultConfig()}
	res, _, _ := srv.chatTool(context.Background(), &mcp.CallToolRequest{}, ChatInput{Say: "hi"})
	if !res.IsError || !strings.Contains(resultText(res), "unavailable") {
		t.Fatalf("got %s", resultText(res))
	}
}

func TestOpenChatImportsLegacyHints(t *testing.T) {
	hints := t.TempDir()
	if err := os.MkdirAll(filepath.Join(hints, "pending"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hints, "pending", "h.json"), []byte(`{"text":"old note","createdAt":"2026-01-01T00:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCP_CODER_HINT_DIR", hints)
	cfg := config.DefaultConfig()
	cfg.StateDir = t.TempDir()
	srv := &Server{cfg: cfg}
	srv.openChat()
	defer srv.closeChat()
	if msgs, _ := srv.chat.store.After(0, chat.FromUser, 5); len(msgs) != 1 || msgs[0].Text != "old note" {
		t.Fatalf("imported = %+v", msgs)
	}
	if srv.chatWaiting() != 1 {
		t.Errorf("chatWaiting = %d, want 1", srv.chatWaiting())
	}
}

func TestSummarizeCall(t *testing.T) {
	cases := []struct {
		tool, args, want string
	}{
		{"bash", `{"command":"make   check\n && echo ok"}`, "make check && echo ok"},
		{"read", `{"paths":["a.go","b.go"]}`, "a.go, b.go"},
		{"edit", `{"arguments":{"path":"x.go"}}`, "x.go"},
		{"batch", `{"calls":[{"tool":"read"},{"tool":"edit"}]}`, "2 calls: read, edit"},
		{"chat", `{"wait":55}`, "waiting for your message"},
		{"list_roots", `{}`, ""},
		{"read", `not json`, ""},
		{"bash", `{"command":"` + strings.Repeat("x", 300) + `"}`, strings.Repeat("x", 119) + "…"},
	}
	for _, c := range cases {
		if got := summarizeCall(c.tool, json.RawMessage(c.args)); got != c.want {
			t.Errorf("summarizeCall(%s, %.40s) = %q, want %q", c.tool, c.args, got, c.want)
		}
	}
}

func TestActivityRoles(t *testing.T) {
	cases := []struct {
		role         string
		working      bool
		notifier     bool
		lastRecorded bool
	}{
		{"agent", true, false, true},
		{"watch", false, true, false},
		{"ack", false, false, false},
	}
	for _, c := range cases {
		a := newActivity(nil)
		done := a.begin("chat", "", c.role, "")
		v := a.view()
		if got := len(v.Working) > 0; got != c.working {
			t.Errorf("%s: working = %v, want %v", c.role, got, c.working)
		}
		if v.Notifier != c.notifier {
			t.Errorf("%s: notifier = %v, want %v", c.role, v.Notifier, c.notifier)
		}
		done(false)
		if got := a.view().Last != nil; got != c.lastRecorded {
			t.Errorf("%s: last recorded = %v, want %v", c.role, got, c.lastRecorded)
		}
	}
}

func TestIsLongPoll(t *testing.T) {
	cases := []struct {
		name, method, path, body string
		want                     bool
	}{
		{"page poll", "GET", "/chat/api/poll", "", true},
		{"chat wait", "POST", "/mcp", `{"method":"tools/call","params":{"name":"chat","arguments":{"wait":55}}}`, true},
		{"job wait", "POST", "/mcp", `{"method": "tools/call", "params": {"name": "job_status", "arguments": {"jobId": "job_1", "wait": 25}}}`, true},
		{"chat say", "POST", "/mcp", `{"method":"tools/call","params":{"name":"chat","arguments":{"say":"hi"}}}`, false},
		{"bash", "POST", "/mcp", `{"method":"tools/call","params":{"name":"bash","arguments":{"command":"sleep 30","wait":1}}}`, false},
		{"list", "POST", "/mcp", `{"method":"tools/list"}`, false},
		{"garbage", "POST", "/mcp", `{{{`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
			if got := isLongPoll(r); got != c.want {
				t.Fatalf("isLongPoll = %v, want %v", got, c.want)
			}
			// The body must still be there for the real handler.
			if rest, _ := readAll(r); rest != c.body {
				t.Fatalf("body after peeking = %q, want %q", rest, c.body)
			}
		})
	}
}

func readAll(r *http.Request) (string, error) {
	var b strings.Builder
	buf := make([]byte, 512)
	for {
		n, err := r.Body.Read(buf)
		b.Write(buf[:n])
		if err != nil {
			return b.String(), nil
		}
	}
}

func TestChatPageIsLocalOnly(t *testing.T) {
	srv, _ := chatServer(t)
	handler := srv.routes(http.NewServeMux())
	cases := []struct {
		name   string
		remote string
		host   string
		header map[string]string
		want   int
	}{
		{"local browser", "127.0.0.1:50000", "127.0.0.1:7676", nil, http.StatusOK},
		{"localhost name", "[::1]:50000", "localhost:7676", nil, http.StatusOK},
		{"ipv6 loopback host", "[::1]:50000", "[::1]:7676", nil, http.StatusOK},
		{"lookalike name", "127.0.0.1:50000", "localhost.evil.example:7676", nil, http.StatusForbidden},
		{"another machine", "192.168.1.20:50000", "127.0.0.1:7676", nil, http.StatusForbidden},
		{"through the tunnel", "127.0.0.1:50000", "127.0.0.1:7676", map[string]string{"Cf-Ray": "abc"}, http.StatusForbidden},
		{"public hostname", "127.0.0.1:50000", "mcp.example.com", nil, http.StatusForbidden},
		{"rebinding name", "127.0.0.1:50000", "evil.example:7676", nil, http.StatusForbidden},
		{"forwarded", "127.0.0.1:50000", "127.0.0.1:7676", map[string]string{"X-Forwarded-For": "1.2.3.4"}, http.StatusForbidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/chat", nil)
			r.RemoteAddr, r.Host = c.remote, c.host
			for k, v := range c.header {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != c.want {
				t.Fatalf("status = %d, want %d: %s", w.Code, c.want, w.Body.String())
			}
			if !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
				t.Errorf("missing CSP: %v", w.Header())
			}
		})
	}
}

// The page shows and hides elements with the hidden attribute; without this
// rule a display rule such as #older's keeps them on screen.
func TestChatStylesKeepHiddenElementsHidden(t *testing.T) {
	css, err := chatUI.ReadFile("chatui/chat.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), "[hidden] { display: none !important; }") {
		t.Fatal("chat.css lets display rules override the hidden attribute: add [hidden] { display: none !important; }")
	}
}

// The hover menu of a message lives inside the bubble. Without its own width
// it shrinks to a short message's bubble, and the bubble's overflow-wrap then
// breaks "Copy" into one letter per line.
func TestChatMessageMenuKeepsItsWidth(t *testing.T) {
	css, err := chatUI.ReadFile("chatui/chat.css")
	if err != nil {
		t.Fatal(err)
	}
	var rule string
	for _, line := range strings.Split(string(css), "\n") {
		if strings.HasPrefix(line, ".actions {") {
			rule = line
			break
		}
	}
	if rule == "" {
		t.Fatal("chat.css has no .actions rule")
	}
	for _, want := range []string{"width: max-content", "white-space: nowrap", "overflow-wrap: normal"} {
		if !strings.Contains(rule, want) {
			t.Errorf(".actions rule lacks %q: %s", want, rule)
		}
	}
}

// A phone's screen holds the header: it wraps to two rows, the search on one
// of its own, and the words that would not fit are a logo, a bell and a dot.
// Without these rules the header is about 620 px wide whatever the screen,
// the page scrolls sideways and the TODO drawer's button is off it.
func TestChatHeaderFitsANarrowScreen(t *testing.T) {
	css, err := chatUI.ReadFile("chatui/chat.css")
	if err != nil {
		t.Fatal(err)
	}
	narrow := cssMedia(t, string(css), "(max-width: 640px)")
	for _, tc := range []struct {
		name, css, selector, want string
	}{
		{"the header wraps", narrow, ".top", "flex-wrap: wrap"},
		{"the search takes a row", narrow, ".search, .search:focus", "flex: 1 0 100%"},
		{"the label hides, still read (the name shows, as the mock's: TODO #1203)", narrow, ".notify .label", "clip-path: inset(50%)"},
		{"a good connection is a dot", narrow, ".pill.ok", "font-size: 0"},
		{"the bell shows", narrow, ".notify .bell", "display: inline"},
		{"a long state cuts with an ellipsis", string(css), ".pill", "text-overflow: ellipsis"},
		{"the composer's field may shrink", string(css), ".compose-row textarea", "min-width: 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rule := cssRule(tc.css, tc.selector); !strings.Contains(rule, tc.want) {
				t.Errorf("%s lacks %q: %q", tc.selector, tc.want, rule)
			}
		})
	}
	page, err := chatUI.ReadFile("chatui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	notify := regexp.MustCompile(`<button id="notify"[^>]*>(.*?)</button>`).FindSubmatch(page)
	if notify == nil || !strings.Contains(string(notify[1]), `class="bell"`) || !strings.Contains(string(notify[1]), `class="label"`) {
		t.Errorf("#notify needs a bell and a label to choose between: %q", notify)
	}
}

// cssMedia is the body of the stylesheet's @media block for query.
func cssMedia(t *testing.T, css, query string) string {
	t.Helper()
	start := strings.Index(css, "@media "+query+" {\n")
	if start < 0 {
		t.Fatalf("chat.css has no @media %s block", query)
	}
	body := css[start:]
	end := strings.Index(body, "\n}\n")
	if end < 0 {
		t.Fatalf("chat.css's @media %s block does not end", query)
	}
	return body[:end]
}

// cssRule is the one-line rule for selector, or "".
func cssRule(css, selector string) string {
	for _, line := range strings.Split(css, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), selector+" {") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// Every text on the page reads in both themes: at least 4.5:1 (WCAG 2) on
// what it is set on, and 3:1 for a focus ring or a dot. The named agents'
// colours are OKLCH at one lightness, so every hue holds too.
func TestChatColorsReadInBothThemes(t *testing.T) {
	css, err := chatUI.ReadFile("chatui/chat.css")
	if err != nil {
		t.Fatal(err)
	}
	script, err := chatUI.ReadFile("chatui/chat.js")
	if err != nil {
		t.Fatal(err)
	}
	light := cssVars(t, string(css), ":root {")
	dark := cssVars(t, string(css), `:root[data-theme="dark"] {`)
	if system := cssVars(t, string(css), `  :root:not([data-theme="light"]) {`); !maps.Equal(dark, system) {
		t.Errorf("the dark theme %v differs from the system's dark %v", dark, system)
	}
	chroma := regexp.MustCompile(`\.tinted \{ --who: oklch\(var\(--who-l\) ([\d.]+) var\(--who-h\)\); \}`).FindStringSubmatch(string(css))
	hueList := regexp.MustCompile(`const hues = \[([\d, ]+)\];`).FindStringSubmatch(string(script))
	if chroma == nil || hueList == nil {
		t.Fatal("chat.css's .tinted rule or chat.js's hues changed shape")
	}
	c, _ := strconv.ParseFloat(chroma[1], 64)
	for theme, vars := range map[string]map[string]string{"light": light, "dark": mergeVars(light, dark)} {
		t.Run(theme, func(t *testing.T) {
			color := func(name string) [3]float64 { return hexColor(t, vars[name]) }
			bg, surface, surface2 := color("bg"), color("surface"), color("surface-2")
			type pair struct {
				what       string
				ink, under [3]float64
				least      float64
			}
			pairs := []pair{
				{"text on the page", color("text"), bg, 4.5},
				{"text on a pill", color("text"), surface2, 4.5},
				{"muted on the page", color("muted"), bg, 4.5},
				{"muted on a panel", color("muted"), surface, 4.5},
				{"muted on a pill or a note", color("muted"), surface2, 4.5},
				{"muted on a quote", color("muted"), color("accent-soft"), 4.5},
				{"a link on the page", color("accent"), bg, 4.5},
				{"a tag in the accent", color("accent"), surface2, 4.5},
				{"a button's label", color("accent-text"), color("accent"), 4.5},
				{"your message", color("mine-text"), color("mine"), 4.5},
				{"connected", color("good"), surface2, 4.5},
				{"a danger button", color("bad"), bg, 4.5},
				{"a danger word on a pill", color("bad"), surface2, 4.5},
				{"a bad pill", color("bad"), mixColor(surface, color("bad"), 0.12), 4.5},
				// The Now column's tags, opaque on the surface, hovered row or not (TODO #1008).
				{"a lane's running tag", color("good"), mixColor(surface, color("good"), 0.12), 4.5},
				{"a train's failed tag", color("bad"), mixColor(surface, color("bad"), 0.12), 4.5},
				{"the lead's tag", color("warn"), mixColor(bg, color("warn"), 0.14), 4.5},
				{"a focus ring", color("accent"), surface, 3},
				{"the connected dot", color("good"), surface, 3},
			}
			l, _ := strconv.ParseFloat(strings.TrimSuffix(vars["who-l"], "%"), 64)
			for _, field := range strings.Split(hueList[1], ",") {
				h, _ := strconv.ParseFloat(strings.TrimSpace(field), 64)
				who := oklchColor(l/100, c, h)
				name := fmt.Sprintf("agent hue %v", h)
				pairs = append(pairs,
					pair{name + " on the page", who, bg, 4.5},
					pair{name + " on a note", who, surface2, 4.5},
					pair{name + " on its tag", who, mixColor(bg, who, 0.12), 4.5})
			}
			for _, p := range pairs {
				if got := contrastRatio(p.ink, p.under); got < p.least {
					t.Errorf("%s: %.2f, needs %v", p.what, got, p.least)
				}
			}
		})
	}
	for _, sel := range []string{".tag.run", ".tag.bad"} {
		if rule := cssRule(string(css), sel); !strings.Contains(rule, "%, var(--surface))") {
			t.Errorf("%s's ground lets a hovered row through (TODO #1008): %q", sel, rule)
		}
	}
	if !strings.Contains(string(css), "::placeholder { color: var(--muted); opacity: 1; }") {
		t.Error("placeholders keep the browser's faint gray: set ::placeholder to var(--muted)")
	}
}

// cssVars reads the custom properties of the block that starts with open.
func cssVars(t *testing.T, css, open string) map[string]string {
	t.Helper()
	start := strings.Index(css, "\n"+open+"\n")
	if start < 0 {
		t.Fatalf("chat.css has no %q block", open)
	}
	body := css[start+len(open)+2:]
	body = body[:strings.Index(body, "}")]
	vars := map[string]string{}
	for _, m := range regexp.MustCompile(`--([\w-]+):\s*([^;]+);`).FindAllStringSubmatch(body, -1) {
		vars[m[1]] = strings.TrimSpace(m[2])
	}
	return vars
}

func mergeVars(base, over map[string]string) map[string]string {
	out := maps.Clone(base)
	maps.Copy(out, over)
	return out
}

// hexColor reads #rrggbb as sRGB channels from 0 to 1.
func hexColor(t *testing.T, s string) [3]float64 {
	t.Helper()
	var r, g, b uint8
	if _, err := fmt.Sscanf(s, "#%02x%02x%02x", &r, &g, &b); err != nil || len(s) != 7 {
		t.Fatalf("not a #rrggbb colour: %q", s)
	}
	return [3]float64{float64(r) / 255, float64(g) / 255, float64(b) / 255}
}

// mixColor is color-mix(in srgb, top share, transparent) over under.
func mixColor(under, top [3]float64, share float64) [3]float64 {
	var out [3]float64
	for i := range out {
		out[i] = under[i] + (top[i]-under[i])*share
	}
	return out
}

func contrastRatio(a, b [3]float64) float64 {
	lum := func(c [3]float64) float64 {
		lin := func(v float64) float64 {
			if v <= 0.04045 {
				return v / 12.92
			}
			return math.Pow((v+0.055)/1.055, 2.4)
		}
		return 0.2126*lin(c[0]) + 0.7152*lin(c[1]) + 0.0722*lin(c[2])
	}
	x, y := lum(a), lum(b)
	return (max(x, y) + 0.05) / (min(x, y) + 0.05)
}

// oklchColor is oklch(l c h) in sRGB, clipped to it.
func oklchColor(l, c, h float64) [3]float64 {
	a, b := c*math.Cos(h*math.Pi/180), c*math.Sin(h*math.Pi/180)
	cube := func(v float64) float64 { return v * v * v }
	lms := [3]float64{
		cube(l + 0.3963377774*a + 0.2158037573*b),
		cube(l - 0.1055613458*a - 0.0638541728*b),
		cube(l - 0.0894841775*a - 1.2914855480*b),
	}
	linear := [3]float64{
		4.0767416621*lms[0] - 3.3077115913*lms[1] + 0.2309699292*lms[2],
		-1.2684380046*lms[0] + 2.6097574011*lms[1] - 0.3413193965*lms[2],
		-0.0041960863*lms[0] - 0.7034186147*lms[1] + 1.7076147010*lms[2],
	}
	var out [3]float64
	for i, v := range linear {
		v = min(max(v, 0), 1)
		if v <= 0.0031308 {
			out[i] = 12.92 * v
		} else {
			out[i] = 1.055*math.Pow(v, 1/2.4) - 0.055
		}
	}
	return out
}

// Everything the pointer does on the page, the keyboard does too: the log
// is one tab stop whose arrows go from message to message, a message's
// actions show while it has the focus, a TODO line opens on Enter, an
// item's text has an Edit button, and the tab lists take their arrows.
// The page's behaviour is the browser's to run; this pins the pieces.
func TestChatPageWorksFromTheKeyboard(t *testing.T) {
	read := func(name string) string {
		data, err := chatUI.ReadFile("chatui/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	script, css, page := read("chat.js"), read("chat.css"), read("index.html")
	for _, tc := range []struct {
		name, in, want string
	}{
		{"a message is in the log's tab order", script, "box.tabIndex = -1;"},
		{"a TODO line too", script, "n.tabIndex = -1;"},
		{"the log keeps one tab stop", script, "function rove(to)"},
		{"its arrows go from message to message", script, "ArrowDown: at + 1, ArrowUp: at - 1, Home: 0, End: items.length - 1"},
		{"a TODO line opens on Enter", script, "e.target.click();"},
		{"an item's text has an Edit button", script, `make("button", null, "Edit")`},
		{"the keys come back after an edit", script, "state.refocus = back;"},
		{"the chat's tabs take arrows", script, `tabKeys($("chatTabs"));`},
		{"the side's tabs take arrows", script, `tabKeys($("sideTabs"));`},
		{"a focused message shows its actions", css, ".msg:focus-within .actions"},
		{"and shows that it has the focus", css, ".msg:focus-visible, .note:focus-visible { outline: 2px solid var(--accent);"},
		{"the scroller is no stop of its own", page, `id="scroll" tabindex="-1"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(tc.in, tc.want) {
				t.Errorf("missing %q", tc.want)
			}
		})
	}
	tabs := regexp.MustCompile(`<button [^>]*role="tab"[^>]*>`).FindAllString(page, -1)
	if len(tabs) != 5 {
		t.Fatalf("found %d tabs, want 5", len(tabs))
	}
	for _, tab := range tabs {
		if !strings.Contains(tab, "aria-controls=") {
			t.Errorf("a tab names no panel: %s", tab)
		}
	}
	if n := strings.Count(page, `role="tabpanel"`); n != 3 {
		t.Errorf("the side has %d tab panels, want 3", n)
	}
}

// A screen reader hears what changed and no more: the activity line ticks
// every second and is not a live region (a change of who is working is said
// once, through #status); the log is role=log, quiet while it is laid out
// again whole; a toast is said through #status; and every button that shows
// an emoji or a cross has a name of words.
func TestChatPageSpeaksOnlyWhatChanged(t *testing.T) {
	read := func(name string) string {
		data, err := chatUI.ReadFile("chatui/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	script, page := read("chat.js"), read("index.html")
	tag := func(id string) string {
		return regexp.MustCompile(`<[a-z]+ id="` + id + `"[^>]*>`).FindString(page)
	}
	if strings.Contains(tag("activity"), "aria-live") {
		t.Errorf("the activity line, redrawn every second, is a live region: %s", tag("activity"))
	}
	if !strings.Contains(tag("log"), `role="log"`) {
		t.Errorf("the log is no role=log: %s", tag("log"))
	}
	if s := tag("status"); !strings.Contains(s, `role="status"`) || !strings.Contains(s, "sr-only") {
		t.Errorf("no hidden status region to speak through: %q", s)
	}
	for _, id := range []string{"clear", "theme", "attach", "sendTodo", "quoteClear", "panelClose"} {
		if !strings.Contains(tag(id), "aria-label=") {
			t.Errorf("#%s is named by its glyph: %s", id, tag(id))
		}
	}
	for _, tc := range []struct{ name, want string }{
		{"a toast is said", "    say(text);\n  }"},
		{"who is working is said when it changes", "if (spoken !== state.spoken) {"},
		{"the log is quiet while laid out again", "quietly(() => layOut());"},
		{"search results too", "quietly(() => {"},
		{"a TODO circle has words", `st.setAttribute("aria-label", st.title);`},
	} {
		if !strings.Contains(script, tc.want) {
			t.Errorf("%s: chat.js lacks %q", tc.name, tc.want)
		}
	}
}

// The small things stay usable: a finger finds every small button (24 px,
// WCAG 2.5.8), motion stops when the system asks for less, the "new
// messages" button stays above the composer however tall it grows, and a
// quote sent as a TODO item is kept in the item's note.
func TestChatPageKeepsSmallThingsUsable(t *testing.T) {
	read := func(name string) string {
		data, err := chatUI.ReadFile("chatui/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	css, page, script := read("chat.css"), read("index.html"), read("chat.js")
	small := cssRule(css, ".actions button, .item-tools button, .item-tools select.give, .root-meta button, .agent-head button, .copy-code")
	if !strings.Contains(small, "min-height: 24px") {
		t.Errorf("the small buttons have no 24 px floor: %q", small)
	}
	if rule := cssRule(css, ".attachment button"); !strings.Contains(rule, "width: 24px; height: 24px") {
		t.Errorf("an attachment's cross is under 24 px: %q", rule)
	}
	if motion := cssMedia(t, css, "(prefers-reduced-motion: reduce)"); !strings.Contains(motion, "animation: none !important") {
		t.Errorf("motion goes on when less is asked for: %q", motion)
	}
	if rule := cssRule(css, ".jump"); !strings.Contains(rule, "position: sticky") {
		t.Errorf("the jump button is not sticky: %q", rule)
	}
	jump, composer := strings.Index(page, `id="jump"`), strings.Index(page, `<form id="composer"`)
	if jump < 0 || composer < jump || !strings.Contains(page[jump:composer], "</div>") {
		t.Error("the jump button is not inside the scrolling log, so it is placed against the composer's foot")
	}
	if !strings.Contains(script, `text = asTodo ? text + "\n\n" + quoted : quoted + "\n\n" + text;`) {
		t.Error("a quote sent as a TODO item is dropped")
	}

	srv, _ := chatServer(t)
	handler := srv.routes(http.NewServeMux())
	r := httptest.NewRequest("POST", "/chat/api/send", strings.NewReader(`{"text":"Fix the header\n\n> the header overflows","asTodo":true}`))
	r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
	for k, v := range map[string]string{"Origin": "http://127.0.0.1:7676", "X-Chat": "1", "Content-Type": "application/json"} {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var sent struct {
		Todo chat.Item `json:"todo"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &sent); err != nil || sent.Todo.Text != "Fix the header" || sent.Todo.Note != "> the header overflows" {
		t.Errorf("sent as a TODO item: %s", w.Body.String())
	}
}

// Every element the script looks up by id is on the page: a renamed id would
// otherwise only show as a broken page in the browser.
func TestChatPageElementsExist(t *testing.T) {
	script, err := chatUI.ReadFile("chatui/chat.js")
	if err != nil {
		t.Fatal(err)
	}
	page, err := chatUI.ReadFile("chatui/index.html")
	if err != nil {
		t.Fatal(err)
	}
	ids := regexp.MustCompile(`\$\("([A-Za-z][\w-]*)"\)`).FindAllStringSubmatch(string(script), -1)
	if len(ids) < 20 {
		t.Fatalf("found only %d element lookups; did the script change its helper?", len(ids))
	}
	for _, m := range ids {
		if !strings.Contains(string(page), `id="`+m[1]+`"`) {
			t.Errorf("chat.js uses #%s, which index.html does not have", m[1])
		}
	}
}

// A write asked for with GET is told the method it takes, as HTTP has it:
// 405 and Allow: POST, not a 403 that reads as a refusal.
func TestChatPageWritesAskForPost(t *testing.T) {
	srv, _ := chatServer(t)
	handler := srv.routes(http.NewServeMux())
	for _, path := range []string{"/chat/api/send", "/chat/api/todo", "/chat/api/agents", "/chat/api/read", "/chat/api/clear", "/chat/api/unsend", "/chat/api/image"} {
		t.Run(path, func(t *testing.T) {
			r := httptest.NewRequest("GET", path, nil)
			r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "POST" {
				t.Errorf("status %d, Allow %q: want 405 and POST", w.Code, w.Header().Get("Allow"))
			}
		})
	}
}

func TestChatPageAPI(t *testing.T) {
	srv, _ := chatServer(t)
	handler := srv.routes(http.NewServeMux())
	do := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	good := map[string]string{"Origin": "http://127.0.0.1:7676", "X-Chat": "1", "Content-Type": "application/json"}

	for name, asset := range map[string]string{"page": "/chat", "script": "/chat/chat.js", "style": "/chat/chat.css"} {
		if w := do("GET", asset, "", nil); w.Code != http.StatusOK || w.Body.Len() == 0 {
			t.Errorf("%s: status %d", name, w.Code)
		}
	}

	refused := []struct {
		name    string
		headers map[string]string
	}{
		{"no origin", map[string]string{"X-Chat": "1", "Content-Type": "application/json"}},
		{"other origin", map[string]string{"Origin": "https://evil.example", "X-Chat": "1", "Content-Type": "application/json"}},
		{"no chat header", map[string]string{"Origin": "http://127.0.0.1:7676", "Content-Type": "application/json"}},
		{"form post", map[string]string{"Origin": "http://127.0.0.1:7676", "X-Chat": "1", "Content-Type": "text/plain"}},
	}
	for _, c := range refused {
		if w := do("POST", "/chat/api/send", `{"text":"x"}`, c.headers); w.Code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", c.name, w.Code)
		}
	}
	if srv.chat.store.LastID("") != 0 {
		t.Fatal("a refused post was stored")
	}

	if w := do("POST", "/chat/api/send", `{"text":"from the page"}`, good); w.Code != http.StatusOK {
		t.Fatalf("send: %d %s", w.Code, w.Body.String())
	}
	_, _ = srv.chat.store.Post(chat.FromAgent, "reply", "mcp", "")

	var poll chatPollAnswer
	w := do("GET", "/chat/api/poll?init=1", "", nil)
	if err := json.Unmarshal(w.Body.Bytes(), &poll); err != nil || len(poll.Messages) != 2 || poll.Epoch == "" {
		t.Fatalf("init poll: %v %s", err, w.Body.String())
	}

	// A poll that is behind answers at once; one that is current waits.
	start := time.Now()
	w = do("GET", "/chat/api/poll?after=1&v=0&wait=5", "", nil)
	if time.Since(start) > 2*time.Second || !strings.Contains(w.Body.String(), "reply") {
		t.Fatalf("catch-up poll took %s: %s", time.Since(start), w.Body.String())
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		time.Sleep(100 * time.Millisecond)
		_, _ = srv.chat.store.Post(chat.FromAgent, "later", "mcp", "")
	}()
	w = do("GET", "/chat/api/poll?after=2&v="+jsonInt(srv.chat.store.Version())+"&wait=10", "", nil)
	wg.Wait()
	if !strings.Contains(w.Body.String(), "later") {
		t.Fatalf("long poll missed the new message: %s", w.Body.String())
	}

	if w := do("POST", "/chat/api/read", `{"upTo":3}`, good); w.Code != http.StatusOK || srv.chat.store.Marks().Read != 3 {
		t.Fatalf("read: %d marks=%+v", w.Code, srv.chat.store.Marks())
	}
	if w := do("GET", "/chat/api/history?before=3&limit=1", "", nil); !strings.Contains(w.Body.String(), "reply") || !strings.Contains(w.Body.String(), `"more":true`) {
		t.Fatalf("history: %s", w.Body.String())
	}
}

// A poll the connection never answers is given up and made again: after a
// tunnel hiccup a fetch hung for minutes with no error, the page "connected"
// while nothing came and the chips ticking every agent into "idle" (TODO
// #587). The page asks for a wait the server keeps to and gives it a margin;
// while out of reach the chips stop and are dimmed, and the first poll after
// does not wait, so the page is back as soon as the server is.
func TestChatPageGivesUpAHungPoll(t *testing.T) {
	read := func(name string) string {
		data, err := chatUI.ReadFile("chatui/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	script, css := read("chat.js"), read("chat.css")
	number := func(name string) int {
		m := regexp.MustCompile(name + ` = (\d+)`).FindStringSubmatch(script)
		if m == nil {
			t.Fatalf("chat.js has no %s = <number>", name)
		}
		n, _ := strconv.Atoi(m[1])
		return n
	}
	wait, grace, body := number("pollWait"), number("pollGrace"), number("bodyGrace")
	if wait < 1 || wait > maxChatPoll {
		t.Errorf("the page asks for a %d s wait; the server keeps 1 to %d s", wait, maxChatPoll)
	}
	if grace < 5000 {
		t.Errorf("a poll is given up %d ms after its wait: too soon for a slow link", grace)
	}
	if body < 30000 {
		t.Errorf("an answer's body is given up after %d ms: the first one is a few hundred KB", body)
	}
	for _, tc := range []struct{ name, want string }{
		{"the poll can be given up", "fetch(url, { cache: \"no-store\", signal: ctl.signal })"},
		{"after its wait and the margin", "setTimeout(() => ctl.abort(), wait * 1000 + pollGrace)"},
		{"back from a failure it does not wait", "const wait = init || state.lostAt ? 0 : pollWait;"},
		{"the wait asked for is that one", "\"&wait=\" + wait"},
		{"the timer goes with the poll", "clearTimeout(timer);"},
		{"the body has a time of its own", "timer = setTimeout(() => ctl.abort(), bodyGrace);"},
		{"the chips stand still at the last answer", "state.lostAt = state.heardAt || now();"},
		{"a poll given up says so", "ctl.signal.aborted ? \"no answer from the server, retrying…\""},
		{"out of reach the strip is dimmed", `$("activity").classList.toggle("stale", !ok);`},
		{"and the Now column", `$("now").classList.toggle("stale", !ok);`},
	} {
		if !strings.Contains(script, tc.want) {
			t.Errorf("%s: chat.js lacks %q", tc.name, tc.want)
		}
	}
	if n := strings.Count(script, "at = shownAt();"); n != 2 {
		t.Errorf("the chips and the Agents tab draw at shownAt(): %d of 2 do", n)
	}
	if rule := cssRule(css, ".activity.stale > *, .now.stale > *"); !strings.Contains(rule, "opacity") {
		t.Errorf("a stale strip is not dimmed: %q", rule)
	}
}

func jsonInt(v int64) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestChatTerminalCommands(t *testing.T) {
	srv, _ := chatServer(t)
	term := &chatTerminal{hub: srv.chat, out: &strings.Builder{}, url: "http://127.0.0.1:7676/chat"}
	cases := []struct {
		input, want string
	}{
		{"hello agent", "[sent #1"},
		{"//etc/hosts is wrong", "[sent #2"},
		{"/pending", "2 message(s) waiting"},
		{"/history 1", "/etc/hosts is wrong"},
		{"/web", "http://127.0.0.1:7676/chat"},
		{"/help", "/history"},
		{"/nope", "Unknown command"},
	}
	for _, c := range cases {
		if got := term.handle(c.input); !strings.Contains(got, c.want) {
			t.Errorf("handle(%q) = %q, want it to contain %q", c.input, got, c.want)
		}
	}
	if msgs, _ := srv.chat.store.After(1, chat.FromUser, 5); len(msgs) != 1 || msgs[0].Text != "/etc/hosts is wrong" {
		t.Errorf("escaped slash message = %+v", msgs)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestChatTerminalPrintsAgentMessages(t *testing.T) {
	srv, _ := chatServer(t)
	out := &syncBuffer{}
	srv.startChatTerminal(strings.NewReader("typed line\n"), out)
	deadline := time.Now().Add(3 * time.Second)
	for srv.chat.store.LastID(chat.FromUser) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	_, _ = srv.chat.store.Post(chat.FromAgent, "build is green", "mcp", "")
	for !strings.Contains(out.String(), "build is green") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	got := out.String()
	if !strings.Contains(got, "build is green") || !strings.Contains(got, "\a") || !strings.Contains(got, "[sent #1") {
		t.Fatalf("terminal output:\n%s", got)
	}
}

func TestChatPageUnsend(t *testing.T) {
	srv, session := chatServer(t)
	handler := srv.routes(http.NewServeMux())
	post := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
		r.Header.Set("Origin", "http://127.0.0.1:7676")
		r.Header.Set("X-Chat", "1")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	slip := postUser(t, srv, "wrong window")
	if w := post("/chat/api/unsend", `{"id":`+jsonInt(slip.ID)+`}`); w.Code != http.StatusOK {
		t.Fatalf("unsend: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(contentText(callTool(t, session, "list_roots", nil, nil)), "wrong window") {
		t.Error("a message taken back reached the agent")
	}
	kept := postUser(t, srv, "this one stays")
	callTool(t, session, "list_roots", nil, nil)
	if w := post("/chat/api/unsend", `{"id":`+jsonInt(kept.ID)+`}`); w.Code != http.StatusBadRequest {
		t.Errorf("a delivered message was taken back: %d", w.Code)
	}
	var poll chatPollAnswer
	r := httptest.NewRequest("GET", "/chat/api/poll?init=1", nil)
	r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	_ = json.Unmarshal(w.Body.Bytes(), &poll)
	if len(poll.Retracted) != 1 || poll.Retracted[0] != slip.ID {
		t.Errorf("poll retracted = %v", poll.Retracted)
	}
}

// Clear empties the chat for the agent and every page and leaves the TODO
// list; pages see the new epoch and reload.
func TestChatPageClear(t *testing.T) {
	srv, session := chatServer(t)
	handler := srv.routes(http.NewServeMux())
	do := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	good := map[string]string{"Origin": "http://127.0.0.1:7676", "X-Chat": "1", "Content-Type": "application/json"}
	postUser(t, srv, "old news")
	if _, err := srv.chat.store.AddTodo(chat.FromUser, "stays on the list", "", ""); err != nil {
		t.Fatal(err)
	}
	epoch := srv.chat.store.Epoch()

	if w := do("POST", "/chat/api/clear", "{}", map[string]string{"X-Chat": "1", "Content-Type": "application/json"}); w.Code != http.StatusForbidden {
		t.Fatalf("a clear without the page's origin: %d", w.Code)
	}
	w := do("POST", "/chat/api/clear", "{}", good)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"cleared":2`) {
		t.Fatalf("clear: %d %s", w.Code, w.Body.String())
	}
	var poll chatPollAnswer
	_ = json.Unmarshal(do("GET", "/chat/api/poll?init=1", "", nil).Body.Bytes(), &poll)
	if len(poll.Messages) != 0 || poll.Epoch == epoch || len(poll.Todos) != 1 {
		t.Errorf("after clear: %d messages, epoch changed %v, %d TODO items", len(poll.Messages), poll.Epoch != epoch, len(poll.Todos))
	}
	if text := contentText(callTool(t, session, "list_roots", nil, nil)); strings.Contains(text, "old news") {
		t.Errorf("a cleared message still reached the agent:\n%s", text)
	}
}

// The terminal asks before it clears.
func TestChatTerminalClear(t *testing.T) {
	srv, _ := chatServer(t)
	term := &chatTerminal{hub: srv.chat, out: &strings.Builder{}, url: "http://127.0.0.1:7676/chat"}
	postUser(t, srv, "one")
	if got := term.handle("/clear"); !strings.Contains(got, "/clear yes") || srv.chat.store.LastID(chat.FromUser) == 0 {
		t.Fatalf("/clear without yes: %q", got)
	}
	if got := term.handle("/clear yes"); !strings.Contains(got, "Cleared 1 message") {
		t.Fatalf("/clear yes: %q", got)
	}
	if msgs, _ := srv.chat.store.Before(0, 5); len(msgs) != 0 {
		t.Errorf("left: %+v", msgs)
	}
}

// server_status counts the user's waiting messages, not ids.
func TestChatWaitingCountsUserMessages(t *testing.T) {
	srv, _ := chatServer(t)
	postUser(t, srv, "one")
	if _, err := srv.chat.store.Post(chat.FromAgent, "busy", "test", ""); err != nil {
		t.Fatal(err)
	}
	last := postUser(t, srv, "two")
	if got := srv.chatWaiting(); got != 2 {
		t.Errorf("waiting = %d, want 2", got)
	}
	srv.chat.store.Mark(chat.MarkDelivered, 1)
	if got := srv.chatWaiting(); got != 1 {
		t.Errorf("after the first: waiting = %d, want 1", got)
	}
	srv.chat.store.Mark(chat.MarkDelivered, last.ID)
	if got := srv.chatWaiting(); got != 0 {
		t.Errorf("after all: waiting = %d, want 0", got)
	}
}

func TestChatPageSearch(t *testing.T) {
	srv, _ := chatServer(t)
	handler := srv.routes(http.NewServeMux())
	postUser(t, srv, "the drop cap is wrong")
	postUser(t, srv, "nothing to see")
	r := httptest.NewRequest("GET", "/chat/api/search?q=DROP+cap", nil)
	r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var got struct {
		Messages []chat.Message `json:"messages"`
		Total    int            `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Total != 1 || got.Messages[0].Text != "the drop cap is wrong" {
		t.Fatalf("search: %v %s", err, w.Body.String())
	}
}
