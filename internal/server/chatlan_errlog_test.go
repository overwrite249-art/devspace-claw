package server

import (
	"bytes"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestLANHandshakeErrorsOnceAMinutePerClient(t *testing.T) {
	var out bytes.Buffer
	now := time.Date(2026, 12, 13, 13, 0, 0, 0, time.UTC)
	w := &lanErrorWriter{out: &out, every: time.Minute, now: func() time.Time { return now }, seen: map[netip.Prefix]*lanHandshakeSeen{}}
	line := func(addr string) string {
		return "2026/12/13 13:00:00 http: TLS handshake error from " + addr + ": remote error: tls: unknown certificate\n"
	}
	write := func(s string) {
		if n, err := w.Write([]byte(s)); err != nil || n != len(s) {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	write(line("192.168.1.20:50001"))
	write(line("192.168.1.20:50002")) // same phone, another port: held
	write(line("192.168.1.20:50003"))
	write(line("192.168.1.21:40000")) // another phone: its own minute
	write("2026/12/13 13:00:00 http: Accept error: something else\n")
	if got := strings.Count(out.String(), "\n"); got != 3 {
		t.Fatalf("%d lines, want 3:\n%s", got, out.String())
	}
	now = now.Add(61 * time.Second)
	write(line("192.168.1.20:50004"))
	last := out.String()[strings.LastIndex(strings.TrimRight(out.String(), "\n"), "\n")+1:]
	if !strings.Contains(last, "50004") || !strings.Contains(last, "(and 2 more from 192.168.1.20/32 in the last minute)") {
		t.Fatalf("after a minute: %q", last)
	}
	// Ten quiet minutes later the addresses are forgotten.
	now = now.Add(11 * time.Minute)
	write(line("192.168.1.99:1"))
	if len(w.seen) != 1 {
		t.Fatalf("%d addresses kept, want 1", len(w.seen))
	}
}

// One IPv6 host's many addresses are one source (its /64), and past the cap
// new sources share one bucket (Iris on b7cdb95).
func TestLANHandshakeSourcesAreBounded(t *testing.T) {
	var out bytes.Buffer
	now := time.Date(2026, 12, 13, 13, 0, 0, 0, time.UTC)
	w := &lanErrorWriter{out: &out, every: time.Minute, now: func() time.Time { return now }, seen: map[netip.Prefix]*lanHandshakeSeen{}}
	say := func(addr string) {
		_, _ = w.Write([]byte("http: TLS handshake error from " + addr + ": EOF\n"))
	}
	say("[fd00:1:2:3::1]:5000")
	say("[fd00:1:2:3::abcd]:5001")
	say("[fd00:1:2:3:ffff::9]:5002")
	if n := strings.Count(out.String(), "\n"); n != 1 || len(w.seen) != 1 {
		t.Fatalf("one /64: %d lines, %d sources", n, len(w.seen))
	}
	for i := range lanHandshakeKeep + 50 {
		say(netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}), 1).String())
	}
	if len(w.seen) > lanHandshakeKeep+1 {
		t.Fatalf("%d sources kept, want at most %d", len(w.seen), lanHandshakeKeep+1)
	}
	if w.seen[lanHandshakeOthers] == nil {
		t.Fatal("no shared bucket past the cap")
	}
}
