package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mcp_coder/internal/config"
	"mcp_coder/internal/tunnel"
	"mcp_coder/internal/ui"
)

// A tunnel has several independent ways to be broken and, until now, one way to
// find out: point a client at it and see what happens. Every one of those
// failures reaches the caller as the same unhelpful HTTP 530, so the doctor
// exists to name which link in the chain is the broken one.

// checkState is how a single check came out.
type checkState int

const (
	checkPass checkState = iota
	checkWarn
	checkFail
)

type checkResult struct {
	name   string
	state  checkState
	detail string
	fix    string
}

// doctorDeps carries everything the diagnosis reaches outside for, so the whole
// check can be run in a test without a Cloudflare account, DNS or a network.
type doctorDeps struct {
	exe   string
	run   cloudflaredRunner
	cname func(string) (string, error)
	probe func(target, token string) (int, error)
}

const cfArgoSuffix = ".cfargotunnel.com"

func runTunnelDoctor(args []string, out, errOut io.Writer) int {
	if len(args) > 1 {
		printTunnelUsage(errOut)
		return 2
	}

	cfg := loadStoredConfig(errOut)
	if cfg == nil {
		return 1
	}

	hostname := hostnameFromBaseURL(cfg.PublicBaseURL)
	if len(args) == 1 {
		given, err := tunnelHostname(args[0])
		if err != nil {
			ui.New(errOut).Fail("%v", err)
			return 2
		}
		hostname = given
	}

	deps := doctorDeps{
		exe:   tunnel.FindCloudflared(),
		cname: net.LookupCNAME,
		probe: probePublicURL,
	}
	if deps.exe != "" {
		// Discard cloudflared's own chatter: the report below is the output.
		deps.run = cloudflaredCommand(deps.exe, io.Discard)
	}

	return reportDoctor(diagnoseTunnel(cfg, hostname, deps), out)
}

// diagnoseTunnel walks the chain in the order a request travels it: config,
// credentials, the tunnel itself, the DNS record, a live connector, and finally
// the published URL. Checking them in that order means the first failure is
// also the cause, rather than one of its symptoms.
func diagnoseTunnel(cfg *config.Config, hostname string, deps doctorDeps) []checkResult {
	var results []checkResult
	add := func(name string, state checkState, detail, fix string) {
		results = append(results, checkResult{name: name, state: state, detail: detail, fix: fix})
	}

	id := strings.TrimSpace(cfg.Tunnel.Cloudflared)
	setupHint := "run: mcp-coder tunnel setup " + hostname
	if hostname == "" {
		setupHint = "run: mcp-coder tunnel setup <hostname>"
	}

	switch {
	case cfg.Tunnel.Provider != config.TunnelCloudflared:
		add("config", checkFail, fmt.Sprintf("tunnel provider is %q, not cloudflared", cfg.Tunnel.Provider), setupHint)
	case id == "":
		add("config", checkFail, "no named tunnel is set up, so the server would open a quick tunnel with a random URL", setupHint)
	default:
		add("config", checkPass, "provider is cloudflared", "")
	}

	if hostname == "" {
		add("hostname", checkFail, "no public hostname is configured and none was given", "run: mcp-coder tunnel doctor <hostname>")
	} else {
		add("hostname", checkPass, hostname, "")
	}

	if id == "" {
		add("tunnel id", checkFail, "the config names no tunnel", setupHint)
	} else {
		add("tunnel id", checkPass, id, "")
	}

	switch credentials := credentialsPath(cfg); {
	case credentials == "":
		add("credentials", checkFail, "the config names no credentials file", setupHint)
	case !credentialsPresent(credentials):
		add("credentials", checkFail, "missing or empty: "+credentials, setupHint)
	default:
		file, err := os.Open(credentials)
		if err != nil {
			add("credentials", checkFail, "unreadable: "+err.Error(), "check who owns the file and what it is chmodded to")
			break
		}
		_ = file.Close()
		add("credentials", checkPass, credentials, "")
	}

	if deps.exe == "" {
		add("cloudflared", checkFail, "no connector was found on this machine", setupHint)
	} else {
		add("cloudflared", checkPass, deps.exe, "")
	}

	if deps.run != nil && id != "" {
		list, err := deps.run("tunnel", "list", "--output", "json")
		switch found, _ := existingTunnel(list, id); {
		case err != nil:
			add("tunnel exists", checkWarn, "could not ask Cloudflare: "+firstOutputLine(list), "")
		case found == "":
			add("tunnel exists", checkFail, "Cloudflare has no tunnel with id "+id, setupHint)
		default:
			add("tunnel exists", checkPass, "Cloudflare knows "+id, "")
		}
	}

	// The check this whole command was written for. A hostname pointing at a
	// tunnel id that no longer exists is answered by the edge with 1033 inside an
	// HTTP 530, and nothing else in the chain looks wrong when it happens.
	if deps.cname != nil && hostname != "" && id != "" {
		want := id + cfArgoSuffix
		target, err := deps.cname(hostname)
		got := strings.TrimSuffix(strings.TrimSpace(target), ".")
		overwrite := fmt.Sprintf("run: cloudflared tunnel route dns --overwrite-dns %s %s", id, hostname)
		switch {
		case err != nil:
			add("dns", checkFail, hostname+" does not resolve: "+err.Error(), setupHint)
		case strings.EqualFold(got, want):
			add("dns", checkPass, hostname+" -> "+want, "")
		case strings.HasSuffix(strings.ToLower(got), cfArgoSuffix):
			add("dns", checkFail, fmt.Sprintf("%s points at a different tunnel: %s", hostname, got), overwrite)
		default:
			add("dns", checkFail, fmt.Sprintf("%s points at %s, which is not a tunnel", hostname, got), overwrite)
		}
	}

	if deps.run != nil && id != "" {
		info, err := deps.run("tunnel", "info", "--output", "json", id)
		switch count := connectorCount(info); {
		case err != nil:
			add("connector", checkWarn, "could not ask Cloudflare: "+firstOutputLine(info), "")
		case count == 0:
			add("connector", checkFail, "no connector is registered, so the tunnel has nothing behind it", "start the server: mcp-coder serve")
		default:
			add("connector", checkPass, fmt.Sprintf("%d connector(s) registered", count), "")
		}
	}

	if deps.probe != nil && hostname != "" {
		status, err := deps.probe("https://"+hostname+"/healthz", cfg.AuthToken)
		switch {
		case err != nil:
			add("public url", checkFail, "could not reach https://"+hostname+": "+err.Error(), "start the server: mcp-coder serve")
		case status == http.StatusUnauthorized || status == http.StatusForbidden:
			// The tunnel is fine; the request simply was not carrying the token.
			add("public url", checkPass, fmt.Sprintf("the server answered %d, so the tunnel reaches it", status), "")
		case status == 530:
			add("public url", checkFail, "the edge answered 530, so it has no connector for this hostname", "the dns and connector checks above say which half is missing")
		case status >= 500:
			add("public url", checkFail, fmt.Sprintf("the edge answered %d", status), "")
		default:
			add("public url", checkPass, fmt.Sprintf("https://%s answered %d", hostname, status), "")
		}
	}

	return results
}

