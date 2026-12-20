package server

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp_coder/internal/chat"
)

// The todo tool is the agent's hand on the TODO list it shares with the user
// (internal/chat/todo.go). The user keeps the same list on the chat page, and
// their changes reach the agent like their messages.

const todoToolDescription = `The TODO list you share with the user (their page edits arrive like messages). add, set and remove in one call; with none, it lists. Put each user request on it; pass your key as "as". ` + todoRule + ` Takes no workspaceId.`

// todoRule is how findings and handed-over work are kept, so none is lost when
// the chat scrolls past it: said in the tool's description, the instructions
// and the join answer, and quoted by the errors that keep it.
const todoRule = `Findings and handed-over tasks are items: the finder files the whole finding in the note (file:line, how to show it, the test), with from and owner; the owner marks it working, then done with addNote "fixed in <hash>" or "no change: why"; the finder re-checks. Commits name it (TODO #N).`

// recentDone is how many finished items a plain listing shows.
const recentDone = 5

// TodoInput is the todo tool's input.
type TodoInput struct {
	Add    []string     `json:"add,omitempty" jsonschema:"New items, one line each."`
	From   int64        `json:"from,omitempty" jsonschema:"With add: their message."`
	Set    []TodoChange `json:"set,omitempty" jsonschema:"Changes by id."`
	Remove []int64      `json:"remove,omitempty" jsonschema:"Ids of the items to delete."`
	All    bool         `json:"all,omitempty" jsonschema:"Also list every finished item."`
	Side   bool         `json:"side,omitempty" jsonschema:"With add: side items (read-only); alone: those free for you."`
	As     string       `json:"as,omitempty" jsonschema:"Your chat key, once you joined."`
}

// TodoChange is one change to an item.
type TodoChange struct {
	ID      int64   `json:"id" jsonschema:"The item's id."`
	Status  string  `json:"status,omitempty" jsonschema:"pending, working or done."`
	Text    string  `json:"text,omitempty" jsonschema:"The item's new text."`
	Note    *string `json:"note,omitempty" jsonschema:"Replaces the note (owner, finder, lead); empty clears it."`
	AddNote string  `json:"addNote,omitempty" jsonschema:"A line added under the note, with who and when."`
	Owner   *string `json:"owner,omitempty" jsonschema:"Given to this agent; empty takes it back."`
	From    *int64  `json:"from,omitempty" jsonschema:"The message it came from; 0 clears it."`
	Side    *bool   `json:"side,omitempty" jsonschema:"A side item or not."`
	Expect  string  `json:"expect,omitempty" jsonschema:"Its first words, else it is refused."`
	Restore int     `json:"restore,omitempty" jsonschema:"1-3: an earlier note back."`
}

// TodoOutput is the todo tool's structured answer: how the list stands.
type TodoOutput struct {
	Pending int     `json:"pending"`
	Working int     `json:"working"`
	Done    int     `json:"done"`
	Changed []int64 `json:"changed,omitempty" jsonschema:"Ids this call added or changed."`
}

