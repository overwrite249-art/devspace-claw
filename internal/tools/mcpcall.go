package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// McpCallInput represents the input for the mcp_call tool.
type McpCallInput struct {
	WorkspaceID string         `json:"workspaceId"`
	ConfigFile  string         `json:"configFile,omitempty" jsonschema:"Workspace JSON file with token and url or port (http://127.0.0.1:<port>/mcp); a plain-text file is the token."`
	URL         string         `json:"url,omitempty" jsonschema:"Server endpoint on loopback; overrides configFile's url or port."`
	Tool        string         `json:"tool,omitempty" jsonschema:"Tool to call. Empty: list the server's tools."`
	Arguments   map[string]any `json:"arguments,omitempty" jsonschema:"Arguments object for the tool."`
	Timeout     int            `json:"timeoutSeconds,omitempty" jsonschema:"Seconds to wait: 60 by default, at most 300."`
}

// McpCallOutput represents the output for the mcp_call tool.
type McpCallOutput struct {
	Server  string `json:"server" jsonschema:"Endpoint that answered."`
	Tool    string `json:"tool,omitempty" jsonschema:"Tool that was called; empty for a tool list."`
	IsError bool   `json:"isError,omitempty" jsonschema:"The remote tool reported an error."`
	Images  int    `json:"images,omitempty" jsonschema:"Image contents passed through."`
}

const (
	mcpCallMaxBody     = 16 << 20
	mcpCallDefaultWait = 60
	mcpCallMaxWait     = 300
)

type mcpConn struct {
	Token string `json:"token"`
	URL   string `json:"url"`
	Port  int    `json:"port"`
}

// loadMcpConn reads a connection file: JSON {token, url | port} or a bare token.
func loadMcpConn(path string) (mcpConn, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return mcpConn{}, fmt.Errorf("read configFile: %w", err)
	}
	text := strings.TrimSpace(strings.TrimPrefix(string(data), "\ufeff"))
	var c mcpConn
	if strings.HasPrefix(text, "{") {
		if err := json.Unmarshal([]byte(text), &c); err != nil {
			return mcpConn{}, fmt.Errorf("configFile is not valid JSON: %w", err)
		}
		return c, nil
	}
	c.Token = text
	return c, nil
}

// loopbackURL accepts http(s) URLs whose host is localhost or a loopback IP.
func loopbackURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("url %q: give http://127.0.0.1:<port>/<path>", raw)
	}
	host := u.Hostname()
	if !strings.EqualFold(host, "localhost") {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return "", fmt.Errorf("url %q: only loopback servers (127.0.0.1, ::1, localhost) can be called", raw)
		}
	}
	return u.String(), nil
}

type rpcClient struct {
	http    *http.Client
	url     string
	token   string
	session string
	nextID  int
}

type rpcReply struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// call posts one JSON-RPC message; notifications (no id) expect no reply body.
func (c *rpcClient) call(ctx context.Context, method string, params any, notify bool) (json.RawMessage, error) {
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	if !notify {
		c.nextID++
		msg["id"] = c.nextID
	}
	body, err := json.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", method, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.session != "" {
		req.Header.Set("Mcp-Session-Id", c.session)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w (is the server running?)", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if s := resp.Header.Get("Mcp-Session-Id"); s != "" {
		c.session = s
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, mcpCallMaxBody+1))
	if err != nil {
		return nil, fmt.Errorf("%s: read reply: %w", method, err)
	}
	if len(data) > mcpCallMaxBody {
		return nil, fmt.Errorf("%s: reply larger than %d MiB", method, mcpCallMaxBody>>20)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%s: HTTP %d: token missing or wrong (check configFile)", method, resp.StatusCode)
	}
	if notify {
		return nil, nil
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s: HTTP %d: %s", method, resp.StatusCode, clipText(string(data), 300))
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		data = lastSSEData(data)
	}
	var r rpcReply
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("%s: reply is not JSON-RPC: %s", method, clipText(string(data), 300))
	}
	if r.Error != nil {
		return nil, fmt.Errorf("%s: server error %d: %s", method, r.Error.Code, r.Error.Message)
	}
	return r.Result, nil
}