func reportDoctor(results []checkResult, out io.Writer) int {
	c := ui.New(out)
	failed := 0
	said := map[string]bool{}
	c.Title("MCP_CODER tunnel doctor", "")
	c.Blank()

	width := 0
	for _, result := range results {
		width = max(width, len(result.name))
	}
	for _, result := range results {
		line := fmt.Sprintf("%s  %s", c.Bold(fmt.Sprintf("%-*s", width, result.name)), result.detail)
		switch result.state {
		case checkWarn:
			c.Warn("%s", line)
		case checkFail:
			failed++
			c.Fail("%s", line)
		default:
			c.OK("%s", line)
		}
		// A fix that several checks share is said under the first: the
		// first failure is usually the cause of the rest.
		if result.state == checkFail && result.fix != "" && !said[result.fix] {
			said[result.fix] = true
			// A fix that is something to type reads as one.
			if command, ok := strings.CutPrefix(result.fix, "run: "); ok {
				c.Command("%s", command)
			} else {
				c.Detail("%s", result.fix)
			}
		}
	}
	c.Blank()

	if failed == 0 {
		c.OK("Everything the tunnel needs is in place.")
		c.Blank()
		return 0
	}
	c.Fail("%d check(s) failed. The first failure above is usually the cause of the rest.", failed)
	c.Blank()
	return 1
}

// verifyRoute confirms the record setup just wrote really names this tunnel.
// It is advisory: DNS needs a moment to settle, so a mismatch here is a warning
// against a setup that has already succeeded, not a failure of it.
func verifyRoute(cfg *config.Config, hostname string, out io.Writer) {
	id := strings.TrimSpace(cfg.Tunnel.Cloudflared)
	if id == "" || hostname == "" {
		return
	}

	target, err := net.LookupCNAME(hostname)
	if err != nil {
		return
	}

	want := id + cfArgoSuffix
	if strings.EqualFold(strings.TrimSuffix(strings.TrimSpace(target), "."), want) {
		ui.New(out).OK("Checked %s: it points at this tunnel", hostname)
		return
	}

	c := ui.New(out)
	c.Blank()
	c.Warn("%s still resolves to %s, not %s.",
		hostname, strings.TrimSuffix(strings.TrimSpace(target), "."), want)
	c.Detail("DNS may only need a moment. If it does not settle, run:")
	c.Command("mcp-coder tunnel doctor %s", hostname)
}

func credentialsPath(cfg *config.Config) string {
	name := strings.TrimSpace(cfg.Tunnel.Credentials)
	if name == "" {
		return ""
	}
	return filepath.Join(cfg.ConfigDir, name)
}

// hostnameFromBaseURL recovers the published hostname from the stored URL, and
// refuses the loopback default, which means no tunnel was ever set up.
func hostnameFromBaseURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	host := parsed.Hostname()
	switch strings.ToLower(host) {
	case "", "localhost", "127.0.0.1", "::1":
		return ""
	}
	return host
}

// connectorCount reads how many connectors Cloudflare has for a tunnel. The key
// has been spelled both ways across cloudflared versions, so both are accepted
// rather than reporting a healthy tunnel as dead on a version bump.
func connectorCount(info string) int {
	var parsed struct {
		Connections []json.RawMessage `json:"connections"`
		Conns       []json.RawMessage `json:"conns"`
	}
	if err := json.Unmarshal([]byte(jsonSpan(info, '{', '}')), &parsed); err != nil {
		return 0
	}
	if len(parsed.Connections) > 0 {
		return len(parsed.Connections)
	}
	return len(parsed.Conns)
}

func probePublicURL(target, token string) (int, error) {
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(token) != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}

	client := &http.Client{Timeout: 15 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	return response.StatusCode, nil
}

func firstOutputLine(output string) string {
	trimmed := strings.TrimSpace(output)
	if index := strings.IndexByte(trimmed, '\n'); index >= 0 {
		return strings.TrimSpace(trimmed[:index])
	}
	return trimmed
}
