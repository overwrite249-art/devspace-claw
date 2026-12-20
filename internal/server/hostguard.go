package server

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// hostGuard refuses a request that reached a loopback address under a name
// that is neither this machine's nor the tunnel's. That is what a web page gets
// by DNS rebinding, its own name pointed at 127.0.0.1, to call the tools from a
// browser on this machine: with no token, a remote shell for any page visited.
// The SDK has this guard, but it refused the tunnel as well (cloudflared
// connects from loopback under the public name), so the SDK's is off and this
// one knows the public names. A page cannot choose the Host its browser sends.
func (s *Server) hostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
		if ok && local != nil && isLoopbackHost(local.String()) && !s.knownHost(r.Host) {
			http.Error(w, fmt.Sprintf("Forbidden: invalid Host header %q", r.Host), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// hostName is a Host header's or an address's name, without its port or the
// brackets of an IPv6 address, in lower case.
func hostName(host string) string {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return strings.ToLower(strings.Trim(host, "[]"))
}

// isLoopbackHost reports whether a host names this machine: localhost or a
// loopback address.
func isLoopbackHost(host string) bool {
	name := hostName(host)
	if name == "localhost" {
		return true
	}
	ip := net.ParseIP(name)
	return ip != nil && ip.IsLoopback()
}

// knownHost reports whether a request's Host is one this server answers to:
// this machine, the configured public address (publicBaseUrl, which names a
// named tunnel's hostname, known before the tunnel is up), or the tunnel's.
// A quick tunnel's name changes when it restarts, and no page can point a
// name under trycloudflare.com at this machine, so every one of those is
// known. Only Host counts: X-Forwarded-Host is the sender's to write.
func (s *Server) knownHost(host string) bool {
	if isLoopbackHost(host) {
		return true
	}
	name := hostName(host)
	if strings.HasSuffix(name, ".trycloudflare.com") {
		return true
	}
	for _, public := range []string{s.cfg.PublicBaseURL, s.publicURL()} {
		public = strings.TrimSpace(public)
		if public != "" && !strings.Contains(public, "://") {
			public = "https://" + public
		}
		if u, err := url.Parse(public); err == nil && u.Hostname() != "" && strings.EqualFold(u.Hostname(), name) {
			return true
		}
	}
	return false
}
