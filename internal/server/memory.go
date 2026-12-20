package server

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp_coder/internal/memory"
)

// The memory tool keeps the agent's long-term notes (internal/memory) in the
// state folder: what is worth knowing in the next session, by this agent or
// any other MCP client of this server.

// memoryFile, in the state folder, holds the notes.
const memoryFile = "memory.json"

const memoryToolDescription = `Your long-term notes, kept across sessions: preferences, decisions, running work, how to behave. With none of save/forget it lists (pinned first; query: every word must match). save adds a note (id: update that one instead). Read it at the start of a session. Takes no workspaceId.`

// MemoryInput is the memory tool's input.
type MemoryInput struct {
	Query  string   `json:"query,omitempty" jsonschema:"Words that must all appear (case-insensitive)."`
	Tag    string   `json:"tag,omitempty" jsonschema:"Only notes with this tag."`
	Limit  int      `json:"limit,omitempty" jsonschema:"Notes listed (default 30, at most 200)."`
	Save   string   `json:"save,omitempty" jsonschema:"A note to keep: one short, self-contained fact."`
	Tags   []string `json:"tags,omitempty" jsonschema:"With save: tags."`
	Pinned *bool    `json:"pinned,omitempty" jsonschema:"With save: shown first in every session."`
	ID     string   `json:"id,omitempty" jsonschema:"With save: the note to update."`
	Forget string   `json:"forget,omitempty" jsonschema:"Id of a note to delete."`
}

// MemoryOutput is the memory tool's structured answer.
type MemoryOutput struct {
	Count int    `json:"count,omitempty" jsonschema:"Notes listed."`
	ID    string `json:"id,omitempty" jsonschema:"The note saved or forgotten."`
}

// memoryStore is the server's memory, opened on first use; in memory only
// when the server has no state folder.
func (s *Server) memoryStore() *memory.Store {
	s.memOnce.Do(func() {
		path := ""
		if s.cfg.StateDir != "" {
			path = filepath.Join(s.cfg.StateDir, memoryFile)
		}
		s.mem = memory.Open(path)
	})
	return s.mem
}

func (s *Server) memoryTool(_ context.Context, _ *mcp.CallToolRequest, in MemoryInput) (*mcp.CallToolResult, MemoryOutput, error) {
	fail := func(err error) (*mcp.CallToolResult, MemoryOutput, error) {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, MemoryOutput{}, nil
	}
	text := func(t string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: t}}}
	}
	store := s.memoryStore()
	switch {
	case strings.TrimSpace(in.Forget) != "" && strings.TrimSpace(in.Save) != "":
		return fail(fmt.Errorf("memory takes save or forget, not both in one call"))
	case strings.TrimSpace(in.Forget) != "":
		id := strings.TrimSpace(in.Forget)
		ok, err := store.Forget(id)
		if err != nil {
			return fail(err)
		}
		if !ok {
			return fail(fmt.Errorf("no memory %s: memory with no arguments lists the ids", id))
		}
		return text("Forgot " + id + "."), MemoryOutput{ID: id}, nil
	case strings.TrimSpace(in.Save) != "" || in.ID != "":
		n, err := store.Save(in.Save, in.Tags, in.Pinned, strings.TrimSpace(in.ID))
		if err != nil {
			return fail(err)
		}
		verb := "Saved"
		if in.ID != "" {
			verb = "Updated"
		}
		pinned := ""
		if n.Pinned {
			pinned = " (pinned)"
		}
		return text(verb + " " + n.ID + pinned + "."), MemoryOutput{ID: n.ID}, nil
	}
	notes, err := store.Recall(in.Query, in.Tag, in.Limit)
	if err != nil {
		return fail(err)
	}
	return text(memory.Format(notes)), MemoryOutput{Count: len(notes)}, nil
}
