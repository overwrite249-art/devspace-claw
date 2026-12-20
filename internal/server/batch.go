package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp_coder/internal/config"
)

// batchToolName is the one tool that is answered by the middleware rather than
// by a handler: it needs to call the other tools, and the middleware is where
// a call can be replayed through argument repair and caller attribution.
const batchToolName = "batch"

// maxBatchCalls keeps one request from becoming a script.
const maxBatchCalls = 20

// BatchCall is one step of a batch.
type BatchCall struct {
	Tool      string         `json:"tool" jsonschema:"Tool name, for example write, edit, read, grep."`
	Arguments map[string]any `json:"arguments,omitempty" jsonschema:"The tool's arguments, as for a direct call."`
}

// BatchInput is the batch tool's input.
type BatchInput struct {
	WorkspaceID     string      `json:"workspaceId,omitempty" jsonschema:"Filled into every call that takes one and lacks it."`
	Calls           []BatchCall `json:"calls" jsonschema:"1 to 20 calls, run in order (not batch itself)."`
	ContinueOnError bool        `json:"continueOnError,omitempty" jsonschema:"Run the rest after a failed call (by default they are skipped)."`
}

// BatchOutput is the batch tool's structured answer; the detail is the text.
type BatchOutput struct {
	Ok      int `json:"ok"`
	Failed  int `json:"failed,omitempty"`
	Skipped int `json:"skipped,omitempty"`
}

const batchDescription = "Run up to 20 tool calls in order in one request, each answered as if made alone, in numbered sections. Not atomic, and by default the first failure stops the rest."

// registerBatch advertises the batch tool. Its handler is never reached: the
// middleware answers first (see runBatch).
func registerBatch(server *mcp.Server) {
	addTool(server,
		&mcp.Tool{
			Name:        batchToolName,
			Description: batchDescription,
			Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(true), OpenWorldHint: boolPtr(false)},
		},
		func(context.Context, *mcp.CallToolRequest, BatchInput) (*mcp.CallToolResult, BatchOutput, error) {
			result := &mcp.CallToolResult{}
			result.SetError(fmt.Errorf("batch must be answered by the server middleware"))
			return result, BatchOutput{}, nil
		},
	)
}

