package server

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	"mcp_coder/internal/chat"
	"mcp_coder/internal/chatauth"
	"mcp_coder/internal/redact"
	"mcp_coder/internal/tools"
	"mcp_coder/internal/workspace"
)

// The chat page is served to the person at this machine. It has no token, so
// the guard below refuses anything that did not come straight from a local
// browser: the tunnel also connects from loopback, which is why its headers
// and the public hostname are refused as well. A phone signs in on the local
// network only, through the LAN listener (chatlan.go, TODO #1001).

//go:embed chatui
var chatUI embed.FS

const (
	chatPath = "/chat"
	// maxChatPoll bounds one long poll from the page.
	maxChatPoll = 30
	// chatInitial is how many messages the page loads first.
	chatInitial = 100
)

// proxyHeaders mark a request that came through a proxy or the tunnel.
var proxyHeaders = []string{
	"Cf-Connecting-Ip", "Cf-Ray", "Cf-Visitor", "Cf-Ipcountry", "Cdn-Loop",
	"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip", "Forwarded",
}

// chatRoutes are the page's API, by method and path below /chat; a path ending
// in / takes a name after it. The handler serves only these (404 for another
// path, 405 for another method), and the guard tests walk this list
// (chatguard_test.go), so a new route cannot slip past them (TODO #350).
var chatRoutes = []string{
	"GET /api/poll",
	"GET /api/history",
	"GET /api/search",
	"GET /api/roots",
	"POST /api/roots",
	"GET /api/image/",
	"HEAD /api/image/",
	"POST /api/image",
	"POST /api/send",
	"POST /api/unsend",
	"POST /api/clear",
	"POST /api/todo",
	"POST /api/agents",
	// The user's stop for the day, and resume (day.go, TODO #373).
	"POST /api/day",
	"POST /api/read",
	// Signing in from outside (chatremote.go, TODO #336).
	"GET /api/session",
	"POST /api/login",
	"POST /api/logout",
	"GET /api/sessions",
	"POST /api/sessions",
	// The chat password set from the page at the PC (TODO #1001 N10).
	"POST /api/password",
}

// chatRouteMethods are the methods chatRoutes allow on rest; none for a path
// they do not name.
func chatRouteMethods(rest string) []string {
	var methods []string
	for _, route := range chatRoutes {
		method, path, _ := strings.Cut(route, " ")
		named := strings.HasSuffix(path, "/") && len(rest) > len(path) && strings.HasPrefix(rest, path)
		if rest == path || named {
			methods = append(methods, method)
		}
	}
	return methods
}

// routes puts the chat page beside the token-protected endpoints.
func (s *Server) routes(protected http.Handler) http.Handler {
	root := http.NewServeMux()
	chatHandler := s.chatWeb()
	root.Handle(chatPath, chatHandler)
	root.Handle(chatPath+"/", chatHandler)
	root.Handle("/", s.hostGuard(s.authMiddleware(protected)))
	return root
}

