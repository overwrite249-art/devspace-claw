package tools

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestMcpCallDoesNotFollowRedirects: only the first URL was checked for
// loopback, and a 307 re-posts the JSON-RPC body (tool and arguments)
// wherever it points, off the machine included.
func TestMcpCallDoesNotFollowRedirects(t *testing.T) {
	var hits atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	t.Cleanup(second.Close)

	for _, location := range []string{second.URL + "/mcp", "http://192.0.2.1/mcp"} {
		first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, location, http.StatusTemporaryRedirect)
		}))
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		res, _, err := McpCall(ctx, nil, McpCallInput{URL: first.URL + "/mcp", Tool: "shot"}, t.TempDir())
		cancel()
		first.Close()
		if err != nil {
			t.Fatal(err)
		}
		if text := callText(res); !res.IsError || !strings.Contains(text, "redirect") {
			t.Errorf("redirect to %s: IsError %v, %q; want a refusal that names the redirect", location, res.IsError, text)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the redirect target was reached %d time(s)", n)
	}
}
