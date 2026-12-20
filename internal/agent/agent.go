package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Session is an open connection to the one MCP server the agent works with.
type Session interface {
	Tools() []ToolSpec
	Instructions() string
	Call(ctx context.Context, name string, args json.RawMessage) (text string, isError bool, err error)
	Close() error
}

// Connector opens a Session; the agent opens one per answer, so a server
// restart between two messages costs nothing.
type Connector func(ctx context.Context) (Session, error)

// MCPConnector connects to a Streamable HTTP MCP server at url, with a
// bearer token when one is given. hidden names tools the agent is not
// offered (none of this server's need hiding; another server's may).
func MCPConnector(url, token string, hidden ...string) Connector {
	return func(ctx context.Context) (Session, error) {
		client := mcp.NewClient(&mcp.Implementation{Name: "claw-agent", Version: "1"}, nil)
		httpClient := &http.Client{Transport: bearer{token: token, next: http.DefaultTransport}}
		cs, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: url, HTTPClient: httpClient, MaxRetries: 2}, nil)
		if err != nil {
			return nil, fmt.Errorf("connect to the MCP server at %s: %w", url, err)
		}
		s := &mcpSession{cs: cs}
		if init := cs.InitializeResult(); init != nil {
			s.instructions = init.Instructions
		}
		skip := map[string]bool{}
		for _, name := range hidden {
			skip[name] = true
		}
		var cursor string
		for {
			list, err := cs.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
			if err != nil {
				_ = cs.Close()
				return nil, fmt.Errorf("list the MCP server's tools: %w", err)
			}
			for _, t := range list.Tools {
				if skip[t.Name] {
					continue
				}
				schema, _ := json.Marshal(t.InputSchema)
				s.tools = append(s.tools, ToolSpec{Name: t.Name, Description: t.Description, Schema: schema})
			}
			if list.NextCursor == "" {
				break
			}
			cursor = list.NextCursor
		}
		return s, nil
	}
}

type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	if b.token != "" {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.next.RoundTrip(r)
}

type mcpSession struct {
	cs           *mcp.ClientSession
	tools        []ToolSpec
	instructions string
}

func (s *mcpSession) Tools() []ToolSpec    { return s.tools }
func (s *mcpSession) Instructions() string { return s.instructions }
func (s *mcpSession) Close() error         { return s.cs.Close() }

func (s *mcpSession) Call(ctx context.Context, name string, args json.RawMessage) (string, bool, error) {
	var arguments map[string]any
	if len(args) > 0 {
		if err := json.Unmarshal(args, &arguments); err != nil {
			return fmt.Sprintf("the arguments are not a JSON object: %v", err), true, nil
		}
	}
	res, err := s.cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		return "", true, err
	}
	var parts []string
	for _, c := range res.Content {
		switch c := c.(type) {
		case *mcp.TextContent:
			parts = append(parts, c.Text)
		case *mcp.ImageContent:
			parts = append(parts, fmt.Sprintf("[an image (%s, %d bytes) the text-only agent cannot see]", c.MIMEType, len(c.Data)))
		default:
			raw, _ := json.Marshal(c)
			parts = append(parts, string(raw))
		}
	}
	if len(parts) == 0 && res.StructuredContent != nil {
		raw, _ := json.Marshal(res.StructuredContent)
		parts = append(parts, string(raw))
	}
	return strings.Join(parts, "\n"), res.IsError, nil
}

// Limits on what the conversation keeps.
const (
	// maxToolText is the most of one tool answer the model reads.
	maxToolText = 30000
	// keptToolText is the most of an old tool answer kept for later turns.
	keptToolText = 1500
	// maxKeptTurns bounds the kept conversation.
	maxKeptTurns = 120
)

