package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"mcp_coder/internal/config"
	"mcp_coder/internal/tunnel"
	"mcp_coder/internal/ui"
)

const (
	// cloudflaredStepTimeout bounds one ordinary cloudflared call. These talk to
	// the Cloudflare API and answer in seconds, so a minute and a half is already
	// generous and a hung hour is not useful to anyone.
	cloudflaredStepTimeout = 90 * time.Second
	// cloudflaredLoginTimeout has to cover a person opening a browser, signing in
	// and picking a zone.
	cloudflaredLoginTimeout = 5 * time.Minute
)

// cloudflaredRunner runs one cloudflared command and returns everything it
// printed. It is injected so tests can drive setup without a Cloudflare account
// or a network.
type cloudflaredRunner func(args ...string) (string, error)

// runTunnel handles "mcp-coder tunnel ...".
func runTunnel(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		printTunnelUsage(errOut)
		return 2
	}

	switch args[0] {
	case "setup":
		return runTunnelSetup(args[1:], out, errOut)
	case "doctor", "check":
		return runTunnelDoctor(args[1:], out, errOut)
	case "help", "--help", "-h":
		printTunnelUsage(out)
		return 0
	default:
		ui.New(errOut).Fail("Unknown tunnel command: %s", args[0])
		printTunnelUsage(errOut)
		return 2
	}
}

func printTunnelUsage(out io.Writer) {
	c := ui.New(out)
	c.Section("Usage")
	c.Commands(
		ui.Row{Label: "mcp-coder tunnel setup [--overwrite-dns] <hostname> [name]", Value: "Create or reuse a tunnel"},
		ui.Row{Label: "mcp-coder tunnel doctor [hostname]", Value: "Find what the tunnel lacks"},
	)
	c.Blank()
	c.Para("%s points a hostname on one of your Cloudflare zones at this server and stores what the server needs to run the tunnel itself; all it takes is a domain already on Cloudflare. Running it again is safe: the tunnel is reused, a DNS record naming another tunnel is rewritten, and any other record (a website, mail) is left alone unless you add %s.", c.Bold("setup"), c.Bold("--overwrite-dns"))
	c.Blank()
	c.Para("%s follows a request in: the config, the credentials, the tunnel, its DNS record, a live connector, the public URL. It names the first link that is broken.", c.Bold("doctor"))
	c.Blank()
}

func runTunnelSetup(args []string, out, errOut io.Writer) int {
	overwriteDNS := false
	positional := args[:0:0]
	for _, arg := range args {
		if arg == "--overwrite-dns" {
			overwriteDNS = true
			continue
		}
		positional = append(positional, arg)
	}
	args = positional
	if len(args) == 0 || len(args) > 2 {
		printTunnelUsage(errOut)
		return 2
	}

	hostname, err := tunnelHostname(args[0])
	if err != nil {
		ui.New(errOut).Fail("%v", err)
		return 2
	}
	requested := ""
	if len(args) == 2 {
		requested = strings.TrimSpace(args[1])
	}

	exe, downloaded, err := tunnel.EnsureCloudflared(tunnel.ToolsDir(), nil)
	if err != nil {
		ui.New(errOut).Fail("cloudflared is needed and could not be installed: %v", err)
		return 1
	}
	if downloaded {
		ui.New(out).OK("Downloaded cloudflared to %s", exe)
	} else {
		ui.New(out).OK("Using cloudflared at %s", exe)
	}

	cfg := loadStoredConfig(errOut)
	if cfg == nil {
		return 1
	}
	if err := setupTunnel(cfg, hostname, requested, overwriteDNS, cloudflaredCommand(exe, out), out); err != nil {
		ui.New(errOut).Fail("%v", err)
		return 1
	}
	if err := writeConfigFile(cfg); err != nil {
		ui.New(errOut).Fail("%v", err)
		return 1
	}

	ui.New(out).OK("Saved %s", configFilePath(cfg))
	// Setup used to print its success banner having never checked that the
	// hostname it just wired up resolves to this tunnel, so the first sign of
	// trouble was a 530 from a client much later.
	verifyRoute(cfg, hostname, out)
	printTunnelNextSteps(hostname, out)
	return 0
}

