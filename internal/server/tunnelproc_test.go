package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"mcp_coder/internal/config"
)

// testTunnelURL matches the fake hostnames the helper process prints.
var testTunnelURL = regexp.MustCompile(`https://[a-zA-Z0-9.-]+\.trycloudflare\.com`).FindString

// TestTunnelHelperProcess stands in for cloudflared.
//
// It is this same test binary re-executed with GO_TUNNEL_HELPER set, which is
// the only way to get a child process that misbehaves on purpose without
// needing a real tunnel provider installed on the machine running the tests.
func TestTunnelHelperProcess(t *testing.T) {
	mode := os.Getenv("GO_TUNNEL_HELPER")
	if mode == "" {
		t.Skip("not a helper invocation")
	}

	switch mode {
	case "flood-after-url":
		// The URL first, so the parent stops waiting for it, and then far more
		// output than a pipe buffer will hold. A parent that stops reading once
		// it has the URL leaves this process blocked in a write forever, which
		// is exactly how a live tunnel used to wedge.
		fmt.Println("https://flood.trycloudflare.com")
		filler := strings.Repeat("x", 200)
		for i := 0; i < 10000; i++ {
			fmt.Printf("%d %s\n", i, filler)
		}
		fmt.Println("SENTINEL-PAST-THE-FLOOD")
		time.Sleep(time.Minute)
	case "long-line-before-url":
		// One line far past any single read buffer, with the URL behind it.
		fmt.Println(strings.Repeat("y", 300*1024))
		fmt.Println("https://long-line.trycloudflare.com")
		fmt.Println("SENTINEL-PAST-THE-LONG-LINE")
		time.Sleep(time.Minute)
	case "url-never-registers":
		// A quick tunnel's URL line, and then no connection: the edge cannot
		// carry a request yet, so the tunnel is not up.
		fmt.Println("INF |  https://unregistered.trycloudflare.com  |")
		time.Sleep(time.Minute)
	case "register-after-url":
		fmt.Println("INF |  https://registered.trycloudflare.com  |")
		time.Sleep(300 * time.Millisecond)
		fmt.Println("INF Registered tunnel connection connIndex=0 connection=x event=0 ip=198.41.192.27 location=mrs04 protocol=quic")
		time.Sleep(time.Minute)
	case "features-timeout":
		// What cloudflared prints where plain DNS TXT goes unanswered.
		fmt.Println("INF |  https://slow.trycloudflare.com  |")
		fmt.Println(`ERR Failed to fetch features, default to disable error="lookup cfd-features.argotunnel.com on 127.0.0.53:53: dial udp 127.0.0.53:53: i/o timeout"`)
		fmt.Println("INF Registered tunnel connection connIndex=0 connection=x event=0 ip=198.41.192.27 location=mrs04 protocol=quic")
		time.Sleep(time.Minute)
	case "print-sandbox":
		// For TestAHelperProcessReusesTheSandbox: where this process's
		// TestMain left the state folder.
		fmt.Println(os.Getenv("MCP_CODER_STATE_DIR"))
		os.Exit(0)
	case "exit-before-url":
		// What cloudflared printed on its way out while Mike's DNS was broken
		// (TODO #189): no URL, an error, an exit.
		fmt.Println("2026-12-08T19:20:11Z ERR Couldn't resolve SRV record region1.v2.argotunnel.com: lookup _v2-origintunneld._tcp.region1.v2.argotunnel.com: no such host")
		os.Exit(1)
	case "exit-after-url":
		fmt.Println("https://restarted.trycloudflare.com")
		os.Exit(3)
	case "linger-after-url":
		fmt.Println("https://lingering.trycloudflare.com")
		time.Sleep(time.Minute)
	}
	os.Exit(0)
}

// helperTunnel builds a provider command that is this test binary in helper mode.
func helperTunnel(mode string) func(context.Context) *exec.Cmd {
	self := os.Args[0]
	return func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, self, "-test.run=^TestTunnelHelperProcess$")
		cmd.Env = append(os.Environ(), "GO_TUNNEL_HELPER="+mode)
		return cmd
	}
}

// waitForTunnel polls because these outcomes come from a supervisor goroutine
// and a child process, so there is nothing to synchronise on directly.
func waitForTunnel(t *testing.T, limit time.Duration, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(limit)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within %s", what, limit)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func sawLine(output *tunnelLog, want string) bool {
	if output == nil {
		return false
	}
	for _, line := range output.tail(tunnelLogLines) {
		if strings.Contains(line, want) {
			return true
		}
	}
	return false
}

