package server

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp_coder/internal/config"
	"mcp_coder/internal/workspace"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func captureTunnelOutput(t *testing.T) string {
	t.Helper()
	originalStdout := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	t.Cleanup(func() { os.Stdout = originalStdout })

	printTunnelURL("https://example.trycloudflare.com")
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = originalStdout

	var output bytes.Buffer
	if _, err := output.ReadFrom(reader); err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	return output.String()
}

func TestTunnelOutputIsPlainEnglishWhenPiped(t *testing.T) {
	text := captureTunnelOutput(t)
	for _, expected := range []string{"TUNNEL ACTIVE", "The MCP server URL for your client", "/mcp", "https://example.trycloudflare.com"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("tunnel output does not contain %q:\n%s", expected, text)
		}
	}
	if strings.Contains(text, "\x1b") {
		t.Fatalf("piped tunnel output must not contain colour codes:\n%q", text)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestStreamableMCPStaysUsableAcrossRepeatedRequests(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{t.TempDir()}

	server := &Server{
		cfg:      cfg,
		registry: workspace.NewRegistry(cfg),
	}
	httpServer := httptest.NewServer(server.streamableMCPHandler())
	defer httpServer.Close()

	ctx := context.Background()
	client := mcp.NewClient(&mcp.Implementation{Name: "regression-test", Version: "1.0.0"}, nil)
	httpClient := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			clone.Header.Del("Mcp-Session-Id")
			return http.DefaultTransport.RoundTrip(clone)
		}),
	}
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   httpServer.URL,
		HTTPClient: httpClient,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = session.Close() }()

	for request := 1; request <= 25; request++ {
		result, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatalf("request %d failed: %v", request, err)
		}
		if len(result.Tools) < 2 {
			t.Fatalf("request %d returned only %d tools", request, len(result.Tools))
		}
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "open_workspace",
		Arguments: map[string]any{"path": "default"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("open_workspace returned an MCP error: %#v", result.Content)
	}
}

func TestStreamableMCPThroughSessionDroppingProxyAndReconnects(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "fixture.txt"), []byte("proxy reconnect test"), 0600); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{root}

	server := &Server{
		cfg:      cfg,
		registry: workspace.NewRegistry(cfg),
	}
	upstream := httptest.NewServer(server.streamableMCPHandler())
	defer upstream.Close()

	upstreamURL, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	proxyHandler := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(upstreamURL)
		pr.Out.Header.Del("Mcp-Session-Id")
		pr.Out.Close = true
	}}

	proxy := httptest.NewServer(proxyHandler)
	defer proxy.Close()

	httpClient := &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true},
	}
	defer httpClient.CloseIdleConnections()

	ctx := context.Background()
	for reconnect := 1; reconnect <= 10; reconnect++ {
		client := mcp.NewClient(&mcp.Implementation{
			Name:    "proxy-reconnect-test",
			Version: "1.0.0",
		}, nil)
		session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:   proxy.URL,
			HTTPClient: httpClient,
		}, nil)
		if err != nil {
			t.Fatalf("reconnect %d failed: %v", reconnect, err)
		}

		for call := 1; call <= 10; call++ {
			result, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name: "read",
				Arguments: map[string]any{
					"workspaceId": "default",
					"path":        "fixture.txt",
				},
			})
			if err != nil {
				_ = session.Close()
				t.Fatalf("reconnect %d, tool call %d failed: %v", reconnect, call, err)
			}
			if result.IsError {
				_ = session.Close()
				t.Fatalf("reconnect %d, tool call %d returned an MCP error: %#v", reconnect, call, result.Content)
			}
		}

		if err := session.Close(); err != nil {
			t.Fatalf("reconnect %d close failed: %v", reconnect, err)
		}
	}
}