// setupTunnel brings Cloudflare and the stored config into the state the server
// needs, and is written to be run twice: every step either finds its work
// already done or does it.
func setupTunnel(cfg *config.Config, hostname, requestedName string, overwriteDNS bool, run cloudflaredRunner, out io.Writer) error {
	warnAboutIngressConfig(out)

	// cloudflared writes the credentials file itself and will not create the
	// folder it was pointed at. When that folder is missing it reports "the
	// system cannot find the path specified" and then deletes the tunnel it had
	// just created, because a tunnel that cannot persist its credentials cannot
	// be run. The result is a hostname and a config with no tunnel behind them.
	// Make the folder before anything is asked to write into it.
	if err := os.MkdirAll(cfg.ConfigDir, 0o700); err != nil {
		return fmt.Errorf("create config folder %s: %w", cfg.ConfigDir, err)
	}

	name := requestedName
	if name == "" {
		name = strings.TrimSpace(cfg.Tunnel.Cloudflared)
	}
	if name == "" {
		name = tunnelNameFor(hostname)
	}

	list, err := listTunnels(run, out)
	if err != nil {
		return err
	}

	id, resolved := existingTunnel(list, name)
	if resolved != "" {
		name = resolved
	}
	credentials := filepath.Join(cfg.ConfigDir, credentialsFileName(name))

	if id == "" {
		// cloudflared writes credentials read-only and refuses to overwrite them,
		// so a file left by a tunnel of the same name would fail the create.
		clearStaleCredentials(credentials)

		created, err := run("tunnel", "create", "--credentials-file", credentials, name)
		if err != nil {
			return fmt.Errorf("cloudflared could not create the tunnel %s: %w\n%s", name, err, strings.TrimSpace(created))
		}
		if id = tunnelIDFromCreate(created); id == "" {
			return fmt.Errorf("cloudflared created %s but did not report its id\n%s", name, strings.TrimSpace(created))
		}
		ui.New(out).OK("Created tunnel %s", name)
	} else {
		ui.New(out).OK("Reusing tunnel %s", name)
		// A tunnel's secret cannot be read back out of Cloudflare, but cloudflared
		// will write a fresh credentials file for a tunnel that already exists,
		// which is what makes this safe to run on a second machine.
		if !credentialsPresent(credentials) {
			if token, err := run("tunnel", "token", "--cred-file", credentials, name); err != nil {
				return fmt.Errorf("cloudflared could not write credentials for %s: %w\n%s", name, err, strings.TrimSpace(token))
			}
			ui.New(out).OK("Wrote credentials to %s", credentials)
		}
	}
	if !credentialsPresent(credentials) {
		return fmt.Errorf("cloudflared did not write %s", credentials)
	}

	if err := routeHostname(run, name, id, hostname, overwriteDNS, out); err != nil {
		return err
	}

	cfg.Tunnel.Provider = config.TunnelCloudflared
	// The id rather than the name, because credentials identify a tunnel by id and
	// running it that way needs no login certificate on the machine.
	cfg.Tunnel.Cloudflared = id
	cfg.Tunnel.Credentials = credentialsFileName(name)
	cfg.PublicBaseURL = "https://" + hostname

	if strings.TrimSpace(cfg.AuthToken) == "" {
		token, err := newAuthToken()
		if err != nil {
			return err
		}
		cfg.AuthToken = token
		ui.New(out).OK("Generated a bearer token, because a tunnel puts this server on the internet")
	}
	return nil
}

// listTunnels asks Cloudflare what already exists, logging in first when this
// machine has never been authorised.
func listTunnels(run cloudflaredRunner, out io.Writer) (string, error) {
	list, err := run("tunnel", "list", "--output", "json")
	if err == nil {
		return list, nil
	}
	if !needsLogin(list) {
		return "", fmt.Errorf("cloudflared could not list your tunnels: %w\n%s", err, strings.TrimSpace(list))
	}

	c := ui.New(out)
	c.Blank()
	c.Step("Cloudflare has to authorise this machine once.")
	c.Detail("A browser will open: sign in and pick the zone that holds your hostname.")
	if login, err := run("tunnel", "login"); err != nil {
		return "", fmt.Errorf("cloudflared login failed: %w\n%s", err, strings.TrimSpace(login))
	}

	list, err = run("tunnel", "list", "--output", "json")
	if err != nil {
		return "", fmt.Errorf("cloudflared could not list your tunnels: %w\n%s", err, strings.TrimSpace(list))
	}
	return list, nil
}

// lookupCNAME reads where a hostname's record points. It is a variable so
// tests answer without DNS.
var lookupCNAME = net.LookupCNAME

