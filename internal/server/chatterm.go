package server

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"mcp_coder/internal/chat"
	"mcp_coder/internal/ui"
)

// The server terminal is a chat client too: a typed line is a message to the
// agent, and the agent's messages are printed here, with a bell, as they come.

// startChatTerminal reads typed lines from in and prints agent messages to out.
func (s *Server) startChatTerminal(in io.Reader, out io.Writer) {
	hub := s.chat
	if hub == nil || out == nil {
		return
	}
	term := &chatTerminal{hub: hub, out: out, url: s.chatURL(), server: s}
	// Where the loop starts is read here, not in it: a message posted while
	// the goroutine was still starting would otherwise count as shown.
	go term.printLoop(context.Background(), hub.store.LastID(""), hub.store.PageMarks().Seen)
	if in != nil {
		go term.readLoop(in)
	}
}

type chatTerminal struct {
	hub *chatHub
	out io.Writer
	url string
	mu  sync.Mutex
	// server changes the roots for /roots; nil leaves the command out.
	server *Server
}

// println prints text as the terminal can show it: an escape sequence in a
// message (an agent's, or one it relayed from a README or a web page) is
// shown, not run (ui.Printable).
func (t *chatTerminal) println(text string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, _ = fmt.Fprintln(t.out, ui.Printable(text))
}

// ring sounds the terminal's bell.
func (t *chatTerminal) ring() {
	t.mu.Lock()
	defer t.mu.Unlock()
	_, _ = fmt.Fprint(t.out, "\a")
}

// printLoop shows agent messages past shown and says when the agent has seen
// the user's past seen.
func (t *chatTerminal) printLoop(ctx context.Context, shown, seen int64) {
	store := t.hub.store
	for !store.Closed() {
		changed := store.Changed()
		// The newest id is read before the messages: one posted while these
		// print is the next round's. Read after, it moved shown past that
		// message, which the terminal then never showed (TODO #134).
		upTo := store.LastID("")
		msgs, more := store.After(shown, chat.FromAgent, 50)
		for _, m := range msgs {
			if m.ID > upTo {
				more = false // the rest came meanwhile
				break
			}
			shown = m.ID
			switch m.Kind {
			case chat.KindTodo:
				// A change to the list is news, not a message to answer.
				t.println("  [TODO list] " + m.Text)
				continue
			case chat.KindRoom:
				t.println("  [room] " + m.Text)
				continue
			}
			if m.To == "" {
				// For the user: an aside between agents rings nothing.
				t.ring()
			}
			t.println(formatTerminalMessage(m))
		}
		if !more {
			shown = max(shown, upTo) // the user's own messages are past too
		}
		if marks := store.PageMarks(); marks.Seen > seen {
			seen = marks.Seen
			t.println(fmt.Sprintf("  [the agent has seen your message #%d]", seen))
		}
		if more {
			continue // the next page
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
	}
}

// formatTerminalMessage frames an agent's message with who wrote it, to whom
// when that is not the user, its id and its time.
func formatTerminalMessage(m chat.Message) string {
	who := "agent"
	if m.Agent != "" && m.Via == "mcp" {
		who = m.Agent
	}
	if m.To != "" {
		who += " to " + m.To
	}
	return fmt.Sprintf("\n--- %s #%d, %s ---\n%s\n---", who, m.ID, m.At.Local().Format("15:04"), m.Text)
}

// readLoop turns typed lines into messages. A line ending in a backslash
// continues on the next one.
func (t *chatTerminal) readLoop(in io.Reader) {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 4096), chat.MaxText+1024)
	var pending []string
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if strings.HasSuffix(line, "\\") {
			pending = append(pending, strings.TrimSuffix(line, "\\"))
			continue
		}
		pending = append(pending, line)
		text := strings.Join(pending, "\n")
		pending = nil
		if strings.TrimSpace(text) == "" {
			continue
		}
		t.println(t.handle(text))
	}
}

// todo runs /todo: the list, or one change to it.
func (t *chatTerminal) todo(arg string) string {
	store := t.hub.store
	verb, rest, _ := strings.Cut(strings.TrimSpace(arg), " ")
	rest = strings.TrimSpace(rest)
	id, idErr := strconv.ParseInt(strings.TrimPrefix(rest, "#"), 10, 64)
	status := map[string]string{"work": chat.StatusWorking, "working": chat.StatusWorking,
		"done": chat.StatusDone, "finish": chat.StatusDone, "pending": chat.StatusPending}
	switch {
	case verb == "":
		return formatTodos(store.Todos(), true, "")
	case verb == "add":
		item, err := store.AddTodo(chat.FromUser, rest, "", "")
		if err != nil {
			return "Not added: " + err.Error()
		}
		return fmt.Sprintf("  [added TODO #%d; the agent hears of it with its next call]", item.ID)
	case status[verb] != "" && idErr == nil:
		s := status[verb]
		item, _, err := store.ChangeTodo(chat.FromUser, id, chat.Change{Status: &s})
		if err != nil {
			return "Not changed: " + err.Error()
		}
		return fmt.Sprintf("  [TODO #%d is %s]", item.ID, chat.StatusLabel(item.Status))
	case (verb == "del" || verb == "delete" || verb == "rm") && idErr == nil:
		if _, err := store.DeleteTodo(chat.FromUser, id); err != nil {
			return "Not deleted: " + err.Error()
		}
		return fmt.Sprintf("  [deleted TODO #%d]", id)
	}
	return "Use /todo, /todo add TEXT, /todo work N, /todo done N, /todo pending N or /todo del N."
}