// TestNewProtectsTheServersOwnFiles: the server tells the path checks which
// files are its own (D#1233), so a root that holds them still cannot reach the
// token, the state or the tunnel credentials through the file tools.
func TestNewProtectsTheServersOwnFiles(t *testing.T) {
	t.Cleanup(workspace.SetProtected(nil))
	root := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{root}
	cfg.ConfigDir = filepath.Join(root, "conf")
	cfg.StateDir = filepath.Join(root, "state")
	cfg.Tunnel.Credentials = "../creds.json"
	if _, err := New(cfg); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"conf/config.json", "state/workspaces.json", "creds.json"} {
		if _, err := workspace.ResolvePath(path, root, []string{root}); err == nil {
			t.Errorf("%s is reachable through the file tools", path)
		}
	}
	if _, err := workspace.ResolvePath("main.go", root, []string{root}); err != nil {
		t.Errorf("an ordinary file is refused: %v", err)
	}
}

// TestOpenWorkspaceSaysWhatItLeftOutOfAnInstructionFile: a cut AGENTS.md or one
// that was not read is named in the reply, so the agent knows to read on.
func TestOpenWorkspaceSaysWhatItLeftOutOfAnInstructionFile(t *testing.T) {
	srv, session := chatServer(t)
	root := srv.cfg.AllowedRoots[0]
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), bytes.Repeat([]byte("rule\n"), 40000), 0o600); err != nil {
		t.Fatal(err)
	}
	opened := callTool(t, session, "open_workspace", map[string]any{"path": root}, nil)
	text := opened.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "[AGENTS.md: cut at") || len(text) > 80<<10 {
		t.Errorf("reply of %d bytes should hold a cut AGENTS.md and say so:\n%.300s", len(text), text)
	}
}

// TestAChangeIsNeverSentToTheDefaultRootByFallback (Circe, Zeus #1715): right
// after a restart nothing is open, and an anonymous "latest" or "default" fell
// back to the default root (Mike's backup drive here): a bash or remove sent
// that way ran there. A tool that changes files or runs commands now refuses
// the fallback; a read still takes it, with the notice.
func TestAChangeIsNeverSentToTheDefaultRootByFallback(t *testing.T) {
	for _, id := range []string{"latest", "default", ""} {
		t.Run("workspaceId "+id, func(t *testing.T) {
			srv, session := chatServer(t)
			root := srv.cfg.AllowedRoots[0]
			if err := os.WriteFile(filepath.Join(root, "kept.txt"), []byte("kept"), 0o600); err != nil {
				t.Fatal(err)
			}
			changes := []struct {
				tool string
				args map[string]any
			}{
				{"bash", map[string]any{"command": "echo ran > ran.txt"}},
				{"write", map[string]any{"path": "new.txt", "content": "x"}},
				{"remove", map[string]any{"path": "kept.txt"}},
				{"mkdir", map[string]any{"path": "made"}},
			}
			for _, c := range changes {
				c.args["workspaceId"] = id
				res := callTool(t, session, c.tool, c.args, nil)
				if !res.IsError || !strings.Contains(resultText(res), "open_workspace") {
					t.Errorf("%s with workspaceId %q was not refused:\n%s", c.tool, id, resultText(res))
				}
			}
			for _, name := range []string{"ran.txt", "new.txt", "made"} {
				if _, err := os.Stat(filepath.Join(root, name)); err == nil {
					t.Errorf("%s was created in the default root", name)
				}
			}
			if _, err := os.Stat(filepath.Join(root, "kept.txt")); err != nil {
				t.Errorf("kept.txt was removed from the default root: %v", err)
			}

			read := callTool(t, session, "read", map[string]any{"workspaceId": id, "path": "kept.txt"}, nil)
			if read.IsError || !strings.Contains(resultText(read), "kept") {
				t.Errorf("a read with workspaceId %q should still fall back:\n%s", id, resultText(read))
			}
			// Once the caller opened a folder, its latest is that folder.
			callTool(t, session, "open_workspace", map[string]any{"path": root}, nil)
			if res := callTool(t, session, "bash", map[string]any{"workspaceId": "latest", "command": "echo ok"}, nil); res.IsError {
				t.Errorf("bash with latest after open_workspace: %s", resultText(res))
			}
		})
	}
}