// Agent answers messages, one at a time, keeping the conversation.
type Agent struct {
	model    Model
	connect  Connector
	prompt   string
	maxSteps int
	path     string

	// OnTool is told each tool call before it runs (for a "🔧 bash: ls" line).
	OnTool func(name string, args json.RawMessage)
	// AfterStep runs after each round of tool calls: the server acknowledges
	// the user messages that rode on the tool answers meanwhile.
	AfterStep func()
	// Memories, when set, gives the pinned and recent long-term notes, added
	// to the system prompt of every answer.
	Memories func() string

	mu      sync.Mutex
	history []Turn
	cancel  context.CancelFunc
	busy    bool
}

// New makes an agent. path keeps the conversation across restarts ("" keeps
// it in memory only); prompt is added to the system prompt.
func New(model Model, connect Connector, prompt string, maxSteps int, path string) *Agent {
	a := &Agent{model: model, connect: connect, prompt: prompt, maxSteps: max(1, maxSteps), path: path}
	a.load()
	return a
}

// Busy reports whether an answer is being worked on.
func (a *Agent) Busy() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.busy
}

// Stop cancels the answer being worked on, if any, and reports whether there
// was one.
func (a *Agent) Stop() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancel == nil {
		return false
	}
	a.cancel()
	return true
}

// Reset forgets the conversation.
func (a *Agent) Reset() {
	a.mu.Lock()
	a.history = nil
	a.mu.Unlock()
	a.save()
}

// Turns is how many turns the conversation keeps.
func (a *Agent) Turns() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.history)
}

// ErrStopped is the answer to a message whose work was stopped.
var ErrStopped = errors.New("stopped")

// Answer works on a user message until the model answers without calling a
// tool, and returns that answer.
func (a *Agent) Answer(parent context.Context, text string) (string, error) {
	ctx, cancel := context.WithCancel(parent)
	a.mu.Lock()
	if a.busy {
		a.mu.Unlock()
		cancel()
		return "", errors.New("already answering a message")
	}
	a.busy, a.cancel = true, cancel
	turns := append(append([]Turn(nil), a.history...), Turn{Role: "user", Text: text})
	a.mu.Unlock()
	defer func() {
		cancel()
		a.mu.Lock()
		a.busy, a.cancel = false, nil
		a.mu.Unlock()
	}()

	session, err := a.connect(ctx)
	if err != nil {
		return "", err
	}
	defer session.Close()
	system := a.system(session.Instructions())
	specs := session.Tools()

	answer := ""
	finished := false
	for step := 0; step < a.maxSteps; step++ {
		reply, err := a.model.Complete(ctx, system, turns, specs)
		if err != nil {
			if ctx.Err() != nil {
				a.keep(turns, "(stopped by the user)")
				return "", ErrStopped
			}
			// The conversation so far is kept, so "go on" continues it.
			a.keep(turns, "(the model call failed: "+clip(err.Error(), 300)+")")
			return "", err
		}
		turns = append(turns, Turn{Role: "assistant", Text: reply.Text, Calls: reply.Calls})
		if len(reply.Calls) == 0 {
			answer, finished = reply.Text, true
			break
		}
		for _, call := range reply.Calls {
			if a.OnTool != nil {
				a.OnTool(call.Name, call.Arguments)
			}
			out, isErr, err := session.Call(ctx, call.Name, call.Arguments)
			if err != nil {
				if ctx.Err() != nil {
					turns = append(turns, Turn{Role: "tool", CallID: call.ID, Name: call.Name, Text: "stopped by the user", IsError: true})
					a.keep(turns, "(stopped by the user)")
					return "", ErrStopped
				}
				out, isErr = "tool call failed: "+err.Error(), true
			}
			turns = append(turns, Turn{Role: "tool", CallID: call.ID, Name: call.Name, Text: clip(out, maxToolText), IsError: isErr})
		}
		if a.AfterStep != nil {
			a.AfterStep()
		}
	}
	if !finished {
		answer = fmt.Sprintf("I stopped after %d steps without finishing. Say \"go on\" to let me continue.", a.maxSteps)
		a.keep(turns, answer)
		return answer, nil
	}
	if strings.TrimSpace(answer) == "" {
		answer = "Done."
	}
	a.keep(turns, "")
	return answer, nil
}

