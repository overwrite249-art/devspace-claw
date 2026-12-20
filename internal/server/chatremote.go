package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog/log"
	"mcp_coder/internal/chatauth"
	"mcp_coder/internal/redact"
	"mcp_coder/internal/secretenv"
)

// Signing in to the chat from a phone (TODO #336, #1001). The chat is as
// strong as a shell: a message makes the agents run commands. So the page
// reaches a phone only on the local network, through the LAN listener
// (chatlan.go; never through the tunnel), only after a password set at the PC
// (and a TOTP code, if set), and a signed-in phone may do only what the
// allowlist below names; the rest stays at the PC.

const (
	// sessionCookie is host-only, Secure and Path=/ by its prefix.
	sessionCookie = "__Host-devspace"
	// maxLoginBody bounds a sign-in request.
	maxLoginBody = 1 << 10
	// A signed-in phone's picture budget per day.
	uploadsPerDay     = 50
	uploadBytesPerDay = 200 << 20
)

// chatAccess is who a chat request comes from.
type chatAccess int

const (
	// accessLocal is the browser on this machine, as the page always was.
	accessLocal chatAccess = iota + 1
	// accessRemote came through the tunnel, from wherever.
	accessRemote
)

// webCall is what the chat's guard learned about a request, for the handlers
// behind it (the Origin a write must carry).
type webCall struct {
	access chatAccess
	origin string
	ip     string
	// key is what the guessing limits count by: the address, or for IPv6
	// its /64, of which one connection has endless addresses.
	key string
	// lan is a request to the LAN listener (TODO #1001), plain one over HTTP
	// (chat.lanTLS = off): its cookie can't be Secure.
	lan, plain bool
}

// cookieFor is the session cookie's name and Secure flag for call.
func cookieFor(call webCall) (string, bool) {
	if call.plain {
		return lanCookie, false
	}
	return sessionCookie, true
}

type webCallKey struct{}

// webCallOf is the guard's finding for r; a request that never passed it (a
// test calling a handler) counts as local.
func webCallOf(r *http.Request) webCall {
	if call, ok := r.Context().Value(webCallKey{}).(webCall); ok {
		return call
	}
	return webCall{access: accessLocal, origin: "http://" + r.Host}
}

// remoteMay is what a signed-in phone may do, by method and path below
// /chat (each one of chatRoutes): read the chat, write to it, the TODO list.
// Clearing the chat, the room, the roots and the sessions stay at the PC, as
// does any route not named here.
var remoteMay = map[string]bool{
	"GET /api/poll":    true,
	"GET /api/history": true,
	"GET /api/search":  true,
	"GET /api/roots":   true,
	"POST /api/send":   true,
	"POST /api/unsend": true,
	"POST /api/read":   true,
	"POST /api/todo":   true,
	"POST /api/image":  true,
	"POST /api/logout": true,
}

// remoteAllowed reports whether a remote request may reach method and rest.
func remoteAllowed(method, rest string) bool {
	if strings.HasPrefix(rest, "/api/image/") {
		return method == http.MethodGet || method == http.MethodHead
	}
	return remoteMay[method+" "+rest]
}

// remoteChat is what signing in from outside needs.
type remoteChat struct {
	secrets  *chatauth.Secrets
	sessions *chatauth.Sessions
	limits   *chatauth.Limits
	now      func() time.Time
	// sleep waits out a failed sign-in (a no-op in tests).
	sleep func(time.Duration)

	mu sync.Mutex
	// usedStep is the TOTP step last signed in with, refused again.
	usedStep int64
	uploads  map[string]uploadBudget
}

// uploadBudget is what a session has sent in pictures on one day.
type uploadBudget struct {
	day   string
	count int
	bytes int64
}

// newRemoteChat reads the secrets from the config folder and keeps sessions
// in the state folder.
func newRemoteChat(configDir, stateDir string, now func() time.Time) (*remoteChat, error) {
	sessions, err := chatauth.OpenSessions(filepath.Join(stateDir, "chat", "sessions.json"), now)
	if err != nil {
		return nil, err
	}
	return &remoteChat{
		secrets:  chatauth.NewSecrets(configDir),
		sessions: sessions,
		limits:   chatauth.NewLimits(now),
		now:      now,
		sleep:    time.Sleep,
		uploads:  map[string]uploadBudget{},
	}, nil
}