// roots runs /roots: the list, or one change to it.
func (t *chatTerminal) roots(arg string) string {
	if t.server == nil {
		return "The roots cannot be changed from here."
	}
	verb, path, _ := strings.Cut(strings.TrimSpace(arg), " ")
	var err error
	switch verb {
	case "":
	case "add":
		_, err = t.server.changeRoots(path, "")
	case "remove", "rm", "del":
		_, err = t.server.changeRoots("", path)
	default:
		return "Use /roots, /roots add PATH or /roots remove PATH."
	}
	var b strings.Builder
	if err != nil {
		b.WriteString("Not changed: " + err.Error() + "\n")
	}
	b.WriteString("Allowed roots:")
	for _, root := range t.server.describeRootsNow() {
		fmt.Fprintf(&b, "\n  %s", root.Path)
		if root.IsDefault {
			b.WriteString("  (default)")
		}
		if !root.Exists {
			b.WriteString("  (missing)")
		}
	}
	return b.String()
}

// handle runs one typed entry and returns what to print back.
func (t *chatTerminal) handle(text string) string {
	store := t.hub.store
	trimmed := strings.TrimSpace(text)
	command, arg, _ := strings.Cut(trimmed, " ")
	if !strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "//") {
		if strings.HasPrefix(trimmed, "//") {
			text = strings.TrimPrefix(trimmed, "/")
		}
		m, err := store.Post(chat.FromUser, text, "terminal", "")
		if err != nil {
			return "Not sent: " + err.Error()
		}
		// Typing here means the user is at the screen and has read the agent.
		store.Mark(chat.MarkRead, store.LastID(chat.FromAgent))
		return fmt.Sprintf("  [sent #%d; the agent gets it with its next call]", m.ID)
	}
	switch command {
	case "/help", "/?":
		// Within 80 columns, like every screen of this program.
		return strings.Join([]string{
			"Type a message and press enter to send it to the agent; end a line with \\",
			"to go on to the next.",
			"  /history [n]  the last n messages (10)",
			"  /pending      your messages the agent has not received yet",
			"  /todo         the TODO list; /todo add TEXT, /todo work N, /todo done N,",
			"                /todo pending N and /todo del N change it",
			"  /roots        the allowed roots; /roots add PATH, /roots remove PATH",
			"  /clear        delete every message (asks first); the TODO list stays",
			"  /web          the chat page's address: " + t.url,
			"  //text        send a message that starts with a slash",
		}, "\n")
	case "/todo":
		return t.todo(arg)
	case "/roots":
		return t.roots(arg)
	case "/history", "/log":
		n, err := strconv.Atoi(strings.TrimSpace(arg))
		if err != nil || n <= 0 {
			n = 10
		}
		msgs, more := store.Before(0, min(n, 200))
		return formatHistory(msgs, more, store.Marks())
	case "/pending":
		// As the page counts them: past the cursor, less what reached an
		// agent on its own; a TODO or room notice waits for nobody.
		ticks := store.PageTicks()
		reached := make(map[int64]bool, len(ticks.Reached))
		for _, id := range ticks.Reached {
			reached[id] = true
		}
		after, _ := store.After(ticks.Delivered, chat.FromUser, 50)
		var msgs []chat.Message
		for _, m := range after {
			if m.Kind == "" && !reached[m.ID] {
				msgs = append(msgs, m)
			}
		}
		if len(msgs) == 0 {
			return "Nothing waiting: the agent has received every message."
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%d message(s) waiting for the agent's next call:", len(msgs))
		for _, m := range msgs {
			fmt.Fprintf(&b, "\n  #%d (%s ago) %s", m.ID, chatAge(time.Since(m.At)), clipLine(m.Text, 100))
		}
		return b.String()
	case "/clear":
		if strings.TrimSpace(arg) != "yes" {
			return "This deletes every message in the chat, also those the agent has not received; the TODO list stays. Type /clear yes to do it."
		}
		n, err := store.Clear()
		if err != nil {
			return "Not cleared: " + err.Error()
		}
		return fmt.Sprintf("Cleared %d message(s). The TODO list stays.", n)
	case "/web":
		return "Chat page: " + t.url
	default:
		return fmt.Sprintf("Unknown command %q; /help lists them, and //text sends text starting with a slash.", command)
	}
}
