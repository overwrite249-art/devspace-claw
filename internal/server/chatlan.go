package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	stdlog "log"

	"github.com/rs/zerolog/log"
	"mcp_coder/internal/chatauth"
	"mcp_coder/internal/config"
	"mcp_coder/internal/lannet"
)

// The chat on the local network (Mike via Zeus #31807, TODO #1001): a phone at
// home signs in over the LAN, never through the tunnel. A listener of its own,
// on the machine's private addresses only (never a wildcard), serving the chat
// page alone (the MCP endpoint stays on loopback), open only while
// chat.lan = on, a chat password is set and every connected network is one
// Windows calls Private (a café's Wi-Fi is RFC 1918 too: Iris #31826). HTTPS
// with a self-signed certificate made once, its fingerprint shown at the PC
// to compare on the phone; chat.lanTLS = off serves plain HTTP, and only with a
// TOTP code on, since the password then crosses the Wi-Fi readable.

const (
	// lanCheckEvery is how often the listener's conditions are looked at
	// again (the network's category, the addresses, the settings).
	lanCheckEvery = 10 * time.Second
	// lanCookie is the plain-HTTP session cookie: no __Host- prefix, which
	// needs Secure.
	lanCookie = "devspace-lan"
	lanCert   = "lan-cert.pem"
	lanKey    = "lan-key.pem"
)

// The network as lanWanted sees it; a test sets its own.
var lanListenable = lannet.Listenable

// lanChat is the LAN listener's state.
type lanChat struct {
	mu    sync.Mutex
	bound []netip.AddrPort
	// nets is each bound address's on-link prefix: a request must come
	// from inside the one it arrived on (Iris F1, TODO #1004).
	nets       map[netip.AddrPort]netip.Prefix
	plain      bool
	servers    []*http.Server
	cert       *tls.Certificate
	print      string // the certificate's SHA-256, colon-separated
	why        string // why it is closed, said once per change
	stop       chan struct{}
	stopOnce   sync.Once
	stopped    sync.WaitGroup
	conditions func() lanWant // the settings and the network (a test sets it)
	// mode is the session mode it last opened with (chatauth.ModeLAN or
	// ModeLANPlain); "" before the first or after chat.lan went off.
	mode string
	// checked is when the adapters were last read for a request, and live
	// the addresses still listenable then (Iris n1: a network turning
	// Public closes the door within a second, not at the next tick).
	checked  time.Time
	live     []netip.Addr
	checking bool // one request reads the adapters; the others use live (Iris n4)
	// errLog is the LAN servers' ErrorLog, kept across reopenings so its
	// once-a-minute memory of handshake errors holds (Zeus #36119).
	errLog *stdlog.Logger
}

// lanRecheck is how long a request trusts the last read of the adapters.
const lanRecheck = time.Second

// The LAN server's bounds (Iris n2): a request's body within 30 s, an answer
// within a long poll's longest wait and half a minute more, headers 64 KB.
const (
	lanReadTimeout  = 30 * time.Second
	lanWriteTimeout = maxChatPoll*time.Second + 30*time.Second
	lanMaxHeader    = 64 << 10
)

// lanWant is what the listener should be.
type lanWant struct {
	open   bool
	off    bool   // closed by the settings (chat.lan off), not the network
	why    string // when not open
	port   int
	plain  bool
	locals []lannet.Local
}

// lanSettings are the chat.lan settings from the config file (live).
type lanSettings struct {
	on    bool
	port  int
	plain bool
}

func (s *Server) lanSettings() lanSettings {
	stored, err := config.LoadStored(s.cfg.ConfigDir)
	if err != nil {
		return lanSettings{}
	}
	port := stored.ChatLANPort
	if port <= 0 || port > 65535 {
		port = s.cfg.Port + 1
	}
	return lanSettings{on: stored.ChatLAN == "on", port: port, plain: stored.ChatLANTLS == "off"}
}

// lanWanted is whether the listener should be open now, and on what.
func (s *Server) lanWanted() lanWant {
	set := s.lanSettings()
	switch {
	case !set.on:
		return lanWant{off: true, why: "off (mcp-coder config set chat.lan on)"}
	case s.remote == nil:
		return lanWant{why: "off: the chat's sessions are unavailable (see the log)"}
	}
	if _, ok := s.remote.secrets.Password(); !ok {
		return lanWant{why: "off until a chat password is set (mcp-coder config chat-password)"}
	}
	if _, totp := s.remote.secrets.TOTP(); set.plain && !totp {
		return lanWant{why: "off: plain HTTP (chat.lanTLS = off) needs a TOTP code on, or the password crosses the Wi-Fi alone (mcp-coder config chat-totp)"}
	}
	locals, err := lanListenable()
	if err != nil {
		return lanWant{why: "closed: the networks can't be read: " + err.Error()}
	}
	if len(locals) == 0 {
		return lanWant{why: "closed: no network adapter is on a network Windows rates Private with a private address (set your home network to Private: Settings > Network & internet > Wi-Fi > its properties; office, VPN and virtual adapters are never used)"}
	}
	return lanWant{open: true, port: set.port, plain: set.plain, locals: locals}
}

