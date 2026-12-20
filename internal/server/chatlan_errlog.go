package server

import (
	"bytes"
	"fmt"
	"io"
	stdlog "log"
	"net/netip"
	"regexp"
	"sync"
	"time"
)

// A phone shown the LAN chat's self-signed certificate retries its
// handshake until the user accepts it, and each try printed "http: TLS
// handshake error from <ip>:<port>: remote error: tls: unknown certificate"
// on the console (Zeus #36119). lanErrorLog passes the server's error lines
// on, but a handshake error at most once a minute per client address, with
// how many it held back since.

const lanHandshakeEvery = time.Minute

var lanHandshakeLine = regexp.MustCompile(`^http: TLS handshake error from (\S+): `)

// lanErrorWriter is the LAN servers' ErrorLog output.
type lanErrorWriter struct {
	out   io.Writer
	every time.Duration
	now   func() time.Time

	mu   sync.Mutex
	seen map[netip.Prefix]*lanHandshakeSeen
}

// lanHandshakeKeep is how many sources the writer remembers; past it, new
// ones share one bucket (Iris on b7cdb95: these errors come before the LAN
// guard, so any source reaching the port lands here).
const lanHandshakeKeep = 1024

// lanHandshakeOthers is that shared bucket's key.
var lanHandshakeOthers = netip.Prefix{}

// lanHandshakeSource is who a line is from: an IPv4 address, or an IPv6
// address's /64 (one host may use endless addresses of it, as limitKey has it).
func lanHandshakeSource(ip netip.Addr) netip.Prefix {
	if ip.Is4() {
		return netip.PrefixFrom(ip, 32)
	}
	p, _ := ip.Prefix(64)
	return p
}

type lanHandshakeSeen struct {
	last time.Time
	held int
}

func newLANErrorLog(out io.Writer) *stdlog.Logger {
	return stdlog.New(&lanErrorWriter{out: out, every: lanHandshakeEvery, now: time.Now, seen: map[netip.Prefix]*lanHandshakeSeen{}}, "", stdlog.LstdFlags)
}

// Write gets one line per call (log.Logger writes each entry whole), with
// the logger's date first.
func (w *lanErrorWriter) Write(p []byte) (int, error) {
	line := p
	// The date and time LstdFlags put first: "2026/12/13 13:40:00 ".
	if len(line) > 20 && line[4] == '/' && line[19] == ' ' {
		line = line[20:]
	}
	m := lanHandshakeLine.FindSubmatch(line)
	if m == nil {
		return w.out.Write(p)
	}
	ap, err := netip.ParseAddrPort(string(m[1]))
	if err != nil {
		return w.out.Write(p)
	}
	src := lanHandshakeSource(ap.Addr().Unmap())
	now := w.now()
	w.mu.Lock()
	s := w.seen[src]
	if s == nil {
		w.prune(now)
		if len(w.seen) >= lanHandshakeKeep {
			src = lanHandshakeOthers
			s = w.seen[src]
		}
		if s == nil {
			s = &lanHandshakeSeen{}
			w.seen[src] = s
		}
	}
	if !s.last.IsZero() && now.Sub(s.last) < w.every {
		s.held++
		w.mu.Unlock()
		return len(p), nil
	}
	held := s.held
	s.last, s.held = now, 0
	w.mu.Unlock()
	if held > 0 {
		q := bytes.TrimRight(p, "\n")
		from := "other addresses"
		if src != lanHandshakeOthers {
			from = src.String()
		}
		_, err := fmt.Fprintf(w.out, "%s (and %d more from %s in the last minute)\n", q, held, from)
		return len(p), err
	}
	return w.out.Write(p)
}

// prune forgets the addresses quiet for ten periods, so the map stays small.
// The caller holds w.mu.
func (w *lanErrorWriter) prune(now time.Time) {
	for src, s := range w.seen {
		if !s.last.IsZero() && now.Sub(s.last) > 10*w.every {
			delete(w.seen, src)
		}
	}
}