// openChat opens the chat log and moves notes left in the old hint inbox into
// it. A chat that cannot open is reported and left off; tools still work.
func (s *Server) openChat() {
	dir := filepath.Join(s.cfg.StateDir, "chat")
	store, err := chat.Open(dir)
	if err != nil {
		log.Warn().Err(err).Str("dir", dir).Msg("chat_unavailable")
		return
	}
	if n := store.ImportHints(chat.LegacyHintDir()); n > 0 {
		log.Info().Int("count", n).Msg("chat_imported_hints")
	}
	if n := store.Skipped(); n > 0 {
		log.Warn().Int("lines", n).Str("file", store.Path()).Msg("chat_skipped_damaged_lines")
	}
	s.chat = newChatHub(store)
	// Signing in from outside needs its sessions file; without it the chat
	// stays at this machine.
	if remote, err := newRemoteChat(s.cfg.ConfigDir, s.cfg.StateDir, time.Now); err != nil {
		log.Warn().Err(err).Msg("chat_remote_unavailable")
	} else {
		s.remote = remote
		// Sessions from the tunnel's days are never valid on the LAN (TODO #1005).
		if n := remote.sessions.EndWhere(func(x chatauth.Session) bool { return x.Mode == "" }); n > 0 {
			log.Info().Int("count", n).Msg("chat_remote_tunnel_sessions_ended")
		}
		remote.tellSecretChanges(s.chat, s.registerSecrets)
		s.watchSecrets()
		s.watchLAN() // the chat on the local network (TODO #1001)
	}
	s.registerSecrets()
	// A job that ends wakes a chat wait: an agent waits for a message or its
	// build in one call.
	tools.SetJobEndHook(store.Touch)
	// The lead and its helper may stop any agent's job: a build that runs
	// the machine out of memory while its owner is busy. Who calls is the
	// chat identity its key or tagged workspaceId proves, not CallerID: a
	// client that never joined gets that from its own clientInfo name, so
	// one calling itself "Zeus" was the lead (TODO #61).
	tools.SetJobOverseer(func(ctx context.Context) bool {
		cc, ok := chatCallFrom(ctx)
		if !ok || cc.who() == "" {
			return false
		}
		return strings.EqualFold(cc.who(), store.Lead()) || strings.EqualFold(cc.who(), store.Helper())
	})
	s.watchDay()
	tools.SetUserInterrupt(func(ctx context.Context) <-chan struct{} {
		cc, ok := chatCallFrom(ctx)
		if !ok {
			return nil
		}
		return store.UserSignal(ctx, cc.who(), cc.since)
	})
}

func (s *Server) closeChat() {
	if s.chat != nil {
		s.closeLAN()
		s.stopWatchingDay()
		tools.SetJobEndHook(nil)
		tools.SetJobOverseer(nil)
		tools.SetUserInterrupt(nil)
		_ = s.chat.store.Close()
	}
}

// chatURL is where the page is reachable from this machine.
func (s *Server) chatURL() string {
	return s.localBase() + chatPath
}

// localBase is the server's address for a client on this machine: 0.0.0.0
// or :: is where it listens, not an address to connect to.
func (s *Server) localBase() string {
	host := s.cfg.Host
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(s.cfg.Port))
}

func (s *Server) chatSummary() string {
	if s.chat == nil {
		return "unavailable (see the log)"
	}
	return s.chatURL() + ", or type here and press enter; /help for more"
}

// chatWaiting counts user messages no agent has received yet.
func (s *Server) chatWaiting() int64 {
	if s.chat == nil {
		return 0
	}
	return int64(s.chat.store.Waiting())
}

// isLongPoll reports whether a request waits on purpose: the page's poll, a
// chat wait, or a job_status wait.
func isLongPoll(r *http.Request) bool {
	if r.URL.Path == chatPath+"/api/poll" {
		return true
	}
	if r.Method != http.MethodPost || r.URL.Path != "/mcp" || r.Body == nil || r.ContentLength > 64<<10 {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), r.Body))
	if err != nil || len(body) > 64<<10 {
		return false
	}
	var msg struct {
		Method string `json:"method"`
		Params struct {
			Name      string                     `json:"name"`
			Arguments map[string]json.RawMessage `json:"arguments"`
		} `json:"params"`
	}
	if json.Unmarshal(body, &msg) != nil || msg.Method != "tools/call" {
		return false
	}
	_, waits := msg.Params.Arguments["wait"]
	return waits && (msg.Params.Name == "chat" || msg.Params.Name == "job_status")
}

// localRequest explains why a request may not use the chat, or returns nil.
func localRequest(r *http.Request) error {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return errors.New("the chat is only served to this machine")
	}
	for _, header := range proxyHeaders {
		if r.Header.Get(header) != "" {
			return errors.New("the chat is not served through the tunnel or a proxy")
		}
	}
	name := r.Host
	if h, _, err := net.SplitHostPort(r.Host); err == nil {
		name = h
	}
	name = strings.Trim(name, "[]")
	if ip := net.ParseIP(name); !strings.EqualFold(name, "localhost") && (ip == nil || !ip.IsLoopback()) {
		return errors.New("open the chat at 127.0.0.1 or localhost")
	}
	return nil
}

