package server

import (
	"context"
	"fmt"
	"runtime/debug"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog/log"
)

// recoverMiddleware turns a panic in a handler into an error answer. The SDK
// runs each request on its own goroutine without a recover, so one bug in one
// tool would otherwise end the whole server and every session on it. It is
// installed innermost, so a batch loses only the step that failed, and
// outermost, for the middleware itself.
func recoverMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (result mcp.Result, err error) {
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			tool := ""
			if call, ok := req.(*mcp.CallToolRequest); ok && call.Params != nil {
				tool = call.Params.Name
			}
			log.Error().Str("method", method).Str("tool", tool).Str("panic", fmt.Sprint(p)).
				Str("stack", string(debug.Stack())).Msg("handler_panic")
			failure := fmt.Errorf("internal error (a bug in the server, which kept running; the server log has the details): %v", p)
			if method != "tools/call" {
				result, err = nil, failure
				return
			}
			answer := &mcp.CallToolResult{}
			answer.SetError(failure)
			result, err = answer, nil
		}()
		return next(ctx, method, req)
	}
}
