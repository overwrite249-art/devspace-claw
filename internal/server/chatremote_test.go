package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"mcp_coder/internal/chat"
	"mcp_coder/internal/chatauth"
	"mcp_coder/internal/config"
	"mcp_coder/internal/workspace"
)

const (
	tunnelHostName = "chat.example.org"
	phonePassword  = "correct horse battery"
	// phoneIP is the phone on the home Wi-Fi; lanAt is where the PC's LAN
	// listener is bound in the tests (TODO #1001).
	phoneIP = "192.168.1.30"
)

var lanAt = netip.MustParseAddrPort("192.168.1.10:7677")

// remoteServer is a chat server with a named tunnel and its LAN listener
// bound at lanAt over TLS (no real socket: the tests call lanHandler), with a
// password set unless bare, and no wait after a failed sign-in.
func remoteServer(t *testing.T, bare bool) *Server {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{t.TempDir()}
	cfg.StateDir = t.TempDir()
	cfg.ConfigDir = t.TempDir()
	cfg.PublicBaseURL = "https://" + tunnelHostName
	t.Setenv("MCP_CODER_HINT_DIR", t.TempDir())
	if !bare {
		hash, err := chatauth.HashPassword(phonePassword)
		if err != nil {
			t.Fatal(err)
		}
		if err := chatauth.SaveSecret(cfg.ConfigDir, chatauth.PasswordFile, hash); err != nil {
			t.Fatal(err)
		}
	}
	srv := &Server{cfg: cfg, registry: workspace.NewRegistry(cfg)}
	srv.openChat()
	if srv.chat == nil || srv.remote == nil {
		t.Fatal("chat did not open")
	}
	srv.remote.sleep = func(time.Duration) {}
	t.Cleanup(srv.closeChat)
	// The watcher openChat started finds chat.lan off; the tests' listener
	// is bound by hand instead.
	srv.closeLAN()
	lanNetwork(t, "192.168.1.10/24")
	// As applyLAN leaves it: the adapters just read, lanAt among them.
	srv.lan = &lanChat{stop: make(chan struct{}), bound: []netip.AddrPort{lanAt}, print: "AB:CD",
		nets:    map[netip.AddrPort]netip.Prefix{lanAt: netip.MustParsePrefix("192.168.1.0/24")},
		checked: time.Now(), live: []netip.Addr{lanAt.Addr()}}
	return srv
}

// lanRequest is a request as the LAN listener's connection gives it: from
// remote, arrived on lanAt.
func lanRequest(method, path, body, remote string) *http.Request {
	return lanRequestAt(lanAt, method, path, body, remote)
}

// lanRequestAt is lanRequest arrived on at.
func lanRequestAt(at netip.AddrPort, method, path, body, remote string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr, r.Host = remote, at.String()
	return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, net.TCPAddrFromAddrPort(at)))
}

// plainLAN makes srv's LAN listener plain HTTP (chat.lanTLS = off).
func plainLAN(srv *Server) {
	srv.lan.mu.Lock()
	srv.lan.plain = true
	srv.lan.mu.Unlock()
}

// phone sends what a phone on the home Wi-Fi sends to the LAN listener: from
// its private address, under the bound address as Host; writes with the
// page's headers and origin.
type phone struct {
	t       *testing.T
	handler http.Handler
	ip      string
	origin  string
	cookie  *http.Cookie
	header  map[string]string
	at      netip.AddrPort // the bound address it reaches
}

func newPhone(t *testing.T, srv *Server) *phone {
	scheme := "https://"
	if _, plain := srv.lanBound(); plain {
		scheme = "http://"
	}
	return &phone{t: t, handler: srv.lanHandler(), ip: phoneIP, origin: scheme + lanAt.String(), at: lanAt}
}

func (p *phone) do(method, path, body string) *httptest.ResponseRecorder {
	p.t.Helper()
	r := lanRequestAt(p.at, method, path, body, net.JoinHostPort(p.ip, "50000"))
	for k, v := range p.header {
		r.Header.Set(k, v)
	}
	r.Header.Set("User-Agent", "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1")
	if method == http.MethodPost {
		r.Header.Set("Origin", p.origin)
		r.Header.Set("X-Chat", "1")
		r.Header.Set("Content-Type", "application/json")
	}
	if p.cookie != nil {
		r.AddCookie(p.cookie)
	}
	w := httptest.NewRecorder()
	p.handler.ServeHTTP(w, r)
	return w
}

