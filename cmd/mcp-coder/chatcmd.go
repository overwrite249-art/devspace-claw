package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"mcp_coder/internal/chat"
	"mcp_coder/internal/config"
	"mcp_coder/internal/ui"
)

// runChat is `mcp-coder chat`: open the chat page, send a message, or print
// the log. Sending goes through the running server so it is delivered at once;
// with no server running, the message is written to the log for the next one.
func runChat(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cfg, err := config.LoadConfig()
	if err != nil {
		reportConfigUnusable(err, stderr)
		return 1
	}
	base := chatBase(cfg)
	sub := ""
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "", "open":
		// With no server the page cannot load: say so instead of opening a
		// browser on it.
		if !serverListening(base) {
			c := ui.New(stderr)
			c.Fail("No server is running on %s, so the chat page cannot load.", strings.TrimPrefix(base, "http://"))
			c.Detail("Start it with:")
			c.Command("mcp-coder serve")
			return 1
		}
		_, _ = fmt.Fprintln(stdout, "Chat page: "+base+"/chat")
		if err := openBrowser(base + "/chat"); err != nil {
			_, _ = fmt.Fprintln(stderr, "Open it in a browser on this machine ("+err.Error()+").")
		}
		return 0
	case "send":
		text := strings.Join(args[1:], " ")
		if strings.TrimSpace(text) == "" || text == "-" {
			data, err := io.ReadAll(io.LimitReader(stdin, chat.MaxText+1))
			if err != nil {
				_, _ = fmt.Fprintln(stderr, "cannot read the message: "+err.Error())
				return 1
			}
			text = string(data)
		}
		return chatSend(cfg, base, text, stdout, stderr)
	case "log", "history":
		n := 20
		if len(args) > 1 {
			v, err := strconv.Atoi(args[1])
			if err != nil || v <= 0 {
				_, _ = fmt.Fprintf(stderr, "Want a number of messages above 0, got %q: mcp-coder chat log 50\n", args[1])
				return 2
			}
			n = v
		}
		return chatLog(cfg, base, n, stdout, stderr)
	case "clear":
		if len(args) < 2 || (args[1] != "-y" && args[1] != "--yes") {
			_, _ = fmt.Fprint(stdout, "Delete every chat message, also those the agent has not received? The TODO list stays. [y/N] ")
			answer, _ := bufio.NewReader(stdin).ReadString('\n')
			if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
				_, _ = fmt.Fprintln(stdout, "Nothing deleted.")
				return 1
			}
		}
		return chatClear(cfg, base, stdout, stderr)
	case "help", "-h", "--help":
		c := ui.New(stdout)
		c.Section("Usage")
		c.Commands(
			ui.Row{Label: "mcp-coder chat", Value: "Open the chat page"},
			ui.Row{Label: "mcp-coder chat send <text>", Value: "Send the agent a message (- or no text reads stdin)"},
			ui.Row{Label: "mcp-coder chat log [n]", Value: "Print the last n messages (20)"},
			ui.Row{Label: "mcp-coder chat clear [-y]", Value: "Delete every message; the TODO list stays"},
		)
		c.Blank()
		return 0
	default:
		c := ui.New(stderr)
		c.Fail("Unknown chat command: %s", sub)
		c.Command("mcp-coder chat help")
		return 2
	}
}

// chatBase is the server's local address.
func chatBase(cfg *config.Config) string {
	host := cfg.Host
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(cfg.Port))
}

// chatPost sends one write to the running server's chat page API, with the
// headers the page's own requests carry.
func chatPost(base, path string, body any) (int, []byte, error) {
	data, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Chat", "1")
	req.Header.Set("Origin", base)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, raw, nil
}

func chatSend(cfg *config.Config, base, text string, stdout, stderr io.Writer) int {
	status, raw, err := chatPost(base, "/chat/api/send", map[string]string{"text": text})
	if err == nil {
		if status != http.StatusOK {
			_, _ = fmt.Fprintf(stderr, "not sent: %s\n", strings.TrimSpace(string(raw)))
			return 1
		}
		var answer struct {
			Message chat.Message `json:"message"`
		}
		_ = json.Unmarshal(raw, &answer)
		_, _ = fmt.Fprintf(stdout, "Sent #%d; the agent gets it with its next call.\n", answer.Message.ID)
		return 0
	}
	if serverListening(base) {
		_, _ = fmt.Fprintln(stderr, "not sent: the server is running but did not answer: "+err.Error())
		return 1
	}
	store, openErr := chat.Open(filepath.Join(cfg.StateDir, "chat"))
	if openErr != nil {
		_, _ = fmt.Fprintln(stderr, "not sent: "+openErr.Error())
		return 1
	}
	defer func() { _ = store.Close() }()
	m, postErr := store.Post(chat.FromUser, text, "cli", "")
	if postErr != nil {
		_, _ = fmt.Fprintln(stderr, "not sent: "+postErr.Error())
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "The server is not running; saved #%d for the agent's first call after it starts.\n", m.ID)
	return 0
}