// routeHostname points the hostname at the tunnel (id is its id) and never
// replaces a record it has not checked.
//
// A record already on the hostname is looked up first. One naming this tunnel
// is left alone. One naming another tunnel (cfargotunnel.com) is rewritten: a
// tunnel record left by a deleted tunnel is answered by Cloudflare with error
// 1033 inside an HTTP 530, the failure setup is there to prevent. Anything else
// (a website, mail, a record that does not resolve) is the user's and is only
// replaced when they asked for it with --overwrite-dns: cloudflared's own
// --overwrite-dns replaces any A, AAAA or CNAME record without a word.
func routeHostname(run cloudflaredRunner, name, id, hostname string, overwriteDNS bool, out io.Writer) error {
	routed, err := run("tunnel", "route", "dns", name, hostname)
	if err == nil {
		ui.New(out).OK("Pointed %s at the tunnel", hostname)
		return nil
	}
	if routesToThisTunnel(routed) {
		ui.New(out).OK("%s already points at this tunnel", hostname)
		return nil
	}
	if !routeAlreadyThere(routed) {
		return fmt.Errorf("cloudflared could not point %s at the tunnel: %w\n%s", hostname, err, strings.TrimSpace(routed))
	}

	// A record proxied by Cloudflare (orange cloud, which is what cloudflared
	// creates) is flattened at the edge: resolvers see Cloudflare's addresses,
	// and LookupCNAME answers with the hostname itself. Its target cannot be
	// seen from here, so only a DNS-only record is told apart by its target.
	target, lookupErr := lookupCNAME(hostname)
	got := strings.TrimSuffix(strings.TrimSpace(target), ".")
	hidden := lookupErr != nil || strings.EqualFold(got, hostname)
	switch {
	case lookupErr == nil && strings.EqualFold(got, id+cfArgoSuffix):
		ui.New(out).OK("%s already points at this tunnel", hostname)
		return nil
	case lookupErr == nil && strings.HasSuffix(strings.ToLower(got), cfArgoSuffix):
		// Another tunnel's record: stale, or a tunnel this hostname is moving from.
	case overwriteDNS:
		// The user said to replace whatever is there.
	case hidden:
		return fmt.Errorf("%s already has a DNS record whose target cannot be seen from here (Cloudflare proxies it, or it does not resolve), so setup left it alone. "+
			"It may be an old tunnel's record, the usual case after recreating a tunnel; then run: mcp-coder tunnel setup --overwrite-dns %s. "+
			"If it is a website or mail, pick another hostname", hostname, hostname)
	default:
		return fmt.Errorf("%s already points at %s, which is not a tunnel, so setup left it alone: it may be a website or mail. "+
			"If it should point at this server instead, run: mcp-coder tunnel setup --overwrite-dns %s", hostname, got, hostname)
	}

	rewritten, err := run("tunnel", "route", "dns", "--overwrite-dns", name, hostname)
	if err != nil {
		return fmt.Errorf("%s already has a DNS record and it could not be pointed at this tunnel: %w\n%s", hostname, err, strings.TrimSpace(rewritten))
	}
	if !hidden {
		ui.New(out).OK("Pointed %s at this tunnel (it pointed at %s)", hostname, got)
	} else {
		ui.New(out).OK("Pointed %s at this tunnel, replacing the record that was there", hostname)
	}
	return nil
}

// warnAboutIngressConfig names the file that would otherwise decide the route
// silently. cloudflared loads it whether or not this server passes --url, and
// depending on the version it either refuses the flag or quietly prefers the
// file, which is the one thing that breaks the server running its own tunnel.
func warnAboutIngressConfig(out io.Writer) {
	conflict := tunnel.ConfigFileWithIngress(tunnel.CloudflaredConfigCandidates())
	if conflict == "" {
		return
	}
	c := ui.New(out)
	c.Blank()
	c.Warn("%s defines ingress rules.", conflict)
	c.Detail("cloudflared loads that file too, and it can outrank the port this server publishes.")
	c.Detail("Rename it if the tunnel does not reach this server.")
}

// tunnelHostname accepts what a person is likely to paste and returns a bare
// hostname.
func tunnelHostname(raw string) (string, error) {
	host := config.NormalizeTunnelDomain(raw)
	switch {
	case host == "":
		return "", errors.New("give the hostname you want to use, such as mcp.example.com")
	case strings.ContainsAny(host, "/ \t"):
		return "", fmt.Errorf("%q is more than a hostname; give just the host, such as mcp.example.com", raw)
	case !strings.Contains(host, "."):
		return "", fmt.Errorf("%q has no domain; give a hostname on a zone Cloudflare serves for you", raw)
	}
	return host, nil
}

// tunnelNameFor derives a tunnel name from a hostname, so a second setup for the
// same hostname finds the tunnel the first one made. It doubles as the sanitiser
// for file names, since both have to survive being written down.
func tunnelNameFor(hostname string) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			return r
		}
		return '-'
	}, strings.ToLower(strings.TrimSpace(hostname)))

	if name = strings.Trim(name, "-"); name == "" {
		return "mcp-coder"
	}
	return name
}

func credentialsFileName(name string) string {
	return "cloudflared-" + tunnelNameFor(name) + ".json"
}