// signIn signs the phone in and keeps its cookie.
func (p *phone) signIn(password, code string) *httptest.ResponseRecorder {
	p.t.Helper()
	body, _ := json.Marshal(map[string]string{"password": password, "code": code})
	w := p.do(http.MethodPost, "/chat/api/login", string(body))
	for _, c := range w.Result().Cookies() {
		if c.Name == sessionCookie || c.Name == lanCookie {
			p.cookie = c
		}
	}
	return w
}

func TestTheChatStaysAtThePCWithoutAPassword(t *testing.T) {
	p := newPhone(t, remoteServer(t, true))
	w := p.do(http.MethodGet, "/chat", "")
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "mcp-coder config chat-password") {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if w := p.signIn(phonePassword, ""); w.Code != http.StatusForbidden {
		t.Errorf("sign-in without a password set: %d", w.Code)
	}
}

func TestAPhoneSignsInAndChats(t *testing.T) {
	srv := remoteServer(t, false)
	p := newPhone(t, srv)

	page := p.do(http.MethodGet, "/chat", "")
	// No HSTS: browsers ignore it for an IP address (RFC 6797 8.1.1).
	if page.Code != http.StatusOK || page.Header().Get("Strict-Transport-Security") != "" {
		t.Fatalf("the page: %d, HSTS %q", page.Code, page.Header().Get("Strict-Transport-Security"))
	}
	if w := p.do(http.MethodGet, "/chat/api/poll?init=1", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("a poll before signing in: %d", w.Code)
	}
	if w := p.do(http.MethodGet, "/chat/api/session", ""); !strings.Contains(w.Body.String(), `"signedIn":false`) || !strings.Contains(w.Body.String(), `"code":false`) {
		t.Errorf("session before: %s", w.Body.String())
	}
	if w := p.signIn("wrong horse battery", ""); w.Code != http.StatusUnauthorized || p.cookie != nil {
		t.Fatalf("a wrong password: %d, cookie %v", w.Code, p.cookie)
	}
	w := p.signIn(phonePassword, "")
	if w.Code != http.StatusOK || p.cookie == nil {
		t.Fatalf("sign-in: %d %s", w.Code, w.Body.String())
	}
	c := p.cookie
	if c.Name != sessionCookie || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" || c.MaxAge != 7*24*3600 {
		t.Errorf("cookie %+v: want __Host-, Secure, HttpOnly, SameSite=Strict, Path=/, no Domain, 7 days", c)
	}
	if w := p.do(http.MethodGet, "/chat/api/poll?init=1", ""); w.Code != http.StatusOK {
		t.Fatalf("a poll signed in: %d %s", w.Code, w.Body.String())
	}
	if w := p.do(http.MethodPost, "/chat/api/send", `{"text":"from the phone"}`); w.Code != http.StatusOK {
		t.Fatalf("send: %d %s", w.Code, w.Body.String())
	}
	msgs, _ := srv.chat.store.After(0, "", 50)
	var told, sent bool
	for _, m := range msgs {
		told = told || (m.Kind == chat.KindRoom && strings.Contains(m.Text, "Signed in from outside") && strings.Contains(m.Text, phoneIP) && strings.Contains(m.Text, "Safari on iPhone"))
		sent = sent || (m.From == chat.FromUser && m.Text == "from the phone")
	}
	if !told || !sent {
		t.Errorf("notice %v, message %v in %+v", told, sent, msgs)
	}
}

func TestAPhoneMayNotDoWhatStaysAtThePC(t *testing.T) {
	p := newPhone(t, remoteServer(t, false))
	p.signIn(phonePassword, "")
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, "/chat/api/clear", "{}"},
		{http.MethodPost, "/chat/api/agents", `{"op":"remove","name":"A"}`},
		{http.MethodPost, "/chat/api/roots", `{"add":"/"}`},
		{http.MethodGet, "/chat/api/sessions", ""},
		{http.MethodPost, "/chat/api/sessions", `{"end":"all"}`},
	} {
		if w := p.do(c.method, c.path, c.body); w.Code != http.StatusForbidden {
			t.Errorf("%s %s: %d, want 403", c.method, c.path, w.Code)
		}
	}
	if w := p.do(http.MethodGet, "/chat/api/roots", ""); w.Code != http.StatusOK {
		t.Errorf("reading the roots: %d", w.Code)
	}
}