// sameOriginPost refuses a write that a web page elsewhere could have sent: it
// must come from the page's own origin, http://<Host> at the PC and
// https://<the tunnel's name> from outside (webCallOf).
func sameOriginPost(r *http.Request) error {
	if origin := r.Header.Get("Origin"); origin != webCallOf(r).origin {
		return errors.New("cross-origin request refused")
	}
	if r.Header.Get("X-Chat") != "1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		return errors.New("missing chat headers")
	}
	return nil
}

func (s *Server) chatWeb() http.Handler { return s.chatWebFor(s.chatAccessOf) }

// chatWebFor is the chat page and its API behind the guard access (the PC's,
// chatAccessOf; the LAN's, lanAccessOf: TODO #1001).
func (s *Server) chatWebFor(access func(*http.Request) (webCall, error)) http.Handler {
	assets, _ := fs.Sub(chatUI, "chatui")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data: blob:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		call, err := access(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		if call.access == accessRemote && !call.plain && !call.lan {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		r = keepRemoteContext(r, call)

		rest := strings.TrimPrefix(r.URL.Path, chatPath)
		if !strings.HasPrefix(rest, "/api/") {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			name := strings.TrimPrefix(rest, "/")
			if name == "" {
				name = "index.html"
			}
			if strings.Contains(name, "/") {
				http.NotFound(w, r)
				return
			}
			http.ServeFileFS(w, r, assets, name)
			return
		}

		hub := s.chat
		if hub == nil {
			http.Error(w, "chat is unavailable: its log could not be opened (see the server log)", http.StatusServiceUnavailable)
			return
		}
		methods := chatRouteMethods(rest)
		if len(methods) == 0 {
			http.NotFound(w, r)
			return
		}
		if !slices.Contains(methods, r.Method) {
			w.Header().Set("Allow", strings.Join(methods, ", "))
			http.Error(w, "use "+strings.Join(methods, " or "), http.StatusMethodNotAllowed)
			return
		}
		if call.access == accessRemote && !s.remoteAPI(w, r, rest, call) {
			return
		}
		if name, ok := strings.CutPrefix(rest, "/api/image/"); ok {
			chatImage(w, r, hub, name)
			return
		}
		switch rest {
		case "/api/image":
			chatUpload(w, r, hub)
		case "/api/poll":
			s.chatPoll(w, r, hub)
		case "/api/history":
			before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			msgs, more := hub.store.Before(before, min(max(limit, 1), 200))
			writeJSON(w, map[string]any{"messages": servedMessages(msgs), "more": more})
		case "/api/send":
			var body struct {
				Text   string `json:"text"`
				AsTodo bool   `json:"asTodo"`
				// To is an agent's name or all; empty is the default (the
				// lead, or every agent when there is none).
				To string `json:"to"`
				// Images names pictures uploaded before (/api/image).
				Images []string `json:"images"`
			}
			if !readChatPost(w, r, &body) {
				return
			}
			if body.AsTodo && len(body.Images) > 0 {
				http.Error(w, "images go with a message, not a TODO item", http.StatusBadRequest)
				return
			}
			if body.AsTodo {
				// A request sent as a TODO item is told in the chat by the
				// list itself; a long one keeps its first line as the item
				// and the rest as its note. Sent to an agent, it is given
				// to that agent.
				first, rest, _ := strings.Cut(strings.TrimSpace(body.Text), "\n")
				owner := strings.TrimSpace(body.To)
				if strings.EqualFold(owner, chat.ToAll) {
					owner = ""
				}
				item, err := hub.store.AddTodoFor(chat.FromUser, first, "", rest, owner)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				writeJSON(w, map[string]any{"todo": item})
				return
			}
			m, err := hub.store.PostImages(chat.FromUser, body.Text, "web", "", body.To, body.Images)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeJSON(w, map[string]any{"message": servedMessages([]chat.Message{m})[0]})
		case "/api/search":
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			q := r.URL.Query().Get("q")
			msgs, total := hub.store.Search(q, min(max(limit, 1), 200))
			served, dropped := servedMatches(msgs, q)
			if dropped > 0 {
				// Past the page the store's count can't be told apart from a
				// masked secret's matches: the page's own count then (Iris).
				total = len(served)
			}
			writeJSON(w, map[string]any{"messages": served, "total": total})
		case "/api/unsend":
			var body struct {
				ID int64 `json:"id"`
			}
			if !readChatPost(w, r, &body) {
				return
			}
			if _, err := hub.store.Retract(body.ID); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			writeJSON(w, map[string]any{"retracted": body.ID})
		case "/api/clear":
			var body struct{}
			if !readChatPost(w, r, &body) {
				return
			}
			n, err := hub.store.Clear()
			if err != nil {
				http.Error(w, "not cleared: "+err.Error(), http.StatusInternalServerError)
				return
			}
			writeJSON(w, map[string]any{"cleared": n})
		case "/api/todo":
			s.chatTodo(w, r, hub)
		case "/api/agents":
			chatAgents(w, r, hub)
		case "/api/day":
			s.chatDay(w, r)
		case "/api/roots":
			s.chatRoots(w, r)
		case "/api/session":
			// At the PC no one signs in.
			writeJSON(w, map[string]any{"remote": false, "signedIn": true})
		case "/api/login", "/api/logout":
			var body struct{}
			if !readChatPost(w, r, &body) {
				return
			}
			http.Error(w, "at the PC no one signs in", http.StatusBadRequest)
		case "/api/sessions":
			s.chatSessions(w, r)
		case "/api/password":
			s.chatPassword(w, r)
		case "/api/read":
			var body struct {
				UpTo int64 `json:"upTo"`
			}
			if !readChatPost(w, r, &body) {
				return
			}
			hub.store.Mark(chat.MarkRead, body.UpTo)
			writeJSON(w, map[string]any{"marks": hub.store.PageTicks()})
		default:
			http.NotFound(w, r)
		}
	})
}