// watchLAN keeps the LAN listener as lanWanted says, until closeLAN.
func (s *Server) watchLAN() {
	lc := &lanChat{stop: make(chan struct{}), conditions: s.lanWanted}
	s.lan = lc
	lc.stopped.Add(1)
	go func() {
		defer lc.stopped.Done()
		tick := time.NewTicker(lanCheckEvery)
		defer tick.Stop()
		for {
			s.applyLAN(lc.conditions())
			select {
			case <-lc.stop:
				s.shutLAN("")
				return
			case <-tick.C:
			}
		}
	}()
}

// closeLAN stops the watcher and closes the listener; again is a no-op.
func (s *Server) closeLAN() {
	if lc := s.lan; lc != nil {
		lc.stopOnce.Do(func() { close(lc.stop) })
		lc.stopped.Wait()
	}
}

// applyLAN opens, moves or closes the listener for want.
func (s *Server) applyLAN(want lanWant) {
	lc := s.lan
	mode := chatauth.ModeLAN
	if want.plain {
		mode = chatauth.ModeLANPlain
	}
	lc.mu.Lock()
	was := lc.mode
	switch {
	case !want.open && want.off:
		lc.mode = ""
	case want.open:
		lc.mode = mode
	}
	lc.mu.Unlock()
	// chat.lan off, or chat.lanTLS switched: every LAN session ends (Iris
	// F2, TODO #1005); a network that turns Public only closes the door.
	switch {
	case was != "" && !want.open && want.off:
		s.endLANSessions("chat.lan was turned off")
	case was != "" && want.open && was != mode:
		s.endLANSessions("chat.lanTLS changed")
	}
	if !want.open {
		s.shutLAN(want.why)
		return
	}
	var bound []netip.AddrPort
	nets := map[netip.AddrPort]netip.Prefix{}
	for _, l := range want.locals {
		ap := netip.AddrPortFrom(l.Addr(), uint16(want.port))
		bound = append(bound, ap)
		nets[ap] = l.Prefix.Masked()
	}
	lc.mu.Lock()
	same := slices.Equal(lc.bound, bound) && maps.Equal(lc.nets, nets) && lc.plain == want.plain && len(lc.servers) > 0
	lc.mu.Unlock()
	if same {
		return
	}
	s.shutLAN("")
	var cfg *tls.Config
	if !want.plain {
		cert, print, replaced, err := lanCertificate(filepath.Join(s.cfg.StateDir, "chat"))
		if err != nil {
			s.noteLAN("closed: no certificate: " + err.Error())
			return
		}
		if replaced {
			console().Warn("LAN chat: the kept certificate's key was not this user's alone: a new one was made, so its fingerprint changed (compare it on the phone again)")
			log.Warn().Msg("chat_lan_cert_replaced")
		}
		lc.mu.Lock()
		lc.cert, lc.print = cert, print
		lc.mu.Unlock()
		cfg = &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12}
	}
	console().OK("LAN chat: opening on %s; Windows may ask once whether to allow it: allow Private networks only", joinAddrs(bound))
	lc.mu.Lock()
	if lc.errLog == nil {
		lc.errLog = newLANErrorLog(stdlog.Writer())
	}
	lanErrors := lc.errLog
	lc.mu.Unlock()
	var servers []*http.Server
	var opened []netip.AddrPort
	for _, ap := range bound {
		l, err := net.Listen("tcp", ap.String())
		if err != nil {
			log.Warn().Err(err).Str("addr", ap.String()).Msg("chat_lan_listen_failed")
			continue
		}
		if cfg != nil {
			// A plain http:// request gets a redirect to https (TODO #1073).
			l = tls.NewListener(lanSniffListener{l}, cfg)
		}
		// Bounded reads and writes (Iris n2): a write may last a long poll.
		srv := &http.Server{Handler: s.lanHandler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: lanReadTimeout,
			WriteTimeout: lanWriteTimeout, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: lanMaxHeader,
			// A phone's repeated 'unknown certificate' handshakes: once a minute each (Zeus #36119).
			ErrorLog: lanErrors}
		go func() { _ = srv.Serve(l) }()
		servers = append(servers, srv)
		opened = append(opened, ap)
	}
	kept := map[netip.AddrPort]netip.Prefix{}
	for _, ap := range opened {
		kept[ap] = nets[ap]
	}
	lc.mu.Lock()
	lc.servers, lc.bound, lc.nets, lc.plain, lc.why = servers, opened, kept, want.plain, ""
	// Just read: the opened addresses are the listenable ones now.
	lc.checked, lc.live = time.Now(), nil
	for _, ap := range opened {
		lc.live = append(lc.live, ap.Addr())
	}
	print := lc.print
	lc.mu.Unlock()
	if len(opened) == 0 {
		s.noteLAN("closed: no private address could be listened on (see the log)")
		return
	}
	for _, u := range s.lanURLs() {
		if want.plain {
			console().Warn("LAN chat at %s: plain HTTP: the session cookie is visible on this network", u)
		} else {
			console().OK("LAN chat at %s; the certificate's SHA-256 to compare on the phone once: %s", u, print)
		}
	}
	log.Info().Str("addrs", joinAddrs(opened)).Bool("plain", want.plain).Msg("chat_lan_open")
}