func TestWritesNeedTheirOwnPagesOrigin(t *testing.T) {
	srv := remoteServer(t, false)
	p := newPhone(t, srv)
	// Another device's page on the same network is another origin.
	p.origin = "https://192.168.1.11:7677"
	if w := p.signIn(phonePassword, ""); w.Code != http.StatusForbidden || p.cookie != nil {
		t.Fatalf("a sign-in from another site: %d", w.Code)
	}
	p.origin = "https://" + lanAt.String()
	p.signIn(phonePassword, "")
	p.origin = "http://" + lanAt.String()
	if w := p.do(http.MethodPost, "/chat/api/send", `{"text":"x"}`); w.Code != http.StatusForbidden {
		t.Errorf("a send with an http origin to the TLS listener: %d", w.Code)
	}
	// At the PC the page's origin is http, never https.
	r := httptest.NewRequest(http.MethodPost, "/chat/api/send", strings.NewReader(`{"text":"x"}`))
	r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
	r.Header.Set("Origin", "https://127.0.0.1:7676")
	r.Header.Set("X-Chat", "1")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.routes(http.NewServeMux()).ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("a local send with an https origin: %d", w.Code)
	}
}

// The tunnel never reaches the chat, with a password and a code set or not
// (Mike via Zeus #31807; Iris #31826).
func TestTheTunnelNeverServesTheChat(t *testing.T) {
	srv := remoteServer(t, false)
	secret, _ := chatauth.NewTOTPSecret()
	_ = chatauth.SaveSecret(srv.cfg.ConfigDir, chatauth.TOTPFile, secret)
	handler := srv.routes(http.NewServeMux())
	for _, path := range []string{"/chat", "/chat/api/session", "/chat/api/login", "/chat/api/poll?init=1"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr, r.Host = "127.0.0.1:50000", tunnelHostName
		r.Header.Set("Cf-Connecting-Ip", "203.0.113.5")
		r.Header.Set("Cf-Ray", "8f3c2a-AMS")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "never through the tunnel") {
			t.Errorf("%s through the tunnel: %d %q", path, w.Code, w.Body.String())
		}
	}
}

// The LAN guard: a private source straight from the network, under a bound
// address as its Host.
func TestTheLANListenerAnswersTheLocalNetworkOnly(t *testing.T) {
	srv := remoteServer(t, false)
	handler := srv.lanHandler()
	for _, c := range []struct {
		name, remote, host string
		header             map[string]string
	}{
		{"a public source", "203.0.113.5:50000", lanAt.String(), nil},
		{"a private source off this network (a VPN's route)", "10.8.0.5:50000", lanAt.String(), nil},
		{"another private range", "192.168.2.30:50000", lanAt.String(), nil},
		{"loopback", "127.0.0.1:50000", lanAt.String(), nil},
		{"link-local", "[fe80::1]:50000", lanAt.String(), nil},
		{"a name as Host (DNS rebinding)", phoneIP + ":50000", "evil.example:7677", nil},
		{"another port as Host", phoneIP + ":50000", "192.168.1.10:7676", nil},
		{"another address as Host", phoneIP + ":50000", "192.168.1.11:7677", nil},
		{"a proxy's header", phoneIP + ":50000", lanAt.String(), map[string]string{"X-Forwarded-For": "203.0.113.5"}},
		{"the tunnel's header", phoneIP + ":50000", lanAt.String(), map[string]string{"Cf-Connecting-Ip": "203.0.113.5"}},
	} {
		r := lanRequest(http.MethodGet, "/chat", "", c.remote)
		r.Host = c.host
		for k, v := range c.header {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", c.name, w.Code)
		}
	}
	// Arrived on no bound address (no connection's local address).
	r := httptest.NewRequest(http.MethodGet, "/chat", nil)
	r.RemoteAddr, r.Host = phoneIP+":50000", lanAt.String()
	if w := httptest.NewRecorder(); func() int { handler.ServeHTTP(w, r); return w.Code }() != http.StatusForbidden {
		t.Errorf("no local address: %d", w.Code)
	}
	// The network turned Public: the next request after a second is refused,
	// before the watcher's tick closes the listener (Iris n1).
	p := newPhone(t, srv)
	if w := p.do(http.MethodGet, "/chat", ""); w.Code != http.StatusOK {
		t.Fatalf("the phone: %d %s", w.Code, w.Body.String())
	}
	lanNetwork(t)
	srv.lan.mu.Lock()
	srv.lan.checked = time.Time{}
	srv.lan.mu.Unlock()
	if w := p.do(http.MethodGet, "/chat", ""); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "no longer rated Private") {
		t.Errorf("after the network turned Public: %d %q", w.Code, w.Body.String())
	}
	srv.closeLAN()
	srv.lan = &lanChat{stop: make(chan struct{})}
	if w := newPhone(t, srv).do(http.MethodGet, "/chat", ""); w.Code != http.StatusForbidden {
		t.Errorf("a request while the listener is bound nowhere: %d", w.Code)
	}
}