// keep stores turns as the conversation, with an assistant line appended
// when note is set, old tool answers shortened and the oldest turns dropped.
func (a *Agent) keep(turns []Turn, note string) {
	if note != "" {
		// A dangling tool call needs its answer before the next user turn.
		turns = closeCalls(turns)
		turns = append(turns, Turn{Role: "assistant", Text: note})
	} else {
		turns = closeCalls(turns)
	}
	kept := make([]Turn, len(turns))
	for i, t := range turns {
		if t.Role == "tool" {
			t.Text = clip(t.Text, keptToolText)
		}
		kept[i] = t
	}
	if len(kept) > maxKeptTurns {
		kept = kept[len(kept)-maxKeptTurns:]
		// Start at a user turn, never at an orphaned tool answer.
		for len(kept) > 0 && kept[0].Role != "user" {
			kept = kept[1:]
		}
	}
	a.mu.Lock()
	a.history = kept
	a.mu.Unlock()
	a.save()
}

// closeCalls answers the tool calls of the last assistant turn that have no
// answer yet, as providers refuse a conversation with an unanswered call.
func closeCalls(turns []Turn) []Turn {
	answered := map[string]bool{}
	for _, t := range turns {
		if t.Role == "tool" {
			answered[t.CallID] = true
		}
	}
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].Role != "assistant" {
			continue
		}
		for _, c := range turns[i].Calls {
			if !answered[c.ID] {
				turns = append(turns, Turn{Role: "tool", CallID: c.ID, Name: c.Name, Text: "not run: the answer was stopped", IsError: true})
			}
		}
		break
	}
	return turns
}

const basePrompt = `You are a personal agent running on the user's own machine, like OpenClaw: the user messages you (mostly from Telegram) and you act for them with the tools of one MCP server, which gives you their project folders, a shell, background jobs and a TODO list.

How to work:
- Act, don't ask: when a request is clear, do it with the tools and then report. Ask only when a choice is truly the user's.
- Start with list_roots and open_workspace when you need files or a shell; pass the workspaceId to every call that takes one.
- Run long commands with bash {background: true} and follow them with job_status.
- Your final message is sent to the user as is, in a chat app: short, plain text, result first, no tables. Use chat {say} only for progress notes on long tasks.
- Never print secrets, tokens or keys you come across.`

func (a *Agent) system(instructions string) string {
	parts := []string{basePrompt}
	if p := strings.TrimSpace(a.prompt); p != "" {
		parts = append(parts, "The user's instructions for you:\n"+p)
	}
	if i := strings.TrimSpace(instructions); i != "" {
		parts = append(parts, "The MCP server's instructions:\n"+i)
	}
	if a.Memories != nil {
		if m := strings.TrimSpace(a.Memories()); m != "" {
			parts = append(parts, m)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (a *Agent) load() {
	if a.path == "" {
		return
	}
	data, err := os.ReadFile(a.path)
	if err != nil {
		return
	}
	var turns []Turn
	if json.Unmarshal(data, &turns) == nil {
		a.history = turns
	}
}

func (a *Agent) save() {
	if a.path == "" {
		return
	}
	a.mu.Lock()
	data, err := json.Marshal(a.history)
	a.mu.Unlock()
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(a.path), 0o700)
	tmp := a.path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, a.path)
	}
}

// Summary is a one-line view of a tool call, for a chat line.
func Summary(name string, args json.RawMessage) string {
	var m map[string]any
	_ = json.Unmarshal(args, &m)
	for _, key := range []string{"command", "path", "pattern", "say", "jobId", "query"} {
		if v, ok := m[key].(string); ok && strings.TrimSpace(v) != "" {
			return name + ": " + oneLine(v, 120)
		}
	}
	if paths, ok := m["paths"].([]any); ok && len(paths) > 0 {
		if p, ok := paths[0].(string); ok {
			return name + ": " + oneLine(p, 120)
		}
	}
	return name
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