func TestAFloodOfProviderOutputDoesNotWedgeTheTunnel(t *testing.T) {
	s := &Server{cfg: config.DefaultConfig()}
	t.Cleanup(s.stopTunnel)

	res := s.runTunnel(tunnelSpec{
		provider: "cloudflared",
		detail:   "flood",
		timeout:  30 * time.Second,
		build:    helperTunnel("flood-after-url"),
		match:    testTunnelURL,
	})
	if res.url != "https://flood.trycloudflare.com" {
		t.Fatalf("no URL from the provider: url=%q err=%v reason=%q", res.url, res.err, res.reason)
	}

	// The sentinel is written after two megabytes, so it only ever arrives if
	// the pipes kept being drained after the URL was matched.
	waitForTunnel(t, 30*time.Second, "the output past the flood", func() bool {
		return sawLine(res.output, "SENTINEL-PAST-THE-FLOOD")
	})
}

func TestALineTooLongForOneBufferDoesNotStopTheDrain(t *testing.T) {
	s := &Server{cfg: config.DefaultConfig()}
	t.Cleanup(s.stopTunnel)

	res := s.runTunnel(tunnelSpec{
		provider: "cloudflared",
		detail:   "long line",
		timeout:  30 * time.Second,
		build:    helperTunnel("long-line-before-url"),
		match:    testTunnelURL,
	})
	if res.url != "https://long-line.trycloudflare.com" {
		t.Fatalf("a line longer than one read buffer hid the URL behind it: url=%q err=%v", res.url, res.err)
	}

	waitForTunnel(t, 30*time.Second, "the output past the long line", func() bool {
		return sawLine(res.output, "SENTINEL-PAST-THE-LONG-LINE")
	})
	if !sawLine(res.output, "line truncated at") {
		t.Error("an oversized line should be recorded as truncated, not dropped or glued to the next one")
	}
}

func TestATunnelThatDiesIsRestartedAndThenGivenUpOn(t *testing.T) {
	s := &Server{
		cfg:          config.DefaultConfig(),
		restartBase:  time.Millisecond,
		restartMax:   5 * time.Millisecond,
		restartLimit: 2,
	}
	t.Cleanup(s.stopTunnel)

	res := s.runTunnel(tunnelSpec{
		provider: "cloudflared",
		detail:   "dies at once",
		timeout:  30 * time.Second,
		build:    helperTunnel("exit-after-url"),
		match:    testTunnelURL,
	})
	if res.url == "" {
		t.Fatalf("no URL from the provider: err=%v reason=%q", res.err, res.reason)
	}

	waitForTunnel(t, 30*time.Second, "a restart", func() bool {
		return s.TunnelReport(0).Restarts >= 1
	})
	waitForTunnel(t, 30*time.Second, "giving up once the restart limit was reached", func() bool {
		return s.TunnelReport(0).State == tunnelDown
	})

	report := s.TunnelReport(0)
	if !strings.Contains(report.LastExit, "exit status 3") {
		t.Errorf("the exit status of the dead provider should be reported, got %q", report.LastExit)
	}

	if result := s.serverStatus(0).Result; !strings.Contains(result, "is down") {
		t.Errorf("server_status should say the tunnel is down, got:\n%s", result)
	}
}

func TestAStoppedTunnelIsNotRestarted(t *testing.T) {
	s := &Server{
		cfg:         config.DefaultConfig(),
		restartBase: time.Millisecond,
		restartMax:  2 * time.Millisecond,
	}

	res := s.runTunnel(tunnelSpec{
		provider: "cloudflared",
		detail:   "lingers",
		timeout:  30 * time.Second,
		build:    helperTunnel("linger-after-url"),
		match:    testTunnelURL,
	})
	if res.url == "" {
		t.Fatalf("no URL from the provider: err=%v reason=%q", res.err, res.reason)
	}
	if got := s.TunnelReport(0).State; got != tunnelUp {
		t.Fatalf("a running tunnel should report %q, got %q", tunnelUp, got)
	}

	s.stopTunnel()
	waitForTunnel(t, 30*time.Second, "the stopped state", func() bool {
		return s.TunnelReport(0).State == tunnelStopped
	})

	// Long enough for a supervisor that treats every exit as a failure to have
	// started a replacement.
	time.Sleep(300 * time.Millisecond)
	if got := s.TunnelReport(0); got.State != tunnelStopped || got.Restarts != 0 {
		t.Fatalf("a tunnel that was asked to stop must not be restarted, got %+v", got)
	}
}