// The LAN listener serves the chat alone: the tools stay on loopback, and the
// chat's cookie never opens them there either.
func TestTheCookieNeverOpensTheTools(t *testing.T) {
	srv := remoteServer(t, false)
	srv.cfg.AuthToken = "s3cret-token-value"
	p := newPhone(t, srv)
	p.signIn(phonePassword, "")
	for _, path := range []string{"/mcp", "/healthz", "/", "/chatx"} {
		if w := p.do(http.MethodPost, path, `{}`); w.Code != http.StatusNotFound {
			t.Errorf("%s on the LAN listener: %d, want 404", path, w.Code)
		}
	}
	protected := http.NewServeMux()
	protected.HandleFunc("/mcp", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("tools")) })
	r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`))
	r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
	r.AddCookie(p.cookie)
	w := httptest.NewRecorder()
	srv.routes(protected).ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("/mcp with only the chat's cookie: %d", w.Code)
	}
}

// A LAN session is its device's address's: another address signs in again.
func TestALANSessionStaysWithItsAddress(t *testing.T) {
	srv := remoteServer(t, false)
	p := newPhone(t, srv)
	p.signIn(phonePassword, "")
	if w := p.do(http.MethodGet, "/chat/api/poll?init=1", ""); w.Code != http.StatusOK {
		t.Fatalf("a poll signed in: %d", w.Code)
	}
	p.ip = "192.168.1.31"
	if w := p.do(http.MethodGet, "/chat/api/poll?init=1", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("the cookie from another address: %d", w.Code)
	}
	if w := p.do(http.MethodGet, "/chat/api/session", ""); !strings.Contains(w.Body.String(), `"signedIn":false`) {
		t.Errorf("session from another address: %s", w.Body.String())
	}
}

// Plain HTTP (chat.lanTLS = off): a cookie of its own that can't be Secure,
// the page's http origin, and the TLS cookie is not taken.
func TestPlainLANUsesItsOwnCookie(t *testing.T) {
	srv := remoteServer(t, false)
	plainLAN(srv)
	p := newPhone(t, srv)
	if w := p.signIn(phonePassword, ""); w.Code != http.StatusOK || p.cookie == nil {
		t.Fatalf("sign-in: %d %s", w.Code, w.Body.String())
	}
	if c := p.cookie; c.Name != lanCookie || c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie %+v: want %s, not Secure, HttpOnly, Strict", c, lanCookie)
	}
	if w := p.do(http.MethodPost, "/chat/api/send", `{"text":"plain"}`); w.Code != http.StatusOK {
		t.Errorf("send: %d %s", w.Code, w.Body.String())
	}
	p.origin = "https://" + lanAt.String()
	if w := p.do(http.MethodPost, "/chat/api/send", `{"text":"x"}`); w.Code != http.StatusForbidden {
		t.Errorf("an https origin to the plain listener: %d", w.Code)
	}
	p.origin = "http://" + lanAt.String()
	p.cookie.Name = sessionCookie
	if w := p.do(http.MethodGet, "/chat/api/poll?init=1", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("the TLS cookie's name on plain HTTP: %d", w.Code)
	}
}

func TestSigningOutOrANewPasswordEndsTheSession(t *testing.T) {
	srv := remoteServer(t, false)
	p := newPhone(t, srv)
	p.signIn(phonePassword, "")
	if w := p.do(http.MethodPost, "/chat/api/logout", "{}"); w.Code != http.StatusOK {
		t.Fatalf("logout: %d", w.Code)
	}
	if w := p.do(http.MethodGet, "/chat/api/poll?init=1", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("a poll after signing out: %d", w.Code)
	}
	p.signIn(phonePassword, "")
	hash, _ := chatauth.HashPassword("another long password")
	if err := chatauth.SaveSecret(srv.cfg.ConfigDir, chatauth.PasswordFile, hash); err != nil {
		t.Fatal(err)
	}
	if w := p.do(http.MethodGet, "/chat/api/poll?init=1", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("a poll after a new password: %d", w.Code)
	}
}

func TestACodeIsAskedOnceTOTPIsOn(t *testing.T) {
	srv := remoteServer(t, false)
	secret, _ := chatauth.NewTOTPSecret()
	if err := chatauth.SaveSecret(srv.cfg.ConfigDir, chatauth.TOTPFile, secret); err != nil {
		t.Fatal(err)
	}
	p := newPhone(t, srv)
	if w := p.do(http.MethodGet, "/chat/api/session", ""); !strings.Contains(w.Body.String(), `"code":true`) {
		t.Errorf("the page is not told to ask for a code: %s", w.Body.String())
	}
	if w := p.signIn(phonePassword, ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("no code: %d", w.Code)
	}
	code, _ := chatauth.TOTPCode(secret, time.Now())
	if w := p.signIn(phonePassword, code); w.Code != http.StatusOK || p.cookie.MaxAge != 30*24*3600 {
		t.Fatalf("with the code: %d %s, cookie %+v", w.Code, w.Body.String(), p.cookie)
	}
	again := newPhone(t, srv)
	again.ip = "192.168.1.40"
	if w := again.signIn(phonePassword, code); w.Code != http.StatusUnauthorized {
		t.Errorf("the same code twice: %d", w.Code)
	}
}

func TestGuessingIsStoppedBeforeTheHash(t *testing.T) {
	p := newPhone(t, remoteServer(t, false))
	for range 5 {
		p.signIn("wrong horse battery", "")
	}
	w := p.signIn(phonePassword, "")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Errorf("after five failures: %d, Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
	other := newPhone(t, remoteServer(t, false))
	other.ip = "192.168.1.40"
	if w := other.signIn(phonePassword, ""); w.Code != http.StatusOK {
		t.Errorf("another address: %d", w.Code)
	}
}

// Sign-ins sent all at once from one address are at most five guesses
// (Dionysus #353): the rest are refused before any hashing.
func TestABurstOfSignInsIsFiveGuessesAtMost(t *testing.T) {
	srv := remoteServer(t, false)
	codes := make(chan int, 12)
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			codes <- newPhone(t, srv).signIn("wrong horse battery", "").Code
		})
	}
	wg.Wait()
	close(codes)
	counted := map[int]int{}
	for code := range codes {
		counted[code]++
	}
	if counted[http.StatusUnauthorized] > 5 || counted[http.StatusUnauthorized]+counted[http.StatusTooManyRequests] != 12 {
		t.Errorf("answers %v: want at most five 401s, the rest 429", counted)
	}
}

// An IPv6 connection has a /64 of addresses: the limits count the /64.
func TestTheLimitsCountAnIPv6NetworkAsOneAddress(t *testing.T) {
	srv := remoteServer(t, false)
	// The listener on a ULA too, whose on-link prefix holds both /64s.
	at6 := netip.MustParseAddrPort("[fd12:3456:789a::10]:7677")
	lanNetwork(t, "192.168.1.10/24", "fd12:3456:789a::10/48")
	srv.lan.mu.Lock()
	srv.lan.bound = append(srv.lan.bound, at6)
	srv.lan.nets[at6] = netip.MustParsePrefix("fd12:3456:789a::/48")
	srv.lan.live = append(srv.lan.live, at6.Addr())
	srv.lan.mu.Unlock()
	newPhone := func(t *testing.T, srv *Server) *phone {
		p := newPhone(t, srv)
		p.at, p.origin = at6, "https://"+at6.String()
		return p
	}
	for i := range 5 {
		p := newPhone(t, srv)
		p.ip = "fd12:3456:789a:1::" + strconv.Itoa(i+1)
		p.signIn("wrong horse battery", "")
	}
	same := newPhone(t, srv)
	same.ip = "fd12:3456:789a:1:ffff::9"
	if w := same.signIn(phonePassword, ""); w.Code != http.StatusTooManyRequests {
		t.Errorf("another address of the same /64: %d", w.Code)
	}
	other := newPhone(t, srv)
	other.ip = "fd12:3456:789a:2::1"
	if w := other.signIn(phonePassword, ""); w.Code != http.StatusOK {
		t.Errorf("another /64: %d", w.Code)
	}
}

// A password or TOTP secret that changes while the server runs is told in the
// chat: a planted one must not go unnoticed (Dionysus #353).
func TestAChangedSecretIsToldInTheChat(t *testing.T) {
	srv := remoteServer(t, false)
	told := func(words string) bool {
		msgs, _ := srv.chat.store.After(0, "", 50)
		for _, m := range msgs {
			if m.Kind == chat.KindRoom && strings.Contains(m.Text, words) {
				return true
			}
		}
		return false
	}
	srv.watchSecrets()
	if told("chat password") {
		t.Fatal("the password set before the start was told as a change")
	}
	hash, _ := chatauth.HashPassword("planted by someone else")
	if err := chatauth.SaveSecret(srv.cfg.ConfigDir, chatauth.PasswordFile, hash); err != nil {
		t.Fatal(err)
	}
	srv.watchSecrets()
	if !told("The chat password changed") {
		t.Error("a new password was not told")
	}
	secret, _ := chatauth.NewTOTPSecret()
	_ = chatauth.SaveSecret(srv.cfg.ConfigDir, chatauth.TOTPFile, secret)
	_ = chatauth.RemoveSecret(srv.cfg.ConfigDir, chatauth.PasswordFile)
	srv.watchSecrets()
	if !told("TOTP code as well") || !told("The chat password was removed") {
		t.Error("TOTP on or the password's removal was not told")
	}
}

func TestThePCListsAndEndsThePhonesSessions(t *testing.T) {
	srv := remoteServer(t, false)
	p := newPhone(t, srv)
	p.signIn(phonePassword, "")
	local := func(method, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/chat/api/sessions", strings.NewReader(body))
		r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
		r.Header.Set("Origin", "http://127.0.0.1:7676")
		r.Header.Set("X-Chat", "1")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.routes(http.NewServeMux()).ServeHTTP(w, r)
		return w
	}
	var list struct {
		Password bool   `json:"password"`
		URL      string `json:"url"`
		Sessions []struct {
			ID      string `json:"id"`
			IP      string `json:"ip"`
			Browser string `json:"browser"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(local(http.MethodGet, "").Body.Bytes(), &list); err != nil || !list.Password || len(list.Sessions) != 1 ||
		list.Sessions[0].IP != phoneIP || list.URL != "https://"+lanAt.String()+"/chat" {
		t.Fatalf("list: %+v %v", list, err)
	}
	if w := local(http.MethodPost, `{"end":"`+list.Sessions[0].ID+`"}`); w.Code != http.StatusOK {
		t.Fatalf("end: %d %s", w.Code, w.Body.String())
	}
	if w := p.do(http.MethodGet, "/chat/api/poll?init=1", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("an ended session still polls: %d", w.Code)
	}
	if w := local(http.MethodPost, `{"end":"nope"}`); w.Code != http.StatusNotFound {
		t.Errorf("ending an unknown session: %d", w.Code)
	}
}