// fingerprint names the password sessions must have begun with; false when
// none is set.
func (rc *remoteChat) fingerprint() (string, bool) {
	hash, ok := rc.secrets.Password()
	if !ok {
		return "", false
	}
	return chatauth.Fingerprint(hash), true
}

// tunnelHost is the name the tunnel serves this server under: the running
// tunnel's, else publicBaseUrl's when it is https (a named tunnel's); empty
// without one.
func (s *Server) tunnelHost() string {
	for _, public := range []string{s.publicURL(), s.cfg.PublicBaseURL} {
		u, err := url.Parse(strings.TrimSpace(public))
		if err == nil && u.Scheme == "https" && u.Hostname() != "" {
			return strings.ToLower(u.Hostname())
		}
	}
	return ""
}

// errNoRemote is a tunnel request while no password is set.
var errNoRemote = errors.New("the chat is only served to this machine; to use it from a phone, set a password at the PC: mcp-coder config chat-password")

// chatAccessOf says who is asking: the browser on this machine (today's rules,
// unchanged), a phone through the tunnel (cloudflared connects from loopback
// with Cloudflare's headers, under the tunnel's own name, and the phone's
// address in Cf-Connecting-Ip), or no one this serves: the error says why.
func (s *Server) chatAccessOf(r *http.Request) (webCall, error) {
	local := localRequest(r)
	if local == nil {
		return webCall{access: accessLocal, origin: "http://" + r.Host}, nil
	}
	host := s.tunnelHost()
	remote, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remote = r.RemoteAddr
	}
	ip := net.ParseIP(strings.TrimSpace(r.Header.Get("Cf-Connecting-Ip")))
	if host == "" || ip == nil || hostName(r.Host) != host || !isLoopbackHost(remote) {
		return webCall{}, local
	}
	// Through the tunnel: never, whatever is set (Mike via Zeus #31807, TODO #1001).
	return webCall{}, errLANOnly
}