type chatPollAnswer struct {
	Epoch    string               `json:"epoch"`
	Version  int64                `json:"v"`
	Messages []chat.Message       `json:"messages"`
	More     bool                 `json:"more,omitempty"`
	Marks    chat.Ticks           `json:"marks"`
	Activity activityView         `json:"activity"`
	Todos    []chat.Item          `json:"todos"`
	Roots    []workspace.RootInfo `json:"roots"`
	// Agents are the named agents of the room, the lead marked, each with
	// its role and the item it works on (TODO #1003).
	Agents []agentChip `json:"agents"`
	// Retracted names messages the user took back, for pages showing them.
	Retracted []int64 `json:"retracted,omitempty"`
	// AckedBy names, per message, the agents that acknowledged it (TODO #865).
	AckedBy map[int64][]string `json:"ackedBy,omitempty"`
	Now     time.Time          `json:"now"`
	// Day is a stopped day, or names signed off and not yet taken back.
	Day *dayView `json:"day,omitempty"`
}

// agentChip is an agent as the page's chips show it: role "lead" or
// "agent", and Item the TODO item it works on ("#1003": the lowest-numbered
// one in work given to it), empty with none.
type agentChip struct {
	chat.Agent
	Role string `json:"role"`
	Item string `json:"item,omitempty"`
}

// agentChips are agents with their roles and items, from todos.
func agentChips(agents []chat.Agent, todos []chat.Item) []agentChip {
	out := make([]agentChip, 0, len(agents))
	for _, a := range agents {
		c := agentChip{Agent: a, Role: "agent"}
		if a.Lead {
			c.Role = "lead"
		}
		for _, t := range todos { // id order: the first is the lowest
			if t.Status == "working" && strings.EqualFold(t.Owner, a.Name) {
				c.Item = fmt.Sprintf("#%d", t.ID)
				break
			}
		}
		out = append(out, c)
	}
	return out
}

