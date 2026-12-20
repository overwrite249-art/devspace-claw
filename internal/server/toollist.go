package server

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// slimListMiddleware removes output schemas from what tools/list advertises.
//
// They were about half of the list, and a model never needs them: every answer
// already carries its result as text, and the structured part is a handful of
// small fields. Clients that put the tool list into the prompt were paying for
// tens of kilobytes of schema on every session. The server still validates its
// own structured output against the schema it holds; only the advertisement
// is smaller.
func slimListMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		result, err := next(ctx, method, req)
		list, ok := result.(*mcp.ListToolsResult)
		if err != nil || !ok || list == nil {
			return result, err
		}

		// Copies, because the registered tools are shared with every session.
		slim := make([]*mcp.Tool, len(list.Tools))
		for i, tool := range list.Tools {
			copied := *tool
			copied.OutputSchema = nil
			slim[i] = &copied
		}
		return &mcp.ListToolsResult{Tools: slim, NextCursor: list.NextCursor, Meta: list.Meta}, nil
	}
}