// limitKey is what the guessing limits count ip by: an IPv4 address, or an
// IPv6 address's /64 (Dionysus #353).
func limitKey(ip net.IP) string {
	if ip.To4() != nil {
		return ip.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// remoteAPI answers what a request from outside needs before the chat's own
// handlers: signing in and out, the session every other call needs, and the
// allowlist. It reports whether the request goes on to them.
func (s *Server) remoteAPI(w http.ResponseWriter, r *http.Request, rest string, call webCall) bool {
	rc := s.remote
	switch rest {
	case "/api/login":
		rc.login(w, r, call, s.chat)
		return false
	case "/api/session":
		rc.describe(w, r, call)
		return false
	}
	session, ok := rc.session(r, call)
	if !ok {
		http.Error(w, "sign in first", http.StatusUnauthorized)
		return false
	}
	if call.lan && session.IP != call.ip {
		// A LAN session is its device's address's (TODO #1001).
		http.Error(w, "signed in from another address: sign in again", http.StatusUnauthorized)
		return false
	}
	if !remoteAllowed(r.Method, rest) {
		http.Error(w, "this is done at the PC, not from outside", http.StatusForbidden)
		return false
	}
	switch rest {
	case "/api/logout":
		if !postOnly(w, r) {
			return false
		}
		if err := sameOriginPost(r); err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return false
		}
		rc.sessions.End(session.ID)
		name, secure := cookieFor(call)
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", Secure: secure, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
		writeJSON(w, map[string]any{"signedIn": false})
		return false
	case "/api/image":
		if r.Method == http.MethodPost && !rc.spend(session.ID, r.ContentLength) {
			http.Error(w, "today's pictures from outside are used up; send more from the PC or tomorrow", http.StatusTooManyRequests)
			return false
		}
	}
	return true
}

// session is r's live session, from its cookie.
func (rc *remoteChat) session(r *http.Request, call webCall) (chatauth.Session, bool) {
	name, _ := cookieFor(call)
	cookie, err := r.Cookie(name)
	if err != nil {
		return chatauth.Session{}, false
	}
	password, ok := rc.fingerprint()
	if !ok {
		return chatauth.Session{}, false
	}
	session, ok := rc.sessions.Check(cookie.Value, password)
	if !ok || session.Mode != modeOf(call) {
		// A plain session's token never opens the TLS chat, nor the other
		// way round; a tunnel-era one opens nothing (Iris F2, TODO #1005).
		return chatauth.Session{}, false
	}
	return session, true
}

// modeOf is the session mode a request signs in with.
func modeOf(call webCall) string {
	switch {
	case call.plain:
		return chatauth.ModeLANPlain
	case call.lan:
		return chatauth.ModeLAN
	}
	return ""
}

// spend counts a picture of size bytes against session's budget for today;
// false when it would pass it.
func (rc *remoteChat) spend(session string, size int64) bool {
	day := rc.now().Format(time.DateOnly)
	size = max(size, 0)
	rc.mu.Lock()
	defer rc.mu.Unlock()
	budget := rc.uploads[session]
	if budget.day != day {
		budget = uploadBudget{day: day}
	}
	if budget.count >= uploadsPerDay || budget.bytes+size > uploadBytesPerDay {
		return false
	}
	budget.count++
	budget.bytes += size
	rc.uploads[session] = budget
	return true
}

// describe tells the page whether it must sign in, and whether a code is asked.
func (rc *remoteChat) describe(w http.ResponseWriter, r *http.Request, call webCall) {
	_, totp := rc.secrets.TOTP()
	answer := map[string]any{"remote": true, "signedIn": false, "code": totp}
	if session, ok := rc.session(r, call); ok && (!call.lan || session.IP == call.ip) {
		answer["signedIn"] = true
		answer["until"] = session.Expires()
	}
	writeJSON(w, answer)
}

// login signs a phone in: limits first, before any hashing; then the password
// and, when set, the code; a session and its cookie; a notice in the chat.
func (rc *remoteChat) login(w http.ResponseWriter, r *http.Request, call webCall, hub *chatHub) {
	if !postOnly(w, r) {
		return
	}
	if err := sameOriginPost(r); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	attempt, err := rc.limits.Begin(call.key)
	if err != nil {
		limited(w, err)
		return
	}
	// Counted from here until a verdict; given up on any other way out.
	defer attempt.Abandon()
	var body struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxLoginBody)).Decode(&body); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	hash, ok := rc.secrets.Password()
	if !ok {
		http.Error(w, errNoRemote.Error(), http.StatusForbidden)
		return
	}
	secret, totp := rc.secrets.TOTP()
	good, err := attempt.Verify(r.Context(), func() bool { return rc.verify(hash, secret, totp, body.Password, body.Code) })
	if err != nil {
		limited(w, err)
		return
	}
	browser := browserName(r.UserAgent())
	if !good {
		log.Warn().Str("ip", call.ip).Str("browser", browser).Msg("chat_remote_sign_in_failed")
		if attempt.Failed() && hub != nil {
			_, _ = hub.store.Notice("20 failed sign-ins from outside within an hour: signing in from outside is off until it is reopened at the PC (the chat's settings, Phones: Reopen sign-in). At the PC the chat works as always; a new password (mcp-coder config chat-password) ends every session.")
		}
		rc.sleep(chatauth.FailureDelay)
		http.Error(w, "wrong password or code", http.StatusUnauthorized)
		return
	}
	attempt.Succeeded()
	token, session, err := rc.sessions.StartMode(chatauth.Fingerprint(hash), call.ip, browser, modeOf(call), totp)
	if err != nil {
		http.Error(w, "not signed in: "+err.Error(), http.StatusInternalServerError)
		return
	}
	_, absolute := chatauth.LifetimesFor(session.Mode, totp)
	name, secure := cookieFor(call)
	http.SetCookie(w, &http.Cookie{Name: name, Value: token, Path: "/", Secure: secure, HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: int(absolute.Seconds())})
	log.Info().Str("ip", call.ip).Str("browser", browser).Str("session", session.ID).Msg("chat_remote_sign_in")
	if hub != nil {
		_, _ = hub.store.Notice(fmt.Sprintf("Signed in from outside: %s, %s, %s. The chat's settings list the sessions and end them.",
			session.Created.Local().Format("15:04"), call.ip, browser))
	}
	writeJSON(w, map[string]any{"signedIn": true, "until": session.Expires()})
}

// limited answers a sign-in refused by the limits (429, with when to try
// again) or one that could not wait for its turn (503).
func limited(w http.ResponseWriter, err error) {
	var refused *chatauth.LimitedError
	if !errors.As(err, &refused) {
		http.Error(w, "busy: try again in a moment", http.StatusServiceUnavailable)
		return
	}
	wait := max(time.Until(refused.Until), time.Second)
	if refused.Locked {
		wait = time.Hour // until the PC reopens it: no time to name
	}
	w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())))
	http.Error(w, err.Error(), http.StatusTooManyRequests)
}