// endLANSessions signs every LAN phone out, and says so in the chat.
func (s *Server) endLANSessions(why string) {
	if s.remote == nil {
		return
	}
	n := s.remote.sessions.EndWhere(func(x chatauth.Session) bool {
		return x.Mode == chatauth.ModeLAN || x.Mode == chatauth.ModeLANPlain
	})
	if n == 0 {
		return
	}
	log.Info().Int("count", n).Str("why", why).Msg("chat_lan_sessions_ended")
	if s.chat != nil {
		_, _ = s.chat.store.Notice(fmt.Sprintf("%s: the %d phone session(s) on the local network were signed out.", why, n))
	}
}

// shutLAN closes the listener, saying why once when there is a reason.
func (s *Server) shutLAN(why string) {
	lc := s.lan
	lc.mu.Lock()
	servers := lc.servers
	lc.servers, lc.bound, lc.nets = nil, nil, nil
	lc.mu.Unlock()
	for _, srv := range servers {
		_ = srv.Close()
	}
	if why != "" {
		s.noteLAN(why)
	}
}

func (s *Server) noteLAN(why string) {
	lc := s.lan
	lc.mu.Lock()
	changed := lc.why != why
	lc.why = why
	lc.mu.Unlock()
	if changed {
		console().OK("LAN chat: %s", why)
		log.Info().Str("why", why).Msg("chat_lan_closed")
	}
}

// lanBound is where the listener is open now, and whether over plain HTTP.
func (s *Server) lanBound() ([]netip.AddrPort, bool) {
	if s.lan == nil {
		return nil, false
	}
	s.lan.mu.Lock()
	defer s.lan.mu.Unlock()
	return slices.Clone(s.lan.bound), s.lan.plain
}

// lanURLs are the chat's LAN addresses as a phone types them.
func (s *Server) lanURLs() []string {
	bound, plain := s.lanBound()
	scheme := "https://"
	if plain {
		scheme = "http://"
	}
	var out []string
	for _, ap := range bound {
		out = append(out, scheme+ap.String()+chatPath)
	}
	return out
}

func joinAddrs(aps []netip.AddrPort) string {
	parts := make([]string, len(aps))
	for i, ap := range aps {
		parts[i] = ap.String()
	}
	return strings.Join(parts, ", ")
}

// lanHandler is the chat page and its API for the LAN listener: the same
// handlers behind the LAN guard (lanAccessOf); nothing else is served.
func (s *Server) lanHandler() http.Handler {
	page := s.chatWebFor(s.lanAccessOf)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != chatPath && !strings.HasPrefix(r.URL.Path, chatPath+"/") {
			http.NotFound(w, r)
			return
		}
		page.ServeHTTP(w, r)
	})
}

// errLANOnly answers a request that came some other way than the LAN.
var errLANOnly = errors.New("the chat is served on this machine and on the local network only, never through the tunnel")