func (s *Server) todoTool(ctx context.Context, _ *mcp.CallToolRequest, in TodoInput) (*mcp.CallToolResult, TodoOutput, error) {
	hub := s.chat
	fail := func(err error) (*mcp.CallToolResult, TodoOutput, error) {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, TodoOutput{}, nil
	}
	if hub == nil {
		return fail(errors.New("the TODO list is unavailable on this server (the chat log could not be opened; see the server log)"))
	}
	cc, _ := chatCallFrom(ctx)
	if cc.badKey {
		return fail(errors.New(badKeyText))
	}
	who := cc.who()
	if len(in.Add)+len(in.Set)+len(in.Remove) > 0 && !cc.keyed() {
		return fail(fmt.Errorf("to change the TODO list as %s, pass your key as \"as\": a workspaceId's tag only says who calls", who))
	}
	by := chat.AgentAuthor(who)
	store := hub.store
	var (
		report  []string
		failed  int
		changed []int64
	)
	for _, text := range in.Add {
		item, err := store.AddTodoWith(by, text, "", "", "", in.From, in.Side)
		if err != nil {
			report = append(report, fmt.Sprintf("not added (%v): %s", err, clipLine(text, 60)))
			failed++
			continue
		}
		changed = append(changed, item.ID)
		report = append(report, fmt.Sprintf("added #%d", item.ID))
	}
	for _, c := range in.Set {
		if err := keepsTheRule(store, who, c); err != nil {
			report = append(report, fmt.Sprintf("#%d not changed: %v", c.ID, err))
			failed++
			continue
		}
		change := chat.Change{Note: c.Note, Owner: c.Owner, From: c.From, Side: c.Side}
		if strings.TrimSpace(c.Expect) != "" {
			change.Expect = &c.Expect
		}
		if c.Restore != 0 {
			change.Restore = &c.Restore
		}
		if strings.TrimSpace(c.AddNote) != "" {
			change.AddNote = &c.AddNote
		}
		if c.Status != "" {
			change.Status = &c.Status
		}
		if strings.TrimSpace(c.Text) != "" {
			change.Text = &c.Text
		}
		item, did, err := store.ChangeTodo(by, c.ID, change)
		switch {
		case err != nil:
			report = append(report, fmt.Sprintf("#%d not changed: %v", c.ID, err))
			failed++
		case did:
			if who != "" && item.Status == chat.StatusWorking && strings.EqualFold(item.Owner, who) {
				hub.setFree(who, false, time.Now()) // it took up an item of its own (TODO #422)
			}
			changed = append(changed, item.ID)
			report = append(report, fmt.Sprintf("#%d is %s", item.ID, chat.StatusLabel(item.Status)))
		default:
			report = append(report, fmt.Sprintf("#%d unchanged", c.ID))
		}
	}
	for _, id := range in.Remove {
		if _, err := store.DeleteTodo(by, id); err != nil {
			report = append(report, fmt.Sprintf("#%d not deleted: %v", id, err))
			failed++
			continue
		}
		report = append(report, fmt.Sprintf("deleted #%d", id))
	}

	// A change is confirmed with the counts; the whole list, notes and all,
	// only when asked for, since it grows with every request.
	items := store.Todos()
	var text strings.Builder
	if len(report) > 0 {
		text.WriteString(strings.Join(report, "; "))
		text.WriteString("\n")
	}
	switch {
	case len(report) > 0 && !in.All:
		text.WriteString(todoCounts(items))
	case in.Side && len(report) == 0:
		text.WriteString(formatSideTodos(items, who))
	default:
		text.WriteString(formatTodos(items, in.All, who))
	}
	if line := s.notJoinedLine(cc); line != "" {
		text.WriteString("\n" + line)
	}
	out := todoOutput(items)
	out.Changed = changed
	result := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text.String()}}}
	if failed > 0 && len(changed) == 0 && failed == len(in.Add)+len(in.Set)+len(in.Remove) {
		result.IsError = true
	}
	return result, out, nil
}

// doneSaysHow is a note that says how an item was done: fixed in a commit,
// or no change, and why.
var doneSaysHow = regexp.MustCompile(`(?i)\bfixed in [0-9a-f]{7,40}\b|\bno change\b`)

// keepsTheRule refuses an agent's change that would break the TODO rule: an
// item given to another agent carries the finding in its note, and an item
// marked done says how. Only agents call the tool; the user, on the page, is
// never refused.
func keepsTheRule(store *chat.Store, who string, c TodoChange) error {
	item, ok := store.Todo(c.ID)
	if !ok {
		return nil // the store says it is not there
	}
	note := item.Note
	if c.Note != nil {
		note = *c.Note
	}
	if line := strings.TrimSpace(c.AddNote); line != "" {
		note += "\n" + line
	}
	note = strings.TrimSpace(note)
	if c.Owner != nil {
		owner := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(*c.Owner), "@"))
		if owner != "" && !strings.EqualFold(owner, who) && note == "" {
			return fmt.Errorf("given to %s with no note: put the finding in the note with the same call. The rule: %s", owner, todoRule)
		}
	}
	if c.Status != "" {
		if status, ok := chat.NormalizeStatus(c.Status); ok && status == chat.StatusDone && item.Status != chat.StatusDone && !doneSaysHow.MatchString(note) {
			return fmt.Errorf("done needs a note that says how: addNote \"fixed in <hash>\" (or \"no change: why\") with the same call. The rule: %s", todoRule)
		}
	}
	return nil
}