// tellSecretChanges has the chat say when the password or the TOTP secret
// changes while the server runs: the tools cannot read the config folder, but
// an agent's bash can write it, and a password nobody at the PC set must not
// go unnoticed (Dionysus #353). changed, when set, runs after each (the
// room's masking takes the new TOTP secret: TODO #1012).
func (rc *remoteChat) tellSecretChanges(hub *chatHub, changed func()) {
	rc.secrets.OnChange(func(name string, set bool) {
		if changed != nil {
			defer changed()
		}
		at := rc.now().Local().Format("15:04")
		var text string
		switch {
		case name == chatauth.PasswordFile && set:
			text = "The chat password changed at " + at + ": every phone was signed out. If no one at the PC changed it, something else can write the config folder: set a new one (mcp-coder config chat-password) and look for what did."
		case name == chatauth.PasswordFile:
			text = "The chat password was removed at " + at + ": the chat is served to this machine only."
		case set:
			text = "From " + at + " a phone is asked a TOTP code as well when it signs in. If no one at the PC switched it on, something else can write the config folder."
		default:
			text = "From " + at + " no TOTP code is asked when a phone signs in."
		}
		log.Warn().Str("file", name).Bool("set", set).Msg("chat_secret_changed")
		if hub != nil {
			_, _ = hub.store.Notice(text)
		}
	})
}

// registerSecrets has every room line, notice and page command mask the
// server's own secret values wherever they appear (Iris #1012 m3): its
// token (config or environment), cloudflared's token, the TOTP secret.
func (s *Server) registerSecrets() {
	values := append(secretenv.Values(), s.cfg.AuthToken, s.cfg.Telegram.Token, s.cfg.Agent.APIKey, s.cfg.Agent.MCPToken)
	if s.remote != nil {
		if secret, ok := s.remote.secrets.TOTP(); ok {
			values = append(values, secret)
		}
	}
	redact.SetValues(values...)
}

// watchSecrets reads the secrets again, so a change is told within a tick of
// the config watcher rather than at the next sign-in.
func (s *Server) watchSecrets() {
	if s.remote == nil {
		return
	}
	s.remote.secrets.Password()
	s.remote.secrets.TOTP()
}

