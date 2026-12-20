package server

import (
	"bufio"
	"crypto/tls"
	"io"
	stdlog "log"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// lanSniffServer serves "ok" over TLS behind lanSniffListener on loopback.
func lanSniffServer(t *testing.T) (addr string) {
	t.Helper()
	cert, _, _, err := lanCertificate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := tls.NewListener(lanSniffListener{raw}, &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12})
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}), ReadHeaderTimeout: 5 * time.Second, ErrorLog: discardLog()}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return raw.Addr().String()
}

// rawExchange writes req on a plain TCP connection and reads all it gets back.
func rawExchange(t *testing.T, addr, req string) string {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, req); err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(c)
	return string(got)
}

func TestLANPlainHTTPRedirectsToHTTPS(t *testing.T) {
	addr := lanSniffServer(t)
	// The Host a client sends is not where it is sent: the address it reached is.
	got := rawExchange(t, addr, "GET /chat/api?x=1 HTTP/1.1\r\nHost: evil.example\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(strings.NewReader(got)), nil)
	if err != nil {
		t.Fatalf("no HTTP answer: %q", got)
	}
	if resp.StatusCode != http.StatusPermanentRedirect {
		t.Fatalf("status %d, want 308", resp.StatusCode)
	}
	if loc, want := resp.Header.Get("Location"), "https://"+addr+"/chat/api?x=1"; loc != want {
		t.Fatalf("Location %q, want %q", loc, want)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "served over HTTPS") || strings.Contains(string(body), "ok") {
		t.Fatalf("page: %q", body)
	}
}

// discardLog keeps the handshake errors the tests cause off the output.
func discardLog() *stdlog.Logger { return stdlog.New(io.Discard, "", 0) }

func TestLANPlainHTTPOddPathsGoToTheChat(t *testing.T) {
	addr := lanSniffServer(t)
	for _, target := range []string{"//evil.example/x", "*", "http://evil.example/"} {
		got := rawExchange(t, addr, "GET "+target+" HTTP/1.1\r\nHost: x\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(strings.NewReader(got)), nil)
		if err != nil {
			t.Fatalf("%s: no HTTP answer: %q", target, got)
		}
		loc := resp.Header.Get("Location")
		if !strings.HasPrefix(loc, "https://"+addr+"/") || strings.Contains(loc, "evil") {
			t.Errorf("%s: Location %q", target, loc)
		}
	}
	// A request that is not HTTP at all still goes to the chat.
	got := rawExchange(t, addr, "GARBAGE\r\n\r\n")
	if !strings.Contains(got, "Location: https://"+addr+"/chat\r\n") {
		t.Errorf("garbage: %q", got)
	}
}

func TestLANNeitherTLSNorHTTPIsClosedUnanswered(t *testing.T) {
	addr := lanSniffServer(t)
	if got := rawExchange(t, addr, "\x00\x01\x02"); got != "" {
		t.Fatalf("answered %q", got)
	}
}

func TestLANTLSStillServes(t *testing.T) {
	addr := lanSniffServer(t)
	// A connection that says nothing holds its own goroutine, not Accept.
	idle, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idle.Close() }()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // the test's own self-signed certificate
	}}
	resp, err := client.Get("https://" + addr + "/chat")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ok" {
		t.Fatalf("body %q", body)
	}
}
