package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mcp_coder/internal/config"
)

// srvRecord is what cloudflared said on Mike's machine while its DNS was
// broken (Mike #4422).
const srvRecord = "Couldn't resolve SRV record region1.v2.argotunnel.com"

// A cloudflared that exited before it gave a URL, as with a broken DNS, left
// the server local for good: "runs locally only", and no other try (Mike
// #4422, TODO #189). It is tried again until the tunnel opens, and the page
// is told of each try.
func TestTheTunnelIsTriedAgainUntilItOpens(t *testing.T) {
	s := &Server{cfg: tokened(), openDelays: []time.Duration{time.Millisecond}}
	calls := 0
	var seen []*tunnelPage
	url := s.startTunnelWith(func(try int) tunnelTry {
		calls++
		if try != calls {
			t.Errorf("call %d was try %d", calls, try)
		}
		seen = append(seen, s.tunnelPageView())
		if calls < 4 {
			return tunnelTry{why: srvRecord}
		}
		return tunnelTry{url: "https://back.trycloudflare.com"}
	})
	if url != "https://back.trycloudflare.com" || calls != 4 {
		t.Fatalf("url %q after %d tries, want the tunnel on try 4", url, calls)
	}
	// The first try is the start's own; from the second on the page shows
	// the try running and what the one before it said.
	if seen[0] != nil {
		t.Errorf("the page showed a try before any failed: %+v", seen[0])
	}
	for i, p := range seen[1:] {
		if p == nil || p.Try != i+2 || !p.Next.IsZero() || p.Why != srvRecord {
			t.Errorf("the page during try %d: %+v", i+2, p)
		}
	}
	if p := s.tunnelPageView(); p != nil {
		t.Errorf("the page still shows tries with the tunnel open: %+v", p)
	}
}

// 10 s, 30 s, 1 min, then every 2 min until the tunnel opens (Mike #4422).
func TestTheTunnelTriesKeepTheirSchedule(t *testing.T) {
	s := &Server{}
	for i, want := range []time.Duration{10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 2 * time.Minute, 2 * time.Minute} {
		if got := s.openDelay(i + 1); got != want {
			t.Errorf("the pause after try %d is %s, want %s", i+1, got, want)
		}
	}
}

// Between tries the page says which try comes and when (its poll woken), and
// server_status what the last one said; the server serves meanwhile.
func TestBetweenTunnelTriesThePageSaysWhen(t *testing.T) {
	srv, _ := chatServer(t)
	srv.cfg.AuthToken = "t"
	srv.openDelays = []time.Duration{time.Hour}
	before := srv.chat.store.Version()
	tried := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.startTunnelWith(func(int) tunnelTry {
			select {
			case tried <- struct{}{}:
			default:
			}
			return tunnelTry{why: srvRecord}
		})
	}()
	t.Cleanup(func() { srv.stopTunnel(); <-done })
	<-tried
	waitForTunnel(t, 5*time.Second, "the page told of the next try", func() bool {
		p := srv.tunnelPageView()
		return p != nil && !p.Next.IsZero()
	})
	if srv.chat.store.Version() == before {
		t.Error("the page's poll was not woken for the next try")
	}

	handler := srv.routes(http.NewServeMux())
	r := httptest.NewRequest("GET", "/chat/api/poll?init=1", nil)
	r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var poll chatPollAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &poll); err != nil {
		t.Fatalf("poll: %v (%s)", err, w.Body.String())
	}
	p := poll.Activity.Tunnel
	if p == nil || p.Try != 2 || p.Why != srvRecord || time.Until(p.Next) < 59*time.Minute {
		t.Fatalf("the poll's tunnel = %+v, want try 2 in an hour after %q", p, srvRecord)
	}
	if st := srv.TunnelReport(0); st.State != tunnelRestarting || st.LastExit != srvRecord {
		t.Errorf("the tunnel report between tries: %+v", st)
	}
}

