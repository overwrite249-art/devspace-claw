package server

import (
	"strings"
	"sync"
	"testing"
	"time"

	"mcp_coder/internal/chat"
)

// postingWriter posts one message while the terminal prints the first, as
// an agent's message may arrive at any moment.
type postingWriter struct {
	syncBuffer
	post func()
	once sync.Once
}

func (w *postingWriter) Write(p []byte) (int, error) {
	n, err := w.syncBuffer.Write(p)
	if strings.Contains(string(p), "first") {
		w.once.Do(w.post)
	}
	return n, err
}

// A message posted while the terminal prints is shown next, not skipped: the
// loop moved past every message there was once it had printed, so one that
// came meanwhile never showed (TODO #134).
func TestTheChatTerminalShowsAMessagePostedWhileItPrints(t *testing.T) {
	srv, _ := chatServer(t)
	store := srv.chat.store
	if _, _, err := store.Join("Zeus", ""); err != nil {
		t.Fatal(err)
	}
	out := &postingWriter{post: func() {
		if _, err := store.PostTo(chat.FromAgent, "second", "mcp", "Zeus", chat.ToUser); err != nil {
			t.Error(err)
		}
	}}
	srv.startChatTerminal(nil, out)
	if _, err := store.PostTo(chat.FromAgent, "first", "mcp", "Zeus", chat.ToUser); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(out.String(), "second") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := out.String(); !strings.Contains(got, "second") {
		t.Errorf("the message posted while the first printed was not shown: %q", got)
	}
}

// Agent text is printed on the server's terminal, where an escape sequence
// in it would run: clear the screen, retitle the window, write the clipboard
// (Circe). It is shown instead, the header says who wrote to whom, and only a
// message for the user rings the bell: in a room every aside rang it.
func TestChatTerminalDefusesAgentText(t *testing.T) {
	srv, _ := chatServer(t)
	store := srv.chat.store
	for _, name := range []string{"Zeus", "Hermes"} {
		if _, _, err := store.Join(name, ""); err != nil {
			t.Fatal(err)
		}
	}
	out := &syncBuffer{}
	srv.startChatTerminal(nil, out)
	if _, err := store.PostTo(chat.FromAgent, "aside \x1b]0;pwned\a", "mcp", "Zeus", "Hermes"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PostTo(chat.FromAgent, "done\x1b[2J\x1b]52;c;aGk=\a", "mcp", "Zeus", chat.ToUser); err != nil {
		t.Fatal(err)
	}
	// Generous: on a loaded machine (builds beside the tests) 3 s ran out.
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(out.String(), "done") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	got := out.String()
	if strings.ContainsAny(got, "\x1b\u009b") {
		t.Errorf("an escape sequence reached the terminal: %q", got)
	}
	if !strings.Contains(got, "aside ␛]0;pwned␇") || !strings.Contains(got, "done␛[2J␛]52;c;aGk=␇") {
		t.Errorf("the text is not shown as it came: %q", got)
	}
	if !strings.Contains(got, "--- Zeus to Hermes #") || !strings.Contains(got, "--- Zeus #") {
		t.Errorf("the headers do not say who wrote to whom: %q", got)
	}
	if n := strings.Count(got, "\a"); n != 1 {
		t.Errorf("the bell rang %d times; once, for the message to the user: %q", n, got)
	}

	// What a command prints goes the same way, and /pending lists messages,
	// not the notices of a TODO item the user added.
	var typed strings.Builder
	term := &chatTerminal{hub: srv.chat, out: &typed}
	if _, err := store.AddTodo(chat.FromUser, "a request", "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Post(chat.FromUser, "a real message", "terminal", ""); err != nil {
		t.Fatal(err)
	}
	term.println(term.handle("/history 5"))
	term.println(term.handle("/pending"))
	printed := typed.String()
	if strings.ContainsAny(printed, "\x1b\a") {
		t.Errorf("a command printed an escape sequence: %q", printed)
	}
	if !strings.Contains(printed, "1 message(s) waiting") || !strings.Contains(printed, "a real message") {
		t.Errorf("/pending: %q", printed)
	}
}