// chatClear deletes every message through the running server, so open pages
// follow at once, or straight in the log when no server runs.
func chatClear(cfg *config.Config, base string, stdout, stderr io.Writer) int {
	status, raw, err := chatPost(base, "/chat/api/clear", map[string]string{})
	n := 0
	switch {
	case err == nil && status != http.StatusOK:
		_, _ = fmt.Fprintf(stderr, "not cleared: %s\n", strings.TrimSpace(string(raw)))
		return 1
	case err == nil:
		var answer struct {
			Cleared int `json:"cleared"`
		}
		_ = json.Unmarshal(raw, &answer)
		n = answer.Cleared
	case serverListening(base):
		_, _ = fmt.Fprintln(stderr, "not cleared: the server is running but did not answer: "+err.Error())
		return 1
	default:
		store, openErr := chat.Open(filepath.Join(cfg.StateDir, "chat"))
		if openErr != nil {
			_, _ = fmt.Fprintln(stderr, "not cleared: "+openErr.Error())
			return 1
		}
		defer func() { _ = store.Close() }()
		if n, err = store.Clear(); err != nil {
			_, _ = fmt.Fprintln(stderr, "not cleared: "+err.Error())
			return 1
		}
	}
	_, _ = fmt.Fprintf(stdout, "Cleared %d message(s). The TODO list stays.\n", n)
	return 0
}

func chatLog(cfg *config.Config, base string, n int, stdout, stderr io.Writer) int {
	var msgs []chat.Message
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Get(base + "/chat/api/history?limit=" + strconv.Itoa(n))
	if err == nil {
		defer func() { _ = resp.Body.Close() }()
		var answer struct {
			Messages []chat.Message `json:"messages"`
		}
		if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&answer) != nil {
			_, _ = fmt.Fprintln(stderr, "the server did not return the log")
			return 1
		}
		msgs = answer.Messages
	} else {
		if serverListening(base) {
			_, _ = fmt.Fprintln(stderr, "the server is running but did not answer: "+err.Error())
			return 1
		}
		store, openErr := chat.Open(filepath.Join(cfg.StateDir, "chat"))
		if openErr != nil {
			_, _ = fmt.Fprintln(stderr, openErr.Error())
			return 1
		}
		msgs, _ = store.Before(0, n)
		_ = store.Close()
	}
	if len(msgs) == 0 {
		_, _ = fmt.Fprintln(stdout, "No messages yet.")
		return 0
	}
	for _, m := range msgs {
		// In a room every agent was "agent": a named one is named, and an
		// aside says whom it was for.
		who := "you"
		if m.From == chat.FromAgent {
			who = "agent"
			if m.Agent != "" && m.Via == "mcp" {
				who = m.Agent
			}
		}
		switch {
		case m.Kind == chat.KindRoom:
			who = "room" // who joined, who leads: told to everyone
		case m.Kind == chat.KindTodo:
			who = "TODO list"
		case m.To != "":
			who += " to " + m.To
		}
		// Printed in a terminal: an escape sequence in a message is shown, not run.
		_, _ = fmt.Fprintf(stdout, "#%d %s %s\n%s\n\n", m.ID, who, m.At.Local().Format("2006-01-02 15:04"), ui.Printable(m.Text))
	}
	return 0
}

// serverListening tells "no server" apart from "a server that failed".
func serverListening(base string) bool {
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(base, "http://"), time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// openBrowser shows url in the desktop's browser. A variable, so the tests
// put in one that fails them: a test must never reach a real desktop.
var openBrowser = func(url string) error {
	switch runtime.GOOS {
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		return exec.Command("open", url).Start()
	default:
		return exec.Command("xdg-open", url).Start()
	}
}
