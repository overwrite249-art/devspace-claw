package server

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp_coder/internal/config"
	"mcp_coder/internal/tools"
)

// Clients disagree about what of a tool result reaches the model. Some show
// only the text content, some only the structured content whenever there is
// any, and some both. A server that splits its answer between the two halves
// (the text in one, metadata in the other) is half invisible to the second
// kind: every bash output, file read and chat notice vanished there, and only
// errors, which carry no structured content, got through.
//
// So every result is shaped once, on its way out, for the client's kind:
// merged (the default) repeats the text inside the structured content as its
// first field, split keeps the old shape for clients that show both halves,
// and text drops the structured content for a compact metadata line.

// resultsMetaKey lets one call pick its shape, for a client that knows what it
// shows: {"_meta": {"mcp-coder/results": "split"}}.
const resultsMetaKey = "mcp-coder/results"

type resultModeKey struct{}

// resultModeFrom is the shape the current call's result will take.
func resultModeFrom(ctx context.Context) config.ResultMode {
	if mode, ok := ctx.Value(resultModeKey{}).(config.ResultMode); ok {
		return mode
	}
	return config.ResultsSplit
}

// resultMode is the configured mode, unless the call asks for another.
func (s *Server) resultMode(meta mcp.Meta) config.ResultMode {
	if raw, ok := meta[resultsMetaKey].(string); ok && strings.TrimSpace(raw) != "" {
		return config.NormalizeResultMode(config.ResultMode(raw))
	}
	if mode, ok := s.results.Load().(config.ResultMode); ok {
		return mode
	}
	if s.cfg == nil {
		return config.ResultsMerged
	}
	return config.NormalizeResultMode(s.cfg.Results)
}

// resultsMiddleware is the outermost layer, so it shapes the answer the client
// receives, chat notices included.
func (s *Server) resultsMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || call.Params == nil {
			return next(ctx, method, req)
		}
		mode := s.resultMode(call.Params.Meta)
		ctx = context.WithValue(ctx, resultModeKey{}, mode)
		result, err := next(ctx, method, req)
		if toolResult, ok := result.(*mcp.CallToolResult); ok && toolResult != nil && err == nil {
			shapeResult(toolResult, mode)
		}
		return result, err
	}
}

// shapeResult fits one result to mode. A result without structured content,
// an error for one, is the same in every mode.
func shapeResult(result *mcp.CallToolResult, mode config.ResultMode) {
	if result.StructuredContent == nil || mode == config.ResultsSplit {
		return
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		return
	}
	switch mode {
	case config.ResultsText:
		result.StructuredContent = nil
		if line := metaLine(raw); line != "" {
			result.Content = append(result.Content, &mcp.TextContent{Text: line})
		}
	default:
		if text := contentText(result); text != "" {
			result.StructuredContent = withText(raw, text)
		}
	}
}

// contentText is the text content of a result, its blocks joined.
func contentText(result *mcp.CallToolResult) string {
	var parts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok && text.Text != "" {
			parts = append(parts, text.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// withText puts text first in a structured result: {"text": ..., the rest}.
// An object that has a text field already is left alone; anything that is not
// an object becomes {"text": ..., "data": ...}.
func withText(raw json.RawMessage, text string) json.RawMessage {
	quoted, err := json.Marshal(text)
	if err != nil {
		return raw
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '{' {
		out := append([]byte(`{"text":`), quoted...)
		out = append(out, `,"data":`...)
		out = append(out, trimmed...)
		return append(out, '}')
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(trimmed, &fields) != nil {
		return raw
	}
	if _, ok := fields["text"]; ok {
		return raw
	}
	out := append([]byte(`{"text":`), quoted...)
	if rest := bytes.TrimSpace(trimmed[1:]); len(rest) > 1 {
		out = append(out, ',')
		out = append(out, rest...)
		return out
	}
	return append(out, '}')
}

// jobNoticeMiddleware puts the news of background jobs that ended at the top
// of a reply, once. A reply slower than the tunnel's budget may never arrive,
// so it carries none; the next one will.
func jobNoticeMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if !ok {
			return next(ctx, method, req)
		}
		// Only the caller's own jobs are its news.
		owner, _ := callerKey(ctx, call)
		started := time.Now()
		result, err := next(ctx, method, req)
		toolResult, ok := result.(*mcp.CallToolResult)
		if err != nil || !ok || toolResult == nil || time.Since(started) > deliveryBudget {
			return result, err
		}
		if notice := tools.EndedJobsNotice(tools.TakeEndedJobs(owner)); notice != "" {
			toolResult.Content = append([]mcp.Content{&mcp.TextContent{Text: notice}}, toolResult.Content...)
		}
		return result, err
	}
}

// metaLine renders structured metadata as one compact line under the text;
// an empty object says nothing and is left out.
func metaLine(raw json.RawMessage) string {
	var compact bytes.Buffer
	if json.Compact(&compact, raw) != nil {
		return ""
	}
	if s := compact.String(); s != "{}" && s != "null" {
		return "[meta] " + s
	}
	return ""
}
