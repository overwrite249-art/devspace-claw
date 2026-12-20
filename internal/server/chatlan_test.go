package server

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"mcp_coder/internal/chatauth"
	"mcp_coder/internal/config"
	"mcp_coder/internal/lannet"
)

// lanNetwork sets the adapters on Private networks lanWanted and the guard
// see for one test (prefixes such as 192.168.1.10/24).
func lanNetwork(t *testing.T, prefixes ...string) {
	t.Helper()
	old := lanListenable
	t.Cleanup(func() { lanListenable = old })
	var list []lannet.Local
	for _, p := range prefixes {
		list = append(list, lannet.Local{Prefix: netip.MustParsePrefix(p), Adapter: "Wi-Fi"})
	}
	lanListenable = func() ([]lannet.Local, error) { return list, nil }
}

// setLAN writes the chat.lan settings to srv's config file.
func setLAN(t *testing.T, srv *Server, on string, port int, tls string) {
	t.Helper()
	stored, err := config.LoadStored(srv.cfg.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	stored.ChatLAN, stored.ChatLANPort, stored.ChatLANTLS = on, port, tls
	if err := config.Save(stored); err != nil {
		t.Fatal(err)
	}
}

// The key is owner-only from the start; a kept key that is not is replaced,
// and the fingerprint changes (Iris F3, TODO #1006).
func TestTheLANKeyIsOwnerOnlyAndAnOpenOneIsReplaced(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "chat")
	_, first, replaced, err := lanCertificate(dir)
	if err != nil || replaced {
		t.Fatalf("made: %v, replaced %v", err, replaced)
	}
	keyPath := filepath.Join(dir, lanKey)
	if !chatauth.OwnerOnly(keyPath) {
		t.Fatal("the key is not this user's alone")
	}
	if _, again, replaced, err := lanCertificate(dir); err != nil || replaced || again != first {
		t.Fatalf("kept: %v, replaced %v, %q vs %q", err, replaced, again, first)
	}
	data, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	// The same key with an ordinary file's permissions (inherited, not
	// protected; elsewhere 0644).
	_ = os.Remove(keyPath)
	if err := os.WriteFile(keyPath, data, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(keyPath, 0o644)
	if chatauth.OwnerOnly(keyPath) {
		t.Skip("this file system keeps the key owner-only anyway")
	}
	_, third, replaced, err := lanCertificate(dir)
	if err != nil || !replaced || third == first {
		t.Fatalf("an open key: %v, replaced %v, print kept %v", err, replaced, third == first)
	}
	if !chatauth.OwnerOnly(keyPath) {
		t.Error("the new key is not this user's alone")
	}
}

// When the listener opens and when it stays closed (Iris #31826).
func TestTheLANListenerOpensOnlyWhenEverythingHolds(t *testing.T) {
	srv := remoteServer(t, false)
	if w := srv.lanWanted(); w.open || !w.off || !strings.Contains(w.why, "chat.lan on") {
		t.Errorf("chat.lan unset: %+v", w)
	}
	setLAN(t, srv, "on", 0, "")
	if w := srv.lanWanted(); !w.open || w.plain || w.port != srv.cfg.Port+1 || len(w.locals) != 1 {
		t.Errorf("on, TLS, default port: %+v", w)
	}
	lanNetwork(t)
	if w := srv.lanWanted(); w.open || w.off || !strings.Contains(w.why, "rates Private") {
		t.Errorf("no adapter on a Private network: %+v", w)
	}
	lanListenable = func() ([]lannet.Local, error) { return nil, errors.New("COM is out") }
	if w := srv.lanWanted(); w.open || !strings.Contains(w.why, "COM is out") {
		t.Errorf("the adapters unreadable: %+v", w)
	}
	lanNetwork(t, "192.168.1.10/24")
	setLAN(t, srv, "on", 8123, "off")
	if w := srv.lanWanted(); w.open || !strings.Contains(w.why, "TOTP") {
		t.Errorf("plain HTTP without a code: %+v", w)
	}
	secret, _ := chatauth.NewTOTPSecret()
	_ = chatauth.SaveSecret(srv.cfg.ConfigDir, chatauth.TOTPFile, secret)
	if w := srv.lanWanted(); !w.open || !w.plain || w.port != 8123 {
		t.Errorf("plain HTTP with a code: %+v", w)
	}
	_ = chatauth.RemoveSecret(srv.cfg.ConfigDir, chatauth.PasswordFile)
	if w := srv.lanWanted(); w.open || !strings.Contains(w.why, "chat password") {
		t.Errorf("no password: %+v", w)
	}
}

// A real listener on loopback (the only address a test may bind): TLS with
// the certificate made once and kept owner-only, the chat alone served, and
// loopback refused by the guard as not the local network.
func TestTheLANListenerServesTLSAndTheChatAlone(t *testing.T) {
	srv := remoteServer(t, false)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	loop := []lannet.Local{{Prefix: netip.MustParsePrefix("127.0.0.1/8")}}
	srv.applyLAN(lanWant{open: true, port: port, locals: loop})
	t.Cleanup(func() { srv.shutLAN("") })
	bound, plain := srv.lanBound()
	if len(bound) != 1 || plain {
		t.Fatalf("bound %v plain %v", bound, plain)
	}
	if _, err := os.Stat(filepath.Join(srv.cfg.StateDir, "chat", lanKey)); err != nil {
		t.Errorf("the key: %v", err)
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // the test's own self-signed certificate
	get := func(path string) (int, string) {
		resp, err := client.Get("https://" + bound[0].String() + path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	if code, _ := get("/mcp"); code != http.StatusNotFound {
		t.Errorf("/mcp: %d", code)
	}
	if code, body := get("/chat"); code != http.StatusForbidden || !strings.Contains(body, "local network only") {
		t.Errorf("/chat from loopback: %d %q", code, body)
	}
	if resp, err := (&http.Client{Timeout: 5 * time.Second}).Get("http://" + bound[0].String() + "/chat"); err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("plain HTTP to the TLS listener: %d", resp.StatusCode)
		}
	}
	first := srv.lan.print
	srv.shutLAN("")
	srv.applyLAN(lanWant{open: true, port: port, locals: loop})
	if srv.lan.print != first || !strings.Contains(first, ":") {
		t.Errorf("the certificate changed on reopening: %q then %q", first, srv.lan.print)
	}
	srv.applyLAN(lanWant{why: "closed: test"})
	if bound, _ := srv.lanBound(); len(bound) != 0 {
		t.Errorf("still bound after closing: %v", bound)
	}
	if resp, err := client.Get("https://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/chat"); err == nil {
		_ = resp.Body.Close()
		t.Error("the closed listener still answers")
	}
}