func TestTheHealthBodyReportsTheTunnelToo(t *testing.T) {
	s := &Server{cfg: config.DefaultConfig()}

	rec := httptest.NewRecorder()
	s.handleHealth(rec, httptest.NewRequest(http.MethodGet, healthPath, nil))

	var body struct {
		OK     bool   `json:"ok"`
		Name   string `json:"name"`
		Tunnel struct {
			State    string `json:"state"`
			Restarts int    `json:"restarts"`
		} `json:"tunnel"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("the health body is not valid json: %v: %s", err, rec.Body.String())
	}

	if !body.OK || body.Name != "mcp-coder" {
		t.Errorf("the fields clients already read must not move: %s", rec.Body.String())
	}
	if body.Tunnel.State != tunnelOff {
		t.Errorf("with no tunnel running the state should be %q, got %q", tunnelOff, body.Tunnel.State)
	}
}

func TestServerStatusSaysWhenThereIsNoTunnel(t *testing.T) {
	s := &Server{cfg: config.DefaultConfig()}
	out := s.serverStatus(0)

	if out.Tunnel.State != tunnelOff {
		t.Errorf("state = %q, want %q", out.Tunnel.State, tunnelOff)
	}
	if !strings.Contains(out.Result, "none configured") {
		t.Errorf("the summary should say there is no tunnel, got:\n%s", out.Result)
	}
	if !strings.Contains(out.Result, "not started") {
		t.Errorf("a server that never called Start has no uptime to report, got:\n%s", out.Result)
	}
	if out.Version == "" {
		t.Error("the version should always be reported")
	}
}

// TestAHelperProcessReusesTheSandbox (Circe F15): the tunnel tests re-run this
// binary as a fake cloudflared, and each run's TestMain made a sandbox of its
// own that nothing removed (the helper exits or is killed), 309 of them in
// /tmp in a day. A process that inherits a sandbox now uses it.
func TestAHelperProcessReusesTheSandbox(t *testing.T) {
	out, err := helperTunnel("print-sandbox")(context.Background()).Output()
	if err != nil {
		t.Fatalf("helper: %v\n%s", err, out)
	}
	if got, want := strings.TrimSpace(string(out)), os.Getenv("MCP_CODER_STATE_DIR"); !strings.HasSuffix(got, want) || want == "" {
		t.Errorf("the helper's state folder is %q, want the parent's %q (a new sandbox leaks)", got, want)
	}
}

// quickSpec is the quick tunnel's own spec with the fake cloudflared behind it.
func quickSpec(mode string, timeout time.Duration) tunnelSpec {
	spec := quickTunnelSpec("cloudflared", "127.0.0.1", 7676)
	spec.build = helperTunnel(mode)
	spec.timeout = timeout
	return spec
}

// TestAQuickTunnelIsUpOnlyOnceItRegistered (TODO #81): cloudflared prints a
// quick tunnel's URL seconds before the edge accepts a connection (about 11 s
// where DNS TXT goes unanswered), and the server announced TUNNEL ACTIVE at the
// URL, while every request through it still failed.
func TestAQuickTunnelIsUpOnlyOnceItRegistered(t *testing.T) {
	s := &Server{cfg: config.DefaultConfig()}
	t.Cleanup(s.stopTunnel)
	if res := s.launchChild(quickSpec("url-never-registers", 2*time.Second)); res.url != "" {
		discardChild(res.child)
		t.Fatalf("a quick tunnel with no registered connection was up at %s", res.url)
	}

	started := time.Now()
	res := s.launchChild(quickSpec("register-after-url", 30*time.Second))
	if res.child != nil {
		t.Cleanup(func() { discardChild(res.child) })
	}
	if res.url != "https://registered.trycloudflare.com" {
		t.Fatalf("url = %q (err %v), want the quick tunnel's URL once registered", res.url, res.err)
	}
	if waited := time.Since(started); waited < 300*time.Millisecond {
		t.Errorf("up after %v, before the connection registered (300 ms)", waited)
	}
}

// TestASlowDNSFeatureLookupIsExplained (TODO #81): cloudflared waits 10 s for a
// DNS TXT lookup that some networks never answer, and nothing said why the
// tunnel took that long.
func TestASlowDNSFeatureLookupIsExplained(t *testing.T) {
	s := &Server{cfg: config.DefaultConfig()}
	t.Cleanup(s.stopTunnel)
	res := s.runTunnel(quickSpec("features-timeout", 30*time.Second))
	if res.url == "" {
		t.Fatalf("no tunnel: err %v", res.err)
	}
	hint := s.TunnelReport(0).Hint
	if !strings.Contains(hint, "DNS") || !strings.Contains(hint, "TXT") || !strings.Contains(hint, "over TLS") {
		t.Errorf("hint = %q, want why cloudflared waited and what removes the wait", hint)
	}
	if text := s.serverStatus(0).Result; !strings.Contains(text, hint) {
		t.Errorf("server_status does not carry the hint:\n%s", text)
	}
}

// TestAFastStartClearsAnOldHint (Dionysus on 8b259b9): a hint from a slow start
// stayed in server_status after a later start came up without the wait.
func TestAFastStartClearsAnOldHint(t *testing.T) {
	s := &Server{cfg: config.DefaultConfig()}
	t.Cleanup(s.stopTunnel)
	s.noteTunnelHint(cloudflaredDNSHint)
	res := s.launchChild(quickSpec("register-after-url", 30*time.Second))
	if res.child != nil {
		t.Cleanup(func() { discardChild(res.child) })
	}
	if res.url == "" {
		t.Fatalf("no tunnel: err %v", res.err)
	}
	if hint := s.TunnelReport(0).Hint; hint != "" {
		t.Errorf("hint after a start without the wait = %q, want none", hint)
	}
}
