package chatauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// How long a session lasts: since its last request (idle) and since it began
// (absolute). With a TOTP code as well, a phone stays signed in longer.
const (
	idlePassword     = 24 * time.Hour
	absolutePassword = 7 * 24 * time.Hour
	idleTOTP         = 7 * 24 * time.Hour
	absoluteTOTP     = 30 * 24 * time.Hour
	// A plain-HTTP LAN session's cookie crosses the Wi-Fi readable: it is
	// short-lived whatever else (Iris F2, TODO #1005).
	idlePlain     = time.Hour
	absolutePlain = 12 * time.Hour

	// saveEvery bounds how often a request's lastSeen is written out.
	saveEvery = time.Minute
	// tokenBytes is a session token's randomness.
	tokenBytes = 32
)

// The modes a session is signed in with (Session.Mode): the LAN listener
// over TLS, or over plain HTTP. "" is a session from before the LAN (the
// tunnel's), never valid now.
const (
	ModeLAN      = "lan"
	ModeLANPlain = "lan-plain"
)

// Lifetimes are a session's idle and absolute limits.
func Lifetimes(totp bool) (idle, absolute time.Duration) { return LifetimesFor("", totp) }

// LifetimesFor are the limits of a session signed in with mode.
func LifetimesFor(mode string, totp bool) (idle, absolute time.Duration) {
	if mode == ModeLANPlain {
		return idlePlain, absolutePlain
	}
	if totp {
		return idleTOTP, absoluteTOTP
	}
	return idlePassword, absolutePassword
}

// Session is one signed-in browser. The token itself is never kept: only its
// hash, so the file cannot be replayed if it leaks.
type Session struct {
	// ID names the session to the person at the PC (a prefix of its hash).
	ID       string    `json:"id"`
	Hash     string    `json:"hash"`
	Created  time.Time `json:"created"`
	LastSeen time.Time `json:"lastSeen"`
	IP       string    `json:"ip"`
	Browser  string    `json:"browser"`
	TOTP     bool      `json:"totp"`
	// Mode is how it signed in (ModeLAN, ModeLANPlain); it is valid only
	// for a request of the same mode.
	Mode string `json:"mode,omitempty"`
}

// Expires is when the session ends unless used again.
func (s Session) Expires() time.Time {
	idle, absolute := LifetimesFor(s.Mode, s.TOTP)
	return minTime(s.LastSeen.Add(idle), s.Created.Add(absolute))
}

// Sessions are the signed-in browsers, kept in a file so a server restart
// signs no one out. Safe for concurrent use.
type Sessions struct {
	mu    sync.Mutex
	path  string
	now   func() time.Time
	file  sessionFile
	saved time.Time
}

// sessionFile is what the file holds: the sessions and the password they
// were signed in with (its fingerprint).
type sessionFile struct {
	Password string    `json:"password"`
	List     []Session `json:"sessions"`
}

// OpenSessions reads the sessions in path; a missing file is none. now is the
// clock (time.Now outside tests).
func OpenSessions(path string, now func() time.Time) (*Sessions, error) {
	s := &Sessions{path: path, now: now}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("read the chat sessions: %w", err)
	}
	if err := json.Unmarshal(data, &s.file); err != nil {
		// A damaged file signs everyone out, which is safe; it is replaced.
		s.file = sessionFile{}
	}
	return s, nil
}

// Start begins a session for password (its fingerprint) and returns its
// token, for the cookie. Sessions of another password end.
func (s *Sessions) Start(password, ip, browser string, totp bool) (string, Session, error) {
	return s.StartMode(password, ip, browser, "", totp)
}

// StartMode is Start for a session signed in with mode.
func (s *Sessions) StartMode(password, ip, browser, mode string, totp bool) (string, Session, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", Session{}, fmt.Errorf("read random bytes: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := s.now().UTC()
	hash := tokenHash(token)
	session := Session{ID: hash[:12], Hash: hash, Created: now, LastSeen: now, IP: ip, Browser: browser, TOTP: totp, Mode: mode}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.forLocked(password, now)
	s.file.List = append(s.file.List, session)
	return token, session, s.saveLocked(now)
}

// Check returns the session token belongs to while it lasts and password is
// still the one it began with; it counts as used now.
func (s *Sessions) Check(token, password string) (Session, bool) {
	if token == "" {
		return Session{}, false
	}
	hash := tokenHash(token)
	now := s.now().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()
	changed := s.forLocked(password, now)
	i := slices.IndexFunc(s.file.List, func(x Session) bool { return x.Hash == hash })
	if i < 0 {
		if changed {
			_ = s.saveLocked(now)
		}
		return Session{}, false
	}
	s.file.List[i].LastSeen = now
	if changed || now.Sub(s.saved) >= saveEvery {
		_ = s.saveLocked(now)
	}
	return s.file.List[i], true
}

// End ends the session called id (or token's, given a token); false if there
// is none.
func (s *Sessions) End(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.file.List)
	s.file.List = slices.DeleteFunc(s.file.List, func(x Session) bool { return x.ID == id })
	if len(s.file.List) == n {
		return false
	}
	_ = s.saveLocked(s.now().UTC())
	return true
}

// EndToken ends the session of token (sign out).
func (s *Sessions) EndToken(token string) bool {
	return s.End(tokenHash(token)[:12])
}

// EndAll ends every session and says how many there were.
func (s *Sessions) EndAll() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.file.List)
	s.file.List = nil
	_ = s.saveLocked(s.now().UTC())
	return n
}

// EndWhere ends the sessions drop picks and says how many.
func (s *Sessions) EndWhere(drop func(Session) bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.file.List)
	s.file.List = slices.DeleteFunc(s.file.List, drop)
	if ended := n - len(s.file.List); ended > 0 {
		_ = s.saveLocked(s.now().UTC())
		return ended
	}
	return 0
}

// List is the live sessions, the latest used first.
func (s *Sessions) List(password string) []Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.forLocked(password, s.now().UTC()) {
		_ = s.saveLocked(s.now().UTC())
	}
	list := slices.Clone(s.file.List)
	slices.SortFunc(list, func(a, b Session) int { return b.LastSeen.Compare(a.LastSeen) })
	return list
}

// forLocked drops the sessions that ended by now or belong to another
// password, and reports whether any did.
func (s *Sessions) forLocked(password string, now time.Time) bool {
	changed := false
	if s.file.Password != password {
		changed = len(s.file.List) > 0 || s.file.Password != ""
		s.file = sessionFile{Password: password}
	}
	n := len(s.file.List)
	s.file.List = slices.DeleteFunc(s.file.List, func(x Session) bool { return !now.Before(x.Expires()) })
	return changed || len(s.file.List) != n
}

// saveLocked writes the file atomically, readable by this user only.
func (s *Sessions) saveLocked(now time.Time) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create the sessions folder: %w", err)
	}
	if err := privateDir(filepath.Dir(s.path)); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.file, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the sessions: %w", err)
	}
	temp, err := os.CreateTemp(filepath.Dir(s.path), "sessions-*.json")
	if err != nil {
		return fmt.Errorf("create a temporary file: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write the sessions: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close the sessions file: %w", err)
	}
	if err := privateFile(temp.Name()); err != nil {
		return fmt.Errorf("set the sessions file's permissions: %w", err)
	}
	if err := os.Rename(temp.Name(), s.path); err != nil {
		return fmt.Errorf("replace %s: %w", s.path, err)
	}
	s.saved = now
	return nil
}

// tokenHash is what a session keeps of its token.
func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