func todoOutput(items []chat.Item) TodoOutput {
	var out TodoOutput
	for _, item := range items {
		switch item.Status {
		case chat.StatusWorking:
			out.Working++
		case chat.StatusDone:
			out.Done++
		default:
			out.Pending++
		}
	}
	return out
}

// todoCounts is the list in one line.
func todoCounts(items []chat.Item) string {
	out := todoOutput(items)
	if len(items) == 0 {
		return "TODO list: empty."
	}
	return fmt.Sprintf("TODO list: %d in work, %d pending, %d finished.", out.Working, out.Pending, out.Done)
}

// todoLine writes one item, its note under it: who wrote it, the agent it
// is given to ("you" for who), the message it came from, and "side" for a
// side item (TODO #153).
func todoLine(b *strings.Builder, item chat.Item, who string) {
	author := item.By
	if item.Agent != "" {
		author = item.Agent
	}
	if item.Owner != "" {
		owner := item.Owner
		if owner == who {
			owner = "you"
		}
		author += ", given to " + owner
	}
	if item.From > 0 {
		author += fmt.Sprintf(", from #%d", item.From)
	}
	status := chat.StatusLabel(item.Status)
	if item.Side {
		status += ", side"
	}
	fmt.Fprintf(b, "\n#%d %s: %s (%s)", item.ID, status, item.Text, author)
	if item.Note != "" {
		fmt.Fprintf(b, "\n   note: %s", strings.ReplaceAll(item.Note, "\n", "\n   "))
	}
}

// formatSideTodos lists the open side items free for who: those given to it
// and those given to nobody (Zeus #3762, TODO #153).
func formatSideTodos(items []chat.Item, who string) string {
	var b strings.Builder
	n := 0
	for _, item := range items {
		if !item.Side || item.Status == chat.StatusDone || (item.Owner != "" && item.Owner != who) {
			continue
		}
		n++
		todoLine(&b, item, who)
	}
	if n == 0 {
		return "No open side item is free for you: ask the lead for one, or re-check a branch that waits for it."
	}
	return fmt.Sprintf("%d side item(s) free for you: read-only work for while your build runs; take one: set [{id, owner: your name, status: working}].", n) + b.String()
}

// formatTodos lists items in work first, then pending ones, then finished
// ones, the newest finished first and only the last few unless all is set.
// Each names who wrote it and the agent it is given to ("you" for who).
func formatTodos(items []chat.Item, all bool, who string) string {
	if len(items) == 0 {
		return "TODO list: empty. Add the user's requests with todo {\"add\":[\"...\"]}."
	}
	var working, pending, done []chat.Item
	for _, item := range items {
		switch item.Status {
		case chat.StatusWorking:
			working = append(working, item)
		case chat.StatusDone:
			done = append([]chat.Item{item}, done...)
		default:
			pending = append(pending, item)
		}
	}
	var b strings.Builder
	b.WriteString(todoCounts(items))
	line := func(item chat.Item) { todoLine(&b, item, who) }
	for _, item := range working {
		line(item)
	}
	for _, item := range pending {
		line(item)
	}
	shown := done
	if !all && len(shown) > recentDone {
		shown = shown[:recentDone]
	}
	for _, item := range shown {
		line(item)
	}
	if hidden := len(done) - len(shown); hidden > 0 {
		fmt.Fprintf(&b, "\n[%d older finished items; todo {\"all\":true} lists them]", hidden)
	}
	return b.String()
}