// runBatch executes the calls of one batch through handle, which is the full
// tool-call pipeline, and folds the answers into one result.
func runBatch(ctx context.Context, handle mcp.MethodHandler, book *schemaBook, call *mcp.CallToolRequest) *mcp.CallToolResult {
	fail := func(format string, args ...any) *mcp.CallToolResult {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf(format, args...))
		return result
	}

	raw, _ := repairArguments(call.Params.Arguments, book.get(batchToolName))
	var input struct {
		WorkspaceID     string `json:"workspaceId"`
		ContinueOnError bool   `json:"continueOnError"`
		Calls           []struct {
			Tool      string          `json:"tool"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"calls"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return fail("batch: arguments must be {calls:[{tool, arguments}], workspaceId?, continueOnError?}: %v", err)
	}
	if len(input.Calls) == 0 {
		return fail("batch: calls is empty")
	}
	if len(input.Calls) > maxBatchCalls {
		return fail("batch: %d calls, at most %d per batch", len(input.Calls), maxBatchCalls)
	}

	var (
		out     strings.Builder
		summary BatchOutput
		stopped bool
		// The steps' pictures and other blocks, after the text, within the
		// bounds of one reply.
		blocks []mcp.Content
		weight int
	)
	total := len(input.Calls)
	for i, step := range input.Calls {
		name := strings.TrimSpace(step.Tool)
		if i > 0 {
			out.WriteString("\n")
		}
		fmt.Fprintf(&out, "=== %d/%d %s ===\n", i+1, total, name)

		if stopped || ctx.Err() != nil {
			out.WriteString("not run\n")
			summary.Skipped++
			continue
		}

		text, isError, extra := runBatchStep(ctx, handle, book, call, name, step.Arguments, input.WorkspaceID)
		out.WriteString(strings.TrimRight(text, "\n"))
		out.WriteString("\n")
		left := 0
		for _, block := range extra {
			size := blockBytes(block)
			if len(blocks) >= maxReplyImages || weight+size > maxReplyImageBytes {
				left++
				continue
			}
			blocks = append(blocks, block)
			weight += size
		}
		if left > 0 {
			fmt.Fprintf(&out, "[%d more image(s) than a batch carries: call %s alone]\n", left, name)
		}
		if isError {
			summary.Failed++
			stopped = !input.ContinueOnError
		} else {
			summary.Ok++
		}
	}

	return &mcp.CallToolResult{
		Content:           append([]mcp.Content{&mcp.TextContent{Text: strings.TrimRight(out.String(), "\n")}}, blocks...),
		StructuredContent: summary,
		IsError:           summary.Failed > 0,
	}
}

// blockBytes is what a block that is not text weighs in a reply.
func blockBytes(block mcp.Content) int {
	switch b := block.(type) {
	case *mcp.ImageContent:
		return len(b.Data)
	case *mcp.AudioContent:
		return len(b.Data)
	}
	return 0
}

// runBatchStep replays one call and returns its text, whether it failed, and
// its blocks that are not text (an image chat shows, mcp_call's).
func runBatchStep(ctx context.Context, handle mcp.MethodHandler, book *schemaBook, parent *mcp.CallToolRequest, name string, args json.RawMessage, workspaceID string) (string, bool, []mcp.Content) {
	switch {
	case name == "":
		return "missing tool name", true, nil
	case name == batchToolName:
		return "batch cannot call batch", true, nil
	case book.get(name) == nil:
		return fmt.Sprintf("unknown tool %q", name), true, nil
	}

	args = withWorkspace(args, book.get(name), workspaceID)
	// A step's key named the batch's agent (chatMiddleware); a tool that
	// takes none is not to refuse it, as at the top level.
	if !takesKey[name] {
		args, _ = withoutArgument(args, "as")
	}
	sub := &mcp.CallToolRequest{
		Session: parent.Session,
		Params:  &mcp.CallToolParamsRaw{Name: name, Arguments: args},
		Extra:   parent.Extra,
	}
	res, err := handle(ctx, "tools/call", sub)
	if err != nil {
		return err.Error(), true, nil
	}
	result, ok := res.(*mcp.CallToolResult)
	if !ok || result == nil {
		return "no result", true, nil
	}
	var (
		parts []string
		extra []mcp.Content
	)
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			parts = append(parts, text.Text)
		} else {
			extra = append(extra, content)
		}
	}
	// A step's metadata (a sha256 to pass on, a cursor) would be lost with
	// its structured half, so outside split mode it follows the step's text.
	if !result.IsError && result.StructuredContent != nil && resultModeFrom(ctx) != config.ResultsSplit {
		if raw, err := json.Marshal(result.StructuredContent); err == nil {
			if line := metaLine(raw); line != "" {
				parts = append(parts, line)
			}
		}
	}
	return strings.Join(parts, "\n"), result.IsError, extra
}

// withWorkspace fills workspaceId into a call that accepts one and lacks it.
// Arguments that are not a JSON object are left for the tool to reject.
func withWorkspace(args json.RawMessage, schema *jsonschema.Schema, workspaceID string) json.RawMessage {
	if workspaceID == "" || schema == nil {
		return args
	}
	if _, takes := schema.Properties["workspaceId"]; !takes {
		return args
	}
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte("{}")
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &object); err != nil {
		return args
	}
	for _, key := range []string{"workspaceId", "workspace_id", "workspaceID"} {
		if _, has := object[key]; has {
			return args
		}
	}
	quoted, err := json.Marshal(workspaceID)
	if err != nil {
		return args
	}
	object["workspaceId"] = quoted
	merged, err := json.Marshal(object)
	if err != nil {
		return args
	}
	return merged
}
