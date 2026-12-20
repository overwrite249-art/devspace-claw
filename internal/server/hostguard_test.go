package server

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A web page can point a name of its own at 127.0.0.1 (DNS rebinding) and call
// the tools from a browser on this machine. The SDK's guard against it is off,
// as it refused the tunnel too, so a request that reaches a loopback address
// is served only under this machine's names and the tunnel's.
func TestARequestUnderAForeignNameIsRefused(t *testing.T) {
	srv, _ := chatServer(t)
	srv.cfg.PublicBaseURL = "https://mcp.example.com"
	inner := http.NewServeMux()
	inner.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	handler := srv.routes(inner)
	loopback := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 7676}
	lan := &net.TCPAddr{IP: net.IPv4(192, 168, 1, 5), Port: 7676}
	for _, tt := range []struct {
		host  string
		local net.Addr
		want  int
	}{
		{"evil.example:7676", loopback, http.StatusForbidden},
		{"evil.example", loopback, http.StatusForbidden},
		{"127.0.0.1:7676", loopback, http.StatusTeapot},
		{"localhost:7676", loopback, http.StatusTeapot},
		{"[::1]:7676", loopback, http.StatusTeapot},
		{"MCP.example.com", loopback, http.StatusTeapot},
		{"quiet-words-here.trycloudflare.com", loopback, http.StatusTeapot},
		// As the SDK guards it: what reached a loopback address.
		{"evil.example:7676", lan, http.StatusTeapot},
	} {
		r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}"))
		r.Host = tt.host
		r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, tt.local))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tt.want {
			t.Errorf("Host %s at %s: %d, want %d", tt.host, tt.local, w.Code, tt.want)
		}
	}
}

// Every agent reaches the server through its named tunnel, whose hostname
// only the config names (publicBaseUrl: cloudflared never reports it). It is
// known from the start, before the tunnel is up, written with or without its
// scheme; and only Host counts, not what cloudflared or a page puts in
// X-Forwarded-Host.
func TestTheNamedTunnelsHostnameIsKnownFromTheConfig(t *testing.T) {
	loopback := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 7676}
	for _, public := range []string{"https://mcp-8f3c2a.example.org", "https://mcp-8f3c2a.example.org/", "mcp-8f3c2a.example.org"} {
		srv, _ := chatServer(t)
		srv.cfg.PublicBaseURL = public
		srv.tunnelURL = "" // the tunnel is not up yet
		inner := http.NewServeMux()
		inner.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
		handler := srv.routes(inner)
		for _, tt := range []struct {
			host, forwarded string
			want            int
		}{
			{"mcp-8f3c2a.example.org", "", http.StatusTeapot},
			{"mcp-8f3c2a.example.org", "evil.example", http.StatusTeapot},
			{"evil.example", "mcp-8f3c2a.example.org", http.StatusForbidden},
		} {
			r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader("{}"))
			r.Host = tt.host
			if tt.forwarded != "" {
				r.Header.Set("X-Forwarded-Host", tt.forwarded)
			}
			r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, loopback))
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tt.want {
				t.Errorf("publicBaseUrl %q, Host %s, X-Forwarded-Host %q: %d, want %d", public, tt.host, tt.forwarded, w.Code, tt.want)
			}
		}
	}
}