// verify checks password against hash and, with totp, code against secret,
// taking the code's step so it is not used twice.
func (rc *remoteChat) verify(hash, secret string, totp bool, password, code string) bool {
	match, err := chatauth.VerifyPassword(hash, password)
	if err != nil || !match {
		return false
	}
	if !totp {
		return true
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	step, ok := chatauth.CheckTOTP(secret, code, rc.now(), rc.usedStep)
	if ok {
		rc.usedStep = step
	}
	return ok
}

// chatPassword sets the chat password from the page, at the PC only (TODO
// #1001 N10; a phone's request never gets here: remoteMay lacks it). The
// first one is set with no other proof; a change needs the current one, as
// an agent on this machine can reach the page too, checked under the
// guessing limits. A new password ends every session (they are the old
// one's) and is told in the chat.
func (s *Server) chatPassword(w http.ResponseWriter, r *http.Request) {
	rc := s.remote
	if rc == nil {
		http.Error(w, "the chat password is unavailable (see the server log)", http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !readChatPost(w, r, &body) {
		return
	}
	if utf8.RuneCountInString(body.New) < chatauth.MinPassword {
		http.Error(w, fmt.Sprintf("the new password needs at least %d characters", chatauth.MinPassword), http.StatusBadRequest)
		return
	}
	if hash, set := rc.secrets.Password(); set {
		attempt, err := rc.limits.Begin(pcLimitKey)
		if err != nil {
			limited(w, err)
			return
		}
		defer attempt.Abandon()
		good, err := attempt.Verify(r.Context(), func() bool {
			match, err := chatauth.VerifyPassword(hash, body.Current)
			return err == nil && match
		})
		if err != nil {
			limited(w, err)
			return
		}
		if !good {
			attempt.Failed()
			rc.sleep(chatauth.FailureDelay)
			http.Error(w, "the current password is wrong: nothing changed", http.StatusUnauthorized)
			return
		}
		attempt.Succeeded()
	}
	hash, err := chatauth.HashPassword(body.New)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := chatauth.SaveSecret(s.cfg.ConfigDir, chatauth.PasswordFile, hash); err != nil {
		http.Error(w, "not saved: "+err.Error(), http.StatusInternalServerError)
		return
	}
	rc.sessions.EndAll()
	s.watchSecrets() // the chat says the password changed
	log.Info().Msg("chat_password_set_from_the_page")
	writeJSON(w, map[string]any{"password": true})
}

// pcLimitKey is what the guessing limits count the PC's password changes by.
// Its failures count into the global budget too, so a process on this
// machine guessing the current password can turn phone sign-in off; the PC
// reopens it (Iris n3).
const pcLimitKey = "the PC"

// chatSessions lists the sessions signed in from outside, or ends one or all:
// at the PC only.
func (s *Server) chatSessions(w http.ResponseWriter, r *http.Request) {
	rc := s.remote
	if rc == nil {
		http.Error(w, "signing in from outside is unavailable (see the server log)", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodPost {
		var body struct {
			End    string `json:"end"`
			Reopen bool   `json:"reopen"`
		}
		if !readChatPost(w, r, &body) {
			return
		}
		switch {
		case body.Reopen:
			// The global budget's switch-off ends here only (Iris #31826).
			if rc.limits.Reopen() {
				log.Info().Msg("chat_remote_sign_in_reopened")
				if s.chat != nil {
					_, _ = s.chat.store.Notice("Signing in from outside was reopened at the PC.")
				}
			}
		case body.End == "":
			http.Error(w, "say end (a session's id, or all) or reopen", http.StatusBadRequest)
			return
		case body.End == "all":
			rc.sessions.EndAll()
		default:
			if !rc.sessions.End(body.End) {
				http.Error(w, "no such session", http.StatusNotFound)
				return
			}
		}
	}
	password, ok := rc.fingerprint()
	_, totp := rc.secrets.TOTP()
	list := []map[string]any{}
	if ok {
		for _, x := range rc.sessions.List(password) {
			list = append(list, map[string]any{"id": x.ID, "created": x.Created, "lastSeen": x.LastSeen, "ip": x.IP,
				"browser": x.Browser, "totp": x.TOTP, "expires": x.Expires()})
		}
	}
	answer := map[string]any{"password": ok, "code": totp, "sessions": list}
	if locked, at := rc.limits.Locked(); locked {
		answer["locked"] = at
	}
	if urls := s.lanURLs(); len(urls) > 0 {
		answer["url"] = urls[0]
		answer["urls"] = urls
		if s.lan != nil {
			s.lan.mu.Lock()
			answer["certificate"] = s.lan.print
			s.lan.mu.Unlock()
		}
	}
	writeJSON(w, answer)
}

// phoneSummary is the startup screen's line on the chat from outside: where a
// phone signs in, or how to turn it on.
func (s *Server) phoneSummary() string {
	if s.remote == nil {
		return ""
	}
	if _, ok := s.remote.secrets.Password(); !ok {
		return "off; mcp-coder config chat-password and chat.lan on turn it on (the local network only)"
	}
	urls := s.lanURLs()
	if len(urls) == 0 {
		if s.lan != nil {
			s.lan.mu.Lock()
			why := s.lan.why
			s.lan.mu.Unlock()
			if why != "" {
				return "on the local network: " + why
			}
		}
		return "a chat password is set; chat.lan on opens it on the local network"
	}
	how := "with the chat password"
	if _, totp := s.remote.secrets.TOTP(); totp {
		how += " and a code"
	}
	return strings.Join(urls, ", ") + ", " + how
}

// browserName is a short name for a User-Agent, for the sign-in notice and
// the sessions list ("Safari on iPhone").
func browserName(agent string) string {
	device := "another device"
	for _, d := range []struct{ token, name string }{
		{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"}, {"Windows", "Windows"},
		{"Macintosh", "a Mac"}, {"CrOS", "ChromeOS"}, {"Linux", "Linux"},
	} {
		if strings.Contains(agent, d.token) {
			device = d.name
			break
		}
	}
	browser := "a browser"
	for _, b := range []struct{ token, name string }{
		{"Edg/", "Edge"}, {"OPR/", "Opera"}, {"SamsungBrowser/", "Samsung Internet"}, {"Firefox/", "Firefox"},
		{"FxiOS/", "Firefox"}, {"CriOS/", "Chrome"}, {"Chrome/", "Chrome"}, {"Safari/", "Safari"},
	} {
		if strings.Contains(agent, b.token) {
			browser = b.name
			break
		}
	}
	return browser + " on " + device
}

// keepRemoteContext puts the guard's finding on r.
func keepRemoteContext(r *http.Request, call webCall) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), webCallKey{}, call))
}