// A stop between tries ends them at once, and the page shows none.
func TestAStopEndsTheTunnelTries(t *testing.T) {
	s := &Server{cfg: tokened(), openDelays: []time.Duration{time.Hour}}
	tried := make(chan struct{}, 1)
	done := make(chan string, 1)
	go func() {
		done <- s.startTunnelWith(func(int) tunnelTry {
			select {
			case tried <- struct{}{}:
			default:
			}
			return tunnelTry{why: srvRecord}
		})
	}()
	<-tried
	s.stopTunnel()
	select {
	case url := <-done:
		if url != "" {
			t.Errorf("a tunnel after the stop: %q", url)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the tries went on after the stop")
	}
	if p := s.tunnelPageView(); p != nil {
		t.Errorf("the page shows tries after the stop: %+v", p)
	}
}

// No cloudflared, or a named tunnel's configuration wrong: another try would
// only repeat it, so the server says it runs locally and tries no more.
func TestAFinalTunnelFailureIsNotTriedAgain(t *testing.T) {
	s := &Server{cfg: tokened(), openDelays: []time.Duration{time.Millisecond}}
	calls := 0
	if url := s.startTunnelWith(func(int) tunnelTry { calls++; return tunnelTry{final: true} }); url != "" || calls != 1 {
		t.Errorf("url %q after %d tries, want none after 1", url, calls)
	}
	if p := s.tunnelPageView(); p != nil {
		t.Errorf("the page shows tries after a final failure: %+v", p)
	}

	cfg := tokened()
	cfg.Tunnel.Cloudflared = "webcoder" // publicUrl stays the loopback default
	named := &Server{cfg: cfg}
	if got := named.startNamedCloudflared("webcoder", 1); got.url != "" || !got.final {
		t.Errorf("a named tunnel with a loopback publicUrl: %+v, want a final failure", got)
	}
}

// A cloudflared that exits before its URL ends the try at once, not after
// the wait for a URL, and the try says what it printed, without the time.
func TestACloudflaredThatExitsEarlyEndsItsTryAtOnce(t *testing.T) {
	s := &Server{cfg: config.DefaultConfig()}
	t.Cleanup(s.stopTunnel)
	started := time.Now()
	res := s.launchChild(quickSpec("exit-before-url", 2*time.Minute))
	if res.child != nil {
		discardChild(res.child)
		t.Fatalf("a tunnel from a cloudflared that exited: %s", res.url)
	}
	if waited := time.Since(started); waited > time.Minute {
		t.Errorf("the try waited %v on a cloudflared that had exited", waited)
	}
	if why := tryFailure(res, 2*time.Minute); !strings.HasPrefix(why, srvRecord) {
		t.Errorf("the try's failure = %q, want cloudflared's own words from %q", why, srvRecord)
	}
}

// Without an error line a try says how it ended.
func TestATunnelTryWithoutAnErrorLineSaysHowItEnded(t *testing.T) {
	quiet := newTunnelLog("cloudflared")
	quiet.add("INF Starting tunnel")
	if got := tryFailure(tunnelResult{exited: true, output: quiet}, time.Minute); got != "cloudflared exited before it gave a URL" {
		t.Errorf("an exit: %q", got)
	}
	if got := tryFailure(tunnelResult{output: quiet}, 45*time.Second); got != "no URL within 45s" {
		t.Errorf("a silence: %q", got)
	}
	if got := tryFailure(tunnelResult{err: errors.New("exec: file not found")}, time.Minute); !strings.Contains(got, "exec: file not found") {
		t.Errorf("a start that failed: %q", got)
	}
}

// The page's chip for the tunnel between tries: which try and in how long,
// or the try running; what the last one said in its title.
func TestThePageTunnelChip(t *testing.T) {
	type chipCase struct {
		Tunnel map[string]any `json:"tunnel"`
	}
	type chip struct {
		Text  string `json:"text"`
		Title string `json:"title"`
	}
	at := "2026-12-08T19:50:00Z"
	cases := []chipCase{
		{map[string]any{"try": 3, "next": "2026-12-08T19:50:42Z", "why": srvRecord}},
		{map[string]any{"try": 4, "why": srvRecord}},
		{map[string]any{"try": 5, "next": "2026-12-08T19:49:59Z"}},
	}
	want := []chip{
		{"tunnel try 3 in 42s", "last try: " + srvRecord + "\nthe server serves locally meanwhile"},
		{"tunnel try 4 running", "last try: " + srvRecord + "\nthe server serves locally meanwhile"},
		{"tunnel try 5 running", "the server serves locally meanwhile"},
	}
	var got []chip
	runChatJS(t, "// ---- Small helpers", "// ---- Messages", "const state = { skew: 0 };", `
const at = Date.parse("`+at+`");
process.stdout.write(JSON.stringify(input.map((c) => tunnelChip(c.tunnel, at))));
`, cases, &got)
	for i, w := range want {
		if i >= len(got) || got[i] != w {
			t.Errorf("case %d: %+v, want %+v", i, got, w)
		}
	}
	data, err := chatUI.ReadFile("chatui/chat.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "tunnelChip(a.tunnel, at)") {
		t.Error("the activity strip does not draw the tunnel's chip")
	}
}
