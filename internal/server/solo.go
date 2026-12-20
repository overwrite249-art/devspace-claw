package server

import (
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This build serves one agent. The chat store and the TODO list still know
// rooms, leads and owners, but the tools advertise (and validate against) the
// single-agent arguments below, so no call can join a room, address another
// agent, or queue for a build slot. The handlers keep their full input types:
// a field missing from the advertised schema simply stays at its zero value.

// SoloOpenWorkspaceInput is open_workspace as one agent calls it.
type SoloOpenWorkspaceInput struct {
	Path string `json:"path" jsonschema:"Absolute path of the project folder; empty or 'default' opens the first allowed root (see list_roots)."`
}

// SoloBashInput is bash without the build-slot queue.
type SoloBashInput struct {
	WorkspaceID      string `json:"workspaceId"`
	Command          string `json:"command" jsonschema:"Shell command to run."`
	WorkingDirectory string `json:"workingDirectory,omitempty" jsonschema:"Folder to run in, relative to the workspace root."`
	Timeout          int    `json:"timeout,omitempty" jsonschema:"Seconds before a foreground command is killed (default 30); over 120 runs in background."`
	MaxOutputBytes   int    `json:"maxOutputBytes,omitempty" jsonschema:"Foreground output kept: 32768 by default, at most 131072; the middle is cut."`
	Background       bool   `json:"background,omitempty" jsonschema:"Return a jobId at once and keep running (servers, long builds); follow it with job_status."`
}

// SoloChatInput is the chat with the user alone: no rooms, no lead.
type SoloChatInput struct {
	Say     string  `json:"say,omitempty" jsonschema:"Message (Markdown) to the user. It reaches every place they read: the chat page, the terminal and Telegram."`
	Ack     int64   `json:"ack,omitempty" jsonschema:"Messages up to N read."`
	Acks    []int64 `json:"acks,omitempty" jsonschema:"Ids you read."`
	Wait    int     `json:"wait,omitempty" jsonschema:"Seconds (max 60) to wait for a message or your job's end."`
	History int     `json:"history,omitempty" jsonschema:"The last N messages (max 50)."`
	Before  int64   `json:"before,omitempty" jsonschema:"With history: messages before #N."`
	Message int64   `json:"message,omitempty" jsonschema:"Message N in full."`
	Image   int64   `json:"image,omitempty" jsonschema:"Images of message N."`
}

// SoloTodoChange is one change to a TODO item, without owners.
type SoloTodoChange struct {
	ID      int64   `json:"id" jsonschema:"The item's id."`
	Status  string  `json:"status,omitempty" jsonschema:"pending, working or done."`
	Text    string  `json:"text,omitempty" jsonschema:"The item's new text."`
	Note    *string `json:"note,omitempty" jsonschema:"Replaces the note; empty clears it."`
	AddNote string  `json:"addNote,omitempty" jsonschema:"A line added under the note, with when."`
	From    *int64  `json:"from,omitempty" jsonschema:"The message it came from; 0 clears it."`
	Expect  string  `json:"expect,omitempty" jsonschema:"Its first words, else it is refused."`
	Restore int     `json:"restore,omitempty" jsonschema:"1-3: an earlier note back."`
}

// SoloTodoInput is the todo tool for one agent.
type SoloTodoInput struct {
	Add    []string         `json:"add,omitempty" jsonschema:"New items, one line each."`
	From   int64            `json:"from,omitempty" jsonschema:"With add: their message."`
	Set    []SoloTodoChange `json:"set,omitempty" jsonschema:"Changes by id."`
	Remove []int64          `json:"remove,omitempty" jsonschema:"Ids of the items to delete."`
	All    bool             `json:"all,omitempty" jsonschema:"Also list every finished item."`
}

// soloChatDescription replaces the room-aware chat description.
const soloChatDescription = `Talk with the user: say posts Markdown (it reaches the chat page, the terminal and Telegram when connected); acks [ids] marks messages read; wait blocks for the next one. Replies carry their messages: do not poll. Takes no workspaceId.`

// soloTodoDescription replaces the room-aware todo description.
const soloTodoDescription = `The TODO list you share with the user (their edits arrive like messages). add, set and remove in one call; with none, it lists. Put each user request on it and keep its note current (decision, commit, next step). Takes no workspaceId.`

// soloSchema is the advertised input schema of a single-agent tool.
func soloSchema[T any]() *jsonschema.Schema {
	schema, err := jsonschema.For[T](nil)
	if err != nil {
		panic("solo schema: " + err.Error())
	}
	return schema
}

// solo sets tool's input schema to T's and returns the tool.
func solo[T any](tool *mcp.Tool) *mcp.Tool {
	tool.InputSchema = soloSchema[T]()
	return tool
}