// existingTunnel finds a tunnel by name or by id and returns both, so a config
// that stores the id still recognises the tunnel it named on the first run.
func existingTunnel(list, wanted string) (string, string) {
	var entries []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(jsonSpan(list, '[', ']')), &entries); err != nil {
		return "", ""
	}
	for _, entry := range entries {
		if entry.ID == wanted || strings.EqualFold(entry.Name, wanted) {
			return entry.ID, entry.Name
		}
	}
	return "", ""
}

var (
	// tunnelIDPattern matches the id in "Created tunnel x with id <uuid>".
	tunnelIDPattern = regexp.MustCompile(`(?i)\bid\b\D{0,4}([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`)
	// anyUUIDPattern is the fallback for a version that words the line differently.
	anyUUIDPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
)

// tunnelIDFromCreate reads the new tunnel's id out of whatever cloudflared
// printed, because the id is what the server needs and the text is not a
// contract.
func tunnelIDFromCreate(output string) string {
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(jsonSpan(output, '{', '}')), &created); err == nil && created.ID != "" {
		return created.ID
	}
	if match := tunnelIDPattern.FindStringSubmatch(output); len(match) == 2 {
		return match[1]
	}
	return anyUUIDPattern.FindString(output)
}

// jsonSpan cuts the JSON out of output that may also carry log lines, since
// cloudflared logs and prints to the same place.
func jsonSpan(output string, open, close byte) string {
	start := strings.IndexByte(output, open)
	end := strings.LastIndexByte(output, close)
	if start < 0 || end <= start {
		return ""
	}
	return output[start : end+1]
}

// needsLogin reports whether cloudflared failed for want of the certificate that
// "tunnel login" writes, rather than for a reason worth reporting.
func needsLogin(output string) bool {
	lowered := strings.ToLower(output)
	for _, marker := range []string{
		"cert.pem",
		"origin certificate",
		"cloudflared login",
		"cloudflared tunnel login",
	} {
		if strings.Contains(lowered, marker) {
			return true
		}
	}
	return false
}

// routeAlreadyThere reports whether the DNS record setup wanted is already in
// place, which is success on a second run and not a failure.
func routeAlreadyThere(output string) bool {
	return strings.Contains(strings.ToLower(output), "already exists")
}

// routesToThisTunnel reports cloudflared saying the hostname already routes to
// the tunnel it was given ("… is already configured to route to your tunnel"),
// which is success whatever its exit status.
func routesToThisTunnel(output string) bool {
	lowered := strings.ToLower(output)
	return strings.Contains(lowered, "already configured to route to your tunnel") ||
		strings.Contains(lowered, "already configured to point to")
}

func credentialsPresent(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Size() > 0
}

// clearStaleCredentials removes a credentials file left behind by an earlier
// tunnel of the same name. cloudflared writes these read-only (0444) and will
// not overwrite one, so recreating a deleted tunnel would otherwise fail on a
// file cloudflared itself wrote. Failure here is deliberately ignored: if the
// file cannot be removed, the create that follows reports it in cloudflared's
// own words rather than in a guess made here.
func clearStaleCredentials(path string) {
	if _, err := os.Stat(path); err != nil {
		return
	}
	_ = os.Chmod(path, 0o600)
	_ = os.Remove(path)
}

// cloudflaredCommand runs the real thing. Output is collected so a failure can
// be quoted, and login also streams, because it prints a URL that has to be
// visible while it waits.
func cloudflaredCommand(exe string, out io.Writer) cloudflaredRunner {
	return func(args ...string) (string, error) {
		interactive := len(args) > 1 && args[1] == "login"
		timeout := cloudflaredStepTimeout
		if interactive {
			timeout = cloudflaredLoginTimeout
		}

		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()

		var collected bytes.Buffer
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Stdout = &collected
		cmd.Stderr = &collected
		if interactive {
			cmd.Stdout = io.MultiWriter(&collected, out)
			cmd.Stderr = io.MultiWriter(&collected, out)
			cmd.Stdin = os.Stdin
		}

		err := cmd.Run()
		return collected.String(), err
	}
}

func printTunnelNextSteps(hostname string, out io.Writer) {
	c := ui.New(out)
	c.Section("Next")
	c.Para("The server starts and stops the tunnel with itself: there is nothing else to install.")
	c.Blank()
	c.Commands(
		ui.Row{Label: "mcp-coder serve", Value: "Start the server and the tunnel"},
		ui.Row{Label: "mcp-coder config token", Value: "Print the bearer token clients send"},
	)
	c.Blank()
	c.Para("Point your client at %s", c.Bold("https://"+hostname+"/mcp"))
	c.Blank()
}