// servedMessages are msgs as the page gets them: copies whose text has the
// server's own secret values masked (redact.Known), so a token pasted into a
// message never reaches a browser, the phone's least of all (TODO #1017).
// The log keeps what was written. Never nil: the page reads [] for none.
func servedMessages(msgs []chat.Message) []chat.Message {
	out := make([]chat.Message, len(msgs))
	for i, m := range msgs {
		m.Text = redact.Known(m.Text)
		out[i] = m
	}
	return out
}

// servedMatches are a search's results as servedMessages gives them, less
// those that match only through a masked secret: a query must find its words
// in the text the page sees, or the search tells a secret's prefix apart
// (Iris n1 on #1017). dropped is how many went.
func servedMatches(msgs []chat.Message, query string) (served []chat.Message, dropped int) {
	words := strings.Fields(strings.ToLower(query))
	for _, m := range servedMessages(msgs) {
		text := strings.ToLower(m.Text)
		all := true
		for _, word := range words {
			all = all && strings.Contains(text, word)
		}
		if all {
			served = append(served, m)
		} else {
			dropped++
		}
	}
	if served == nil {
		served = []chat.Message{}
	}
	return served, dropped
}

// servedTodo is item with its text and note masked as servedMessages masks
// a message's (Iris m1 on #1017).
func servedTodo(item chat.Item) chat.Item {
	item.Text, item.Note = redact.Known(item.Text), redact.Known(item.Note)
	return item
}

// servedTodos are items as servedTodo gives them. Never nil.
func servedTodos(items []chat.Item) []chat.Item {
	out := make([]chat.Item, len(items))
	for i, item := range items {
		out[i] = servedTodo(item)
	}
	return out
}

// chatTodo changes the TODO list for the page: add, set or del.
func (s *Server) chatTodo(w http.ResponseWriter, r *http.Request, hub *chatHub) {
	var body struct {
		Op     string  `json:"op"`
		ID     int64   `json:"id"`
		Text   *string `json:"text"`
		Status *string `json:"status"`
		Note   *string `json:"note"`
		Owner  *string `json:"owner"`
		// From is the message an item came from (→ TODO on a message).
		From *int64 `json:"from"`
		// Side marks a side item or not (TODO #153).
		Side *bool `json:"side"`
	}
	if !readChatPost(w, r, &body) {
		return
	}
	var (
		item chat.Item
		err  error
	)
	switch body.Op {
	case "add":
		text, status, note := "", "", ""
		if body.Text != nil {
			text = *body.Text
		}
		if body.Status != nil {
			status = *body.Status
		}
		if body.Note != nil {
			note = *body.Note
		}
		from := int64(0)
		if body.From != nil {
			from = *body.From
		}
		item, err = hub.store.AddTodoFrom(chat.FromUser, text, status, note, "", from)
	case "set":
		item, _, err = hub.store.ChangeTodo(chat.FromUser, body.ID, chat.Change{Text: body.Text, Status: body.Status, Note: body.Note, Owner: body.Owner, From: body.From, Side: body.Side})
	case "del":
		item, err = hub.store.DeleteTodo(chat.FromUser, body.ID)
	default:
		err = fmt.Errorf("unknown op %q: use add, set or del", body.Op)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"todo": servedTodo(item), "todos": servedTodos(hub.store.Todos())})
}

// chatImage serves an image a message carries. Its name is its content, so it
// never changes and the browser may keep it.
func chatImage(w http.ResponseWriter, r *http.Request, hub *chatHub, name string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	data, kind, err := hub.store.ImageData(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	_, _ = w.Write(data)
}

// chatUpload keeps an image the page sends ahead of the message that shows it:
// the body is the image itself, under the same guards as every write.
func chatUpload(w http.ResponseWriter, r *http.Request, hub *chatHub) {
	switch {
	case !postOnly(w, r):
		return
	case r.Header.Get("Origin") != webCallOf(r).origin:
		http.Error(w, "cross-origin request refused", http.StatusForbidden)
		return
	case r.Header.Get("X-Chat") != "1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "image/"):
		http.Error(w, "missing chat headers", http.StatusForbidden)
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, chat.MaxImage+1))
	if err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	img, err := hub.store.SaveImage(data)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"image": img})
}