// The phone's allowlist names only routes the page serves, so a new route is
// at the PC only until it is added there.
func TestThePhonesRoutesAreThePagesOwn(t *testing.T) {
	for route := range remoteMay {
		method, path, _ := strings.Cut(route, " ")
		if !slices.Contains(chatRouteMethods(path), method) {
			t.Errorf("%s is allowed from outside but not a route of the page", route)
		}
	}
	for _, route := range []string{"POST /api/clear", "POST /api/agents", "POST /api/roots", "GET /api/sessions", "POST /api/sessions"} {
		method, path, _ := strings.Cut(route, " ")
		if remoteAllowed(method, path) {
			t.Errorf("%s is allowed from outside", route)
		}
	}
}

func TestTheStartupScreenSaysWhereAPhoneSignsIn(t *testing.T) {
	if got := remoteServer(t, true).phoneSummary(); !strings.Contains(got, "mcp-coder config chat-password") {
		t.Errorf("without a password: %q", got)
	}
	srv := remoteServer(t, false)
	if got := srv.phoneSummary(); got != "https://"+lanAt.String()+"/chat, with the chat password" {
		t.Errorf("with one: %q", got)
	}
	secret, _ := chatauth.NewTOTPSecret()
	_ = chatauth.SaveSecret(srv.cfg.ConfigDir, chatauth.TOTPFile, secret)
	if got := srv.phoneSummary(); !strings.HasSuffix(got, "and a code") {
		t.Errorf("with a code: %q", got)
	}
}

