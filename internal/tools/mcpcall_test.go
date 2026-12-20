package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// fakeMcp is a minimal MCP server on loopback: bearer token, session id, one tool that returns
// text plus an image, one that fails, and an SSE answer for "sse".
func fakeMcp(t *testing.T, token string) (*httptest.Server, *[]string) {
	t.Helper()
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var msg struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(body, &msg); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		methods = append(methods, msg.Method)
		if msg.Method != "initialize" && r.Header.Get("Mcp-Session-Id") != "s1" {
			http.Error(w, "no session", http.StatusBadRequest)
			return
		}
		if msg.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result any
		switch msg.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "s1")
			result = map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}}
		case "tools/list":
			result = map[string]any{"tools": []any{map[string]any{"name": "shot", "description": "Screenshot.",
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"hwnd": map[string]any{"type": "string"}}}}}}
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			switch p.Name {
			case "shot":
				result = map[string]any{"content": []any{
					map[string]any{"type": "text", "text": fmt.Sprintf("hwnd=%v", p.Arguments["hwnd"])},
					map[string]any{"type": "image", "mimeType": "image/png", "data": base64.StdEncoding.EncodeToString([]byte("PNGDATA"))},
				}, "structuredContent": map[string]any{"path": "x.png"}}
			case "structured":
				result = map[string]any{"content": []any{}, "structuredContent": map[string]any{"ok": true}}
			case "broken":
				result = map[string]any{"content": []any{map[string]any{"type": "text", "text": "it broke"}}, "isError": true}
			case "sse":
				w.Header().Set("Content-Type", "text/event-stream")
				reply, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": *msg.ID,
					"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "via sse"}}}})
				_, _ = fmt.Fprintf(w, "event: message\r\ndata: %s\r\n\r\n", reply)
				return
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": *msg.ID, "error": map[string]any{"code": -32602, "message": "unknown tool " + p.Name}})
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": *msg.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv, &methods
}

func writeConn(t *testing.T, root, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func callText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func TestMcpCallPassesTextAndImages(t *testing.T) {
	srv, methods := fakeMcp(t, "tok")
	root := t.TempDir()
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	writeConn(t, root, "conn.json", `{"port": `+port+`, "token": "tok"}`)

	res, out, err := McpCall(context.Background(), nil, McpCallInput{ConfigFile: "conn.json", Tool: "shot", Arguments: map[string]any{"hwnd": "0x12"}}, root)
	if err != nil || res.IsError {
		t.Fatalf("call failed: %v %s", err, callText(res))
	}
	if len(res.Content) != 2 || callText(res) != "hwnd=0x12" {
		t.Fatalf("content = %d items, text %q; want text + image without structured duplicate", len(res.Content), callText(res))
	}
	img, ok := res.Content[1].(*mcp.ImageContent)
	if !ok || string(img.Data) != "PNGDATA" || img.MIMEType != "image/png" {
		t.Fatalf("image not passed through: %#v", res.Content[1])
	}
	if out.Images != 1 || !strings.HasPrefix(out.Server, "http://127.0.0.1:") {
		t.Fatalf("output = %+v", out)
	}
	if got := strings.Join(*methods, ","); got != "initialize,notifications/initialized,tools/call" {
		t.Fatalf("methods = %s", got)
	}
}

func TestMcpCallVariants(t *testing.T) {
	srv, _ := fakeMcp(t, "tok")
	root := t.TempDir()
	writeConn(t, root, "token.txt", "\ufefftok\r\n")
	writeConn(t, root, "url.json", `{"url": "`+srv.URL+`", "token": "tok"}`)
	writeConn(t, root, "wrong.json", `{"url": "`+srv.URL+`", "token": "nope"}`)

	tests := []struct {
		name      string
		in        McpCallInput
		wantError bool
		want      string
	}{
		{"tool list", McpCallInput{ConfigFile: "url.json"}, false, "- shot: Screenshot.\n  arguments: {\"hwnd\":{\"type\":\"string\"}}"},
		{"plain token file plus url", McpCallInput{ConfigFile: "token.txt", URL: srv.URL, Tool: "sse"}, false, "via sse"},
		{"structured only becomes text", McpCallInput{ConfigFile: "url.json", Tool: "structured"}, false, `{"ok":true}`},
		{"remote tool error", McpCallInput{ConfigFile: "url.json", Tool: "broken"}, true, "it broke"},
		{"rpc error", McpCallInput{ConfigFile: "url.json", Tool: "missing"}, true, "unknown tool missing"},
		{"wrong token", McpCallInput{ConfigFile: "wrong.json", Tool: "shot"}, true, "token missing or wrong"},
		{"no endpoint", McpCallInput{Tool: "shot"}, true, "give url"},
		{"not loopback", McpCallInput{URL: "http://example.com/mcp", Tool: "shot"}, true, "only loopback"},
		{"bad scheme", McpCallInput{URL: "file:///etc/passwd"}, true, "give http://"},
		{"config outside workspace", McpCallInput{ConfigFile: "../x.json"}, true, "outside the workspace"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, _, err := McpCall(context.Background(), nil, tt.in, root)
			if err != nil {
				t.Fatalf("transport error: %v", err)
			}
			text := callText(res)
			if res.IsError != tt.wantError {
				t.Fatalf("IsError = %v, want %v (%s)", res.IsError, tt.wantError, text)
			}
			if !strings.Contains(text, tt.want) {
				t.Fatalf("text %q does not contain %q", text, tt.want)
			}
		})
	}
}

func TestLastSSEData(t *testing.T) {
	got := string(lastSSEData([]byte("event: a\ndata: {\"x\":1}\n\nevent: b\r\ndata: {\"y\":\r\ndata: 2}\r\n\r\n")))
	if got != "{\"y\":\n2}" {
		t.Fatalf("lastSSEData = %q", got)
	}
}