// chatAgents changes the room for the page: op "lead" makes the agent called
// name the lead (an empty name: none), "helper" its helper (empty: none),
// "remove" takes it out of the chat.
func chatAgents(w http.ResponseWriter, r *http.Request, hub *chatHub) {
	var body struct {
		Op   string `json:"op"`
		Name string `json:"name"`
	}
	if !readChatPost(w, r, &body) {
		return
	}
	var err error
	switch body.Op {
	case "lead":
		err = hub.store.SetLead(strings.TrimSpace(body.Name))
	case "helper":
		err = hub.store.SetHelper(strings.TrimSpace(body.Name))
	case "remove":
		err = hub.store.RemoveAgent(strings.TrimSpace(body.Name))
	default:
		err = fmt.Errorf("unknown op %q: use lead, helper or remove", body.Op)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"agents": hub.store.Agents()})
}

// chatRoots lists the allowed roots, or adds or removes one.
func (s *Server) chatRoots(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, map[string]any{"roots": s.describeRootsNow()})
		return
	}
	var body struct {
		Add    string `json:"add"`
		Remove string `json:"remove"`
	}
	if !readChatPost(w, r, &body) {
		return
	}
	if _, err := s.changeRoots(body.Add, body.Remove); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// Activity and listings follow; wake every page.
	if s.chat != nil {
		s.chat.store.Touch()
	}
	writeJSON(w, map[string]any{"roots": s.describeRootsNow()})
}

// chatPoll answers at once on the first load, and otherwise when anything
// changes or the wait runs out.
func (s *Server) chatPoll(w http.ResponseWriter, r *http.Request, hub *chatHub) {
	q := r.URL.Query()
	after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
	seen, err := strconv.ParseInt(q.Get("v"), 10, 64)
	if err != nil {
		seen = -1
	}
	wait, err := strconv.Atoi(q.Get("wait"))
	if err != nil {
		wait = 25
	}
	wait = min(max(wait, 0), maxChatPoll)

	var msgs []chat.Message
	more := false
	if q.Get("init") == "1" {
		msgs, more = hub.store.Before(0, chatInitial)
	} else {
		if wait > 0 {
			hub.store.WaitFor(r.Context(), time.Duration(wait)*time.Second, func() bool {
				return hub.store.Version() != seen || hub.store.LastID("") > after
			})
		}
		msgs, more = hub.store.After(after, "", 500)
	}
	todos := hub.store.Todos()
	if todos == nil {
		todos = []chat.Item{}
	}
	act := hub.act.view()
	act.Waiting = hub.waiting(time.Now())
	act.Free = hub.free(time.Now())
	act.Tunnel = s.tunnelPageView()
	writeJSON(w, chatPollAnswer{
		Epoch:     hub.store.Epoch(),
		Version:   hub.store.Version(),
		Messages:  servedMessages(msgs),
		More:      more,
		Marks:     hub.store.PageTicks(),
		Activity:  act,
		Todos:     servedTodos(todos),
		Roots:     s.describeRootsNow(),
		Agents:    agentChips(hub.store.Agents(), todos),
		Retracted: hub.store.Retracted(),
		AckedBy:   hub.store.AckedByAll(),
		Now:       time.Now().UTC(),
		Day:       s.dayView(),
	})
}

// postOnly answers a request that is not a POST with 405 and the method to
// use; it reports whether the request is a POST.
func postOnly(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodPost {
		return true
	}
	w.Header().Set("Allow", http.MethodPost)
	http.Error(w, "use POST", http.StatusMethodNotAllowed)
	return false
}

func readChatPost(w http.ResponseWriter, r *http.Request, into any) bool {
	if !postOnly(w, r) {
		return false
	}
	if err := sameOriginPost(r); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return false
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, chat.MaxText*8))
	if err := dec.Decode(into); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}