// The page signs in from outside: its own screen with the fields a password
// manager and a phone's code autofill know; a 401 from outside shows it again;
// from outside what is done at the PC is not offered; at the PC the phones
// signed in are listed with a way to sign them out.
func TestThePageSignsAPhoneIn(t *testing.T) {
	read := func(name string) string {
		data, err := chatUI.ReadFile("chatui/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	page, script := read("index.html"), read("chat.js")
	for _, want := range []string{`id="signin" class="signin" hidden`, `autocomplete="current-password"`, `autocomplete="one-time-code"`, `id="signout"`, `id="phoneList"`} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html lacks %s", want)
		}
	}
	for _, want := range []string{
		`fetch("/chat/api/session"`,
		`if (r.status === 401 && state.remote) { showSignIn(); return; }`,
		`if (r.status === 401 && state.remote) showSignIn();`,
		`$("clear").hidden = state.remote;`,
		`$("rootForm").hidden = state.remote;`,
		`if (!a.lead && !state.remote) {`,
		`post("/chat/api/login"`,
		`post("/chat/api/logout"`,
		`fetch("/chat/api/sessions"`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("chat.js lacks %s", want)
		}
	}
}

func TestBrowserNames(t *testing.T) {
	for agent, want := range map[string]string{
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Version/18.0 Mobile/15E148 Safari/604.1": "Safari on iPhone",
		"Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 Chrome/131.0 Mobile Safari/537.36":                       "Chrome on Android",
		"Mozilla/5.0 (Android 15; Mobile; rv:133.0) Gecko/133.0 Firefox/133.0":                                                "Firefox on Android",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0 Safari/537.36 Edg/131.0":                   "Edge on Windows",
		"curl/8.11": "a browser on another device",
	} {
		if got := browserName(agent); got != want {
			t.Errorf("%q: %q, want %q", agent, got, want)
		}
	}
}