// lastSSEData returns the data of the last event of an SSE body that holds a JSON-RPC reply.
func lastSSEData(body []byte) []byte {
	var last []byte
	var cur [][]byte
	flush := func() {
		if len(cur) > 0 {
			last = bytes.Join(cur, []byte("\n"))
			cur = nil
		}
	}
	for _, line := range bytes.Split(body, []byte("\n")) {
		line = bytes.TrimRight(line, "\r")
		switch {
		case len(line) == 0:
			flush()
		case bytes.HasPrefix(line, []byte("data:")):
			cur = append(cur, bytes.TrimSpace(line[5:]))
		}
	}
	flush()
	return last
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

type remoteContent struct {
	Type     string          `json:"type"`
	Text     string          `json:"text"`
	Data     string          `json:"data"`
	MimeType string          `json:"mimeType"`
	Resource json.RawMessage `json:"resource"`
}

type remoteResult struct {
	Content           []remoteContent `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent"`
	IsError           bool            `json:"isError"`
}

// convertContent maps the remote result to local content: text and images verbatim, other
// kinds as their JSON; structuredContent only when there is no text (no duplicates).
func convertContent(r remoteResult) ([]mcp.Content, int, error) {
	var out []mcp.Content
	images, texts := 0, 0
	for _, c := range r.Content {
		switch c.Type {
		case "text":
			texts++
			out = append(out, &mcp.TextContent{Text: c.Text})
		case "image":
			data, err := base64.StdEncoding.DecodeString(c.Data)
			if err != nil {
				return nil, 0, fmt.Errorf("image content is not base64: %w", err)
			}
			images++
			out = append(out, &mcp.ImageContent{Data: data, MIMEType: c.MimeType})
		default:
			raw, _ := json.Marshal(c)
			out = append(out, &mcp.TextContent{Text: string(raw)})
		}
	}
	if texts == 0 && len(r.StructuredContent) > 0 && string(r.StructuredContent) != "null" {
		out = append([]mcp.Content{&mcp.TextContent{Text: string(r.StructuredContent)}}, out...)
	}
	if len(out) == 0 {
		out = append(out, &mcp.TextContent{Text: "(empty result)"})
	}
	return out, images, nil
}

// summarizeTools turns a tools/list result into one line per tool.
func summarizeTools(raw json.RawMessage) (string, error) {
	var list struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		return "", fmt.Errorf("tools/list reply: %w", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d tools:\n", len(list.Tools))
	for _, t := range list.Tools {
		args, err := json.Marshal(t.InputSchema.Properties)
		if err != nil {
			args = []byte("{}")
		}
		fmt.Fprintf(&b, "- %s: %s\n  arguments: %s\n", t.Name, t.Description, args)
	}
	return b.String(), nil
}

// McpCall forwards one tool call (or a tool list) to an MCP server on this machine and returns
// its content as is, images included.
func McpCall(ctx context.Context, _ *mcp.CallToolRequest, input McpCallInput, root string) (*mcp.CallToolResult, McpCallOutput, error) {
	fail := func(err error) (*mcp.CallToolResult, McpCallOutput, error) {
		res := &mcp.CallToolResult{}
		res.SetError(err)
		return res, McpCallOutput{}, nil
	}
	var conn mcpConn
	if strings.TrimSpace(input.ConfigFile) != "" {
		abs, err := resolveWorkspacePath(root, input.ConfigFile)
		if err != nil {
			return fail(err)
		}
		if conn, err = loadMcpConn(abs); err != nil {
			return fail(err)
		}
	}
	endpoint := strings.TrimSpace(input.URL)
	if endpoint == "" {
		endpoint = conn.URL
	}
	if endpoint == "" && conn.Port > 0 {
		endpoint = fmt.Sprintf("http://127.0.0.1:%d/mcp", conn.Port)
	}
	if endpoint == "" {
		return fail(errors.New("give url, or configFile with url or port"))
	}
	endpoint, err := loopbackURL(endpoint)
	if err != nil {
		return fail(err)
	}
	wait := input.Timeout
	if wait <= 0 {
		wait = mcpCallDefaultWait
	}
	wait = min(wait, mcpCallMaxWait)
	ctx, cancel := context.WithTimeout(ctx, time.Duration(wait)*time.Second)
	defer cancel()

	c := &rpcClient{http: &http.Client{
		Transport: &http.Transport{Proxy: nil},
		// Only the first URL was checked for loopback, and a 307 re-posts the
		// body (tool and arguments) wherever it points. MCP endpoints do not
		// redirect, so none is followed.
		CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			return fmt.Errorf("the server answered with a redirect to %s; mcp_call does not follow redirects, so give that server's own url if it is on loopback", req.URL.Redacted())
		},
	}, url: endpoint, token: conn.Token}
	if _, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "mcp-coder", "version": "1"},
	}, false); err != nil {
		return fail(err)
	}
	if _, err := c.call(ctx, "notifications/initialized", nil, true); err != nil {
		return fail(err)
	}
	out := McpCallOutput{Server: endpoint, Tool: input.Tool}
	if strings.TrimSpace(input.Tool) == "" {
		raw, err := c.call(ctx, "tools/list", map[string]any{}, false)
		if err != nil {
			return fail(err)
		}
		text, err := summarizeTools(raw)
		if err != nil {
			return fail(err)
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, out, nil
	}
	args := input.Arguments
	if args == nil {
		args = map[string]any{}
	}
	raw, err := c.call(ctx, "tools/call", map[string]any{"name": input.Tool, "arguments": args}, false)
	if err != nil {
		return fail(err)
	}
	var r remoteResult
	if err := json.Unmarshal(raw, &r); err != nil {
		return fail(fmt.Errorf("tools/call reply: %w", err))
	}
	content, images, err := convertContent(r)
	if err != nil {
		return fail(err)
	}
	out.IsError, out.Images = r.IsError, images
	return &mcp.CallToolResult{Content: content, IsError: r.IsError}, out, nil
}