// lanAccessOf is the LAN guard: a private source address straight from the
// network (no proxy's headers), inside the on-link prefix of the address it
// arrived on (not routed in from a VPN: Iris F1), under one of the bound
// addresses as its Host (no other name: DNS rebinding), while that address's
// network is still rated Private, with a chat password set.
func (s *Server) lanAccessOf(r *http.Request) (webCall, error) {
	bound, plain := s.lanBound()
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return webCall{}, errors.New("the LAN chat needs a network address")
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !lannet.Private(ip) {
		return webCall{}, errors.New("the LAN chat answers the local network only")
	}
	for _, header := range proxyHeaders {
		if r.Header.Get(header) != "" {
			return webCall{}, errLANOnly
		}
	}
	at, err := netip.ParseAddrPort(r.Host)
	if err != nil || !slices.Contains(bound, netip.AddrPortFrom(at.Addr().Unmap(), at.Port())) {
		return webCall{}, errors.New("open the LAN chat at the address the PC shows")
	}
	local, ok := s.lanArrivedOn(r)
	if !ok || !local.prefix.Contains(ip.Unmap()) {
		return webCall{}, errors.New("the LAN chat answers the devices on this machine's own network only")
	}
	if !s.lanStillListenable(local.addr.Addr()) {
		return webCall{}, errors.New("the LAN chat is closed: the network is no longer rated Private")
	}
	if s.remote == nil {
		return webCall{}, errNoRemote
	}
	if _, ok := s.remote.secrets.Password(); !ok {
		return webCall{}, errNoRemote
	}
	scheme := "https://"
	if plain {
		scheme = "http://"
	}
	return webCall{access: accessRemote, lan: true, plain: plain, origin: scheme + r.Host, ip: ip.Unmap().String(),
		key: limitKey(net.IP(ip.Unmap().AsSlice()))}, nil
}

// lanLocal is the bound address a request arrived on, with its prefix.
type lanLocal struct {
	addr   netip.AddrPort
	prefix netip.Prefix
}

// lanArrivedOn is the bound address r came in on (the connection's local
// address), and its on-link prefix.
func (s *Server) lanArrivedOn(r *http.Request) (lanLocal, bool) {
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || local == nil {
		return lanLocal{}, false
	}
	ap, err := netip.ParseAddrPort(local.String())
	if err != nil {
		return lanLocal{}, false
	}
	ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	s.lan.mu.Lock()
	defer s.lan.mu.Unlock()
	prefix, ok := s.lan.nets[ap]
	return lanLocal{addr: ap, prefix: prefix}, ok
}

// lanStillListenable reports whether addr is still on a Private network's
// adapter, reading the adapters at most once a second (Iris n1).
func (s *Server) lanStillListenable(addr netip.Addr) bool {
	lc := s.lan
	lc.mu.Lock()
	if time.Since(lc.checked) >= lanRecheck && !lc.checking {
		lc.checking = true
		lc.mu.Unlock()
		locals, err := lanListenable()
		var live []netip.Addr
		if err == nil {
			for _, l := range locals {
				live = append(live, l.Addr())
			}
		}
		lc.mu.Lock()
		lc.checked, lc.live, lc.checking = time.Now(), live, false
	}
	ok := slices.Contains(lc.live, addr)
	lc.mu.Unlock()
	return ok
}

// lanCertificate is the LAN listener's certificate, made once (ECDSA P-256,
// ten years) in dir with its key owner-only, and its SHA-256 fingerprint.
// A kept key that is not this user's alone is not used: a new pair is made
// and replaced says so (the fingerprint changes: Iris F3, TODO #1006).
func lanCertificate(dir string) (cert *tls.Certificate, print string, replaced bool, err error) {
	certPath, keyPath := filepath.Join(dir, lanCert), filepath.Join(dir, lanKey)
	if _, statErr := os.Stat(keyPath); statErr == nil {
		if chatauth.OwnerOnly(keyPath) {
			if kept, err := tls.LoadX509KeyPair(certPath, keyPath); err == nil {
				return &kept, certPrint(kept.Certificate[0]), false, nil
			}
		}
		replaced = true
	}
	cert, print, err = newLANCertificate(certPath, keyPath)
	return cert, print, replaced, err
}

// newLANCertificate makes the pair: the key written owner-only from the
// start (chatauth.WritePrivate), then the certificate.
func newLANCertificate(certPath, keyPath string) (*tls.Certificate, string, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, "", err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, "", err
	}
	host, _ := os.Hostname()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "mcp-coder chat on " + host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(10, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	for _, a := range lannet.PrivateAddrs() {
		template.IPAddresses = append(template.IPAddresses, net.IP(a.AsSlice()))
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, "", err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, "", err
	}
	if err := chatauth.WritePrivate(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})); err != nil {
		return nil, "", fmt.Errorf("the key: %w", err)
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return nil, "", err
	}
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, "", err
	}
	return &cert, certPrint(der), nil
}

// certPrint is der's SHA-256 as colon-separated hex pairs, as phones show it.
func certPrint(der []byte) string {
	sum := sha256.Sum256(der)
	h := strings.ToUpper(hex.EncodeToString(sum[:]))
	pairs := make([]string, 0, len(h)/2)
	for i := 0; i < len(h); i += 2 {
		pairs = append(pairs, h[i:i+2])
	}
	return strings.Join(pairs, ":")
}