// A plain-HTTP session is short-lived and its token never opens the TLS
// chat; chat.lanTLS switching or chat.lan going off signs LAN phones out, a
// network turning Public does not (Iris F2, TODO #1005).
func TestPlainSessionsAreShortAndEndWhenTheModeChanges(t *testing.T) {
	srv := remoteServer(t, false)
	plainLAN(srv)
	p := newPhone(t, srv)
	p.signIn(phonePassword, "")
	if p.cookie == nil || p.cookie.MaxAge != 12*3600 {
		t.Fatalf("plain cookie %+v: want 12 h", p.cookie)
	}
	// The same token sent to the TLS listener, under its cookie's name.
	srv.lan.mu.Lock()
	srv.lan.plain = false
	srv.lan.mu.Unlock()
	p.origin = "https://" + lanAt.String()
	p.cookie.Name = sessionCookie
	if w := p.do(http.MethodGet, "/chat/api/poll?init=1", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("a plain session's token over TLS: %d", w.Code)
	}

	count := func() int {
		fp, _ := srv.remote.fingerprint()
		return len(srv.remote.sessions.List(fp))
	}
	tls := newPhone(t, srv)
	tls.signIn(phonePassword, "")
	if count() != 2 {
		t.Fatalf("sessions: %d, want 2", count())
	}
	srv.lan.mode = chatauth.ModeLAN
	srv.applyLAN(lanWant{why: "closed: Windows rates a connected network Public"})
	if count() != 2 {
		t.Errorf("a Public network ended sessions: %d left", count())
	}
	srv.applyLAN(lanWant{open: true, plain: true, port: 1})
	if count() != 0 {
		t.Errorf("chat.lanTLS off kept %d sessions", count())
	}
	msgs, _ := srv.chat.store.After(0, "", 50)
	told := false
	for _, m := range msgs {
		told = told || strings.Contains(m.Text, "chat.lanTLS changed")
	}
	if !told {
		t.Error("the sign-out was not told in the chat")
	}
	again := newPhone(t, srv)
	again.signIn(phonePassword, "")
	srv.applyLAN(lanWant{off: true, why: "off"})
	if count() != 0 {
		t.Errorf("chat.lan off kept %d sessions", count())
	}
}

