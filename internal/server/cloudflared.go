package server

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"mcp_coder/internal/tunnel"
)

// namedTunnelTimeout is how long cloudflared gets to register a connection. A
// named tunnel authenticates and then dials the edge, which takes longer than a
// quick tunnel printing a hostname.
const namedTunnelTimeout = 45 * time.Second

// namedTunnelReady is the line cloudflared prints once the edge has accepted a
// connection. There is nothing else to wait for: the hostname was routed to the
// tunnel when it was created, not now.
const namedTunnelReady = "Registered tunnel connection"

// startNamedCloudflared runs a tunnel the Cloudflare account already owns.
//
// The URL survives restarts, so a client can be pointed at it once, which a
// quick tunnel cannot offer. What it costs is a hostname this process cannot
// discover: cloudflared prints the tunnel's UUID and never the route, so the
// public URL has to come from publicUrl.
//
// Nothing is installed. The ingress rule is passed as --url instead of a
// config file so it always matches the port this server actually listens on,
// and the process is a child of this one, so it goes away when the server does.
// A copied folder therefore stays self-contained: no service, no state outside
// the Cloudflare credentials the account holder created.
//
// A wrong configuration fails the same way on every try, so it is final; a
// cloudflared that gives no URL is tried again (TODO #189), its checks and
// banner said on the first try only.
func (s *Server) startNamedCloudflared(name string, try int) tunnelTry {
	tunnelExe := findCloudflaredExecutable()
	if tunnelExe == "" {
		console().Fail("cloudflared is not in tools/ or on PATH")
		return tunnelTry{final: true}
	}

	public := strings.TrimRight(strings.TrimSpace(s.cfg.PublicBaseURL), "/")
	if !isRoutableTunnelURL(public) {
		c := console()
		c.Blank()
		c.Fail("tunnel.cloudflared names %q, but publicUrl is %s", name, s.cfg.PublicBaseURL)
		c.Detail("cloudflared cannot report the hostname routed to a tunnel, so set it here:")
		c.Command("mcp-coder config set publicUrl https://mcp.example.com")
		return tunnelTry{final: true}
	}

	credentials := s.cfg.CredentialsFile()
	if credentials != "" {
		if _, err := os.Stat(credentials); err != nil {
			c := console()
			c.Blank()
			c.Fail("tunnel.credentials points at %s, which cannot be read", credentials)
			c.Detail("create the tunnel again, or reset the setting to use the cloudflared default")
			return tunnelTry{final: true}
		}
	}

	c := console()
	if try == 1 {
		if conflict := configFileWithIngress(cloudflaredConfigCandidates()); conflict != "" {
			c.Blank()
			c.Warn("%s defines ingress rules, which can outrank the port published here", conflict)
			c.Detail("rename that file if the tunnel does not reach this server")
		}
		c.Blank()
		c.Step("Starting cloudflared tunnel")
		c.Detail("%s", tunnelExe)
		c.Detail("tunnel %s on %s", name, public)
	} else {
		c.Step("Tunnel try %d", try)
	}

	res := s.runTunnel(tunnelSpec{
		provider: "cloudflared",
		detail:   "named tunnel " + name,
		timeout:  namedTunnelTimeout,
		build: func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, tunnelExe, namedTunnelArgs(s.cfg.Host, s.cfg.Port, name, credentials)...)
		},
		// The hostname was routed when the tunnel was created, so the only
		// thing to wait for is the edge accepting a connection. That makes the
		// public URL known in advance, and reported the moment it is reachable.
		match: func(line string) string {
			if strings.Contains(line, namedTunnelReady) {
				return public
			}
			return ""
		},
		hint: cloudflaredHint,
	})
	return tryOf(res, namedTunnelTimeout, try)
}

// namedTunnelArgs builds the cloudflared command line.
//
// The origin is passed as --url so it always matches the port this server
// listens on, and credentials are passed explicitly when configured, so the app
// folder carries the tunnel rather than the home folder. Credentials identify
// the tunnel by UUID, so naming it by UUID avoids needing the login
// certificate as well.
func namedTunnelArgs(host string, port int, name, credentials string) []string {
	args := []string{"tunnel", "run", "--url", fmt.Sprintf("http://%s:%d", host, port)}
	if credentials != "" {
		args = append(args, "--credentials-file", credentials)
	}
	return append(args, name)
}

// These two live in internal/tunnel, where the setup command uses them as well,
// so a warning here and a warning there always name the same file.
func cloudflaredConfigCandidates() []string {
	return tunnel.CloudflaredConfigCandidates()
}

func configFileWithIngress(candidates []string) string {
	return tunnel.ConfigFileWithIngress(candidates)
}

// isRoutableTunnelURL reports whether a configured publicUrl can front a tunnel.
//
// The default is the loopback address the server listens on, and announcing
// that as the public URL would be worse than announcing nothing: the startup
// banner would look correct while every client failed to connect.
func isRoutableTunnelURL(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return false
	}

	switch strings.ToLower(parsed.Hostname()) {
	case "", "localhost", "127.0.0.1", "0.0.0.0", "::1":
		return false
	}
	return true
}
