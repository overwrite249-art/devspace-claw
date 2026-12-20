package server

import (
	"context"
	"strings"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp_coder/internal/tools"
)

// This file stamps each tool call with the caller's name, used in lock and job
// messages and on chat messages the agent posts.

// callerMiddleware stamps the calling agent onto the context.
//
// Doing this as middleware rather than in each handler is the point: a tool
// added later is attributed without anyone remembering to wire it up, and
// there is exactly one place where the behaviour lives.
func callerMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if !ok {
			// initialize, tools/list, pings and notifications need none of this.
			return next(ctx, method, req)
		}

		id, label := callerKey(ctx, call)
		ctx = tools.WithAgent(ctx, id, label)

		return next(ctx, method, req)
	}
}

// callerKey is who a call is for the tools' bookkeeping (locks, jobs): an
// agent that joined the chat by its name (chat.go), anyone else as
// callerIdentity says, in a namespace of its own (tools.ClientPrefix): a
// client that called itself "Apollo" in its clientInfo owned the jobs of the
// agent that joined as Apollo, and could stop them (TODO #63). Agent names
// cannot hold the prefix's ':'.
func callerKey(ctx context.Context, call *mcp.CallToolRequest) (id, label string) {
	if cc, ok := chatCallFrom(ctx); ok && cc.who() != "" {
		return cc.who(), cc.who()
	}
	id, label = callerIdentity(call)
	return tools.ClientPrefix + id, label
}

// callerIdentity names the agent behind one call.
//
// The endpoint runs stateless, so every request arrives on a fresh session and
// the session id says nothing about who is calling: keying on it made one agent
// look like a crowd. The client's
// own name is the stable key; clients that send none share one identity, which
// is right for the normal case of a single agent working at a time.
// maxClientLabel bounds a client's own name, as an agent's is bounded.
const maxClientLabel = 40

// clientLabel is a client's own name as the server shows it: one line of
// printable characters, 40 at most. It goes into job owners and the room's
// announcements, where a line break in it forged a line of its own in every
// agent's replies (Apollo F16, TODO #99).
func clientLabel(name string) string {
	var b strings.Builder
	n := 0
	for _, r := range strings.Join(strings.Fields(name), " ") {
		if !unicode.IsPrint(r) || r == '`' {
			continue
		}
		if n == maxClientLabel {
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

func callerIdentity(call *mcp.CallToolRequest) (id, label string) {
	if call == nil || call.Session == nil {
		return "", ""
	}
	if params := call.Session.InitializeParams(); params != nil && params.ClientInfo != nil {
		label = clientLabel(params.ClientInfo.Title)
		if label == "" {
			label = clientLabel(params.ClientInfo.Name)
		}
	}
	if label == "" {
		return "agent", ""
	}
	return label, label
}