// Sessions from the tunnel's days are ended when the chat opens.
func TestTunnelEraSessionsEndAtTheStart(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{t.TempDir()}
	cfg.StateDir, cfg.ConfigDir = t.TempDir(), t.TempDir()
	t.Setenv("MCP_CODER_HINT_DIR", t.TempDir())
	hash, _ := chatauth.HashPassword(phonePassword)
	_ = chatauth.SaveSecret(cfg.ConfigDir, chatauth.PasswordFile, hash)
	old, err := chatauth.OpenSessions(filepath.Join(cfg.StateDir, "chat", "sessions.json"), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	fp := chatauth.Fingerprint(hash)
	_, _, _ = old.Start(fp, "203.0.113.5", "Safari on iPhone", false)
	_, _, _ = old.StartMode(fp, phoneIP, "Safari on iPhone", chatauth.ModeLAN, false)
	srv := &Server{cfg: cfg, registry: workspace.NewRegistry(cfg)}
	srv.openChat()
	t.Cleanup(srv.closeChat)
	list := srv.remote.sessions.List(fp)
	if len(list) != 1 || list[0].Mode != chatauth.ModeLAN {
		t.Errorf("after the start: %+v, want the LAN one only", list)
	}
}

// The chat password from the page: at the PC only, the first without proof,
// a change only with the current one, 12 characters at least, every session
// ended (TODO #1001 N10).
func TestThePasswordIsSetFromThePageAtThePC(t *testing.T) {
	srv := remoteServer(t, true)
	local := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/chat/api/password", strings.NewReader(body))
		r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
		r.Header.Set("Origin", "http://127.0.0.1:7676")
		r.Header.Set("X-Chat", "1")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.routes(http.NewServeMux()).ServeHTTP(w, r)
		return w
	}
	if w := local(`{"new":"short"}`); w.Code != http.StatusBadRequest {
		t.Errorf("a short password: %d", w.Code)
	}
	if w := local(`{"new":"` + phonePassword + `"}`); w.Code != http.StatusOK {
		t.Fatalf("the first password: %d %s", w.Code, w.Body.String())
	}
	p := newPhone(t, srv)
	if w := p.signIn(phonePassword, ""); w.Code != http.StatusOK {
		t.Fatalf("sign-in with it: %d", w.Code)
	}
	if w := p.do(http.MethodPost, "/chat/api/password", `{"current":"`+phonePassword+`","new":"a phone's own password"}`); w.Code != http.StatusForbidden {
		t.Errorf("a phone setting the password: %d", w.Code)
	}
	if w := local(`{"new":"another long password"}`); w.Code != http.StatusUnauthorized {
		t.Errorf("a change without the current one: %d", w.Code)
	}
	if w := local(`{"current":"wrong horse battery","new":"another long password"}`); w.Code != http.StatusUnauthorized {
		t.Errorf("a change with a wrong current one: %d", w.Code)
	}
	if w := local(`{"current":"` + phonePassword + `","new":"another long password"}`); w.Code != http.StatusOK {
		t.Fatalf("a change: %d %s", w.Code, w.Body.String())
	}
	if w := p.do(http.MethodGet, "/chat/api/poll?init=1", ""); w.Code != http.StatusUnauthorized {
		t.Errorf("the old session after a new password: %d", w.Code)
	}
	if w := newPhone(t, srv).signIn("another long password", ""); w.Code != http.StatusOK {
		t.Errorf("sign-in with the new one: %d", w.Code)
	}
}

// 20 failures from anywhere turn sign-in off until the PC reopens it, and a
// phone can't (Iris #31826).
func TestTheGlobalBudgetHoldsUntilThePCReopens(t *testing.T) {
	srv := remoteServer(t, false)
	for i := range 20 {
		p := newPhone(t, srv)
		p.ip = "192.168.1." + strconv.Itoa(100+i)
		p.signIn("wrong horse battery", "")
	}
	p := newPhone(t, srv)
	p.ip = "192.168.1.200"
	if w := p.signIn(phonePassword, ""); w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), "reopened at the PC") {
		t.Fatalf("after 20 failures: %d %q", w.Code, w.Body.String())
	}
	if w := p.do(http.MethodPost, "/chat/api/sessions", `{"reopen":true}`); w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
		t.Errorf("a phone reopening: %d", w.Code)
	}
	local := func(body string) *httptest.ResponseRecorder {
		method := http.MethodGet
		if body != "" {
			method = http.MethodPost
		}
		r := httptest.NewRequest(method, "/chat/api/sessions", strings.NewReader(body))
		r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
		r.Header.Set("Origin", "http://127.0.0.1:7676")
		r.Header.Set("X-Chat", "1")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.routes(http.NewServeMux()).ServeHTTP(w, r)
		return w
	}
	if w := local(""); !strings.Contains(w.Body.String(), `"locked":`) {
		t.Errorf("the PC's list does not say it is off: %s", w.Body.String())
	}
	if w := local(`{"reopen":true}`); w.Code != http.StatusOK || strings.Contains(w.Body.String(), `"locked":`) {
		t.Fatalf("reopen at the PC: %d %s", w.Code, w.Body.String())
	}
	if w := p.signIn(phonePassword, ""); w.Code != http.StatusOK {
		t.Errorf("after reopening: %d %s", w.Code, w.Body.String())
	}
}
