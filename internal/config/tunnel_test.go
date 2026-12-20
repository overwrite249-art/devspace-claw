package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTunnelDefaultsToCloudflared(t *testing.T) {
	clearTunnelEnv(t)
	tunnelConfigDir(t, "")

	cfg := mustLoadConfig(t)
	if cfg.Tunnel.Provider != TunnelCloudflared {
		t.Errorf("provider is %q, want cloudflared", cfg.Tunnel.Provider)
	}
}

func TestTunnelProviderCanBeTurnedOffFromTheEnvironment(t *testing.T) {
	clearTunnelEnv(t)
	tunnelConfigDir(t, "")
	t.Setenv("MCP_CODER_TUNNEL_PROVIDER", " OFF ")

	if cfg := mustLoadConfig(t); cfg.Tunnel.Provider != TunnelOff {
		t.Errorf("provider is %q, want off", cfg.Tunnel.Provider)
	}
}

// Configs written before ngrok and pinggy were dropped still name them. They
// must keep working, which means publishing through cloudflared.
func TestRetiredProvidersFallBackToCloudflared(t *testing.T) {
	for _, old := range []string{"auto", "ngrok", "pinggy", ""} {
		clearTunnelEnv(t)
		tunnelConfigDir(t, `{"tunnel":{"provider":"`+old+`","domain":"x.ngrok-free.app","authtoken":"t"}}`)

		if cfg := mustLoadConfig(t); cfg.Tunnel.Provider != TunnelCloudflared {
			t.Errorf("provider %q became %q, want cloudflared", old, cfg.Tunnel.Provider)
		}
	}
}

func TestNormalizeTunnelDomainReducesALinkToAHost(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"mcp.example.com", "mcp.example.com"},
		{"https://mcp.example.com", "mcp.example.com"},
		{"http://mcp.example.com/", "mcp.example.com"},
		{"  https://MCP.Example.com/  ", "mcp.example.com"},
		{"", ""},
	}

	for _, test := range tests {
		if got := NormalizeTunnelDomain(test.in); got != test.want {
			t.Errorf("%q became %q, want %q", test.in, got, test.want)
		}
	}
}

func TestTunnelProvidersListsEveryChoice(t *testing.T) {
	want := []TunnelProvider{TunnelCloudflared, TunnelOff}
	got := TunnelProviders()

	if len(got) != len(want) {
		t.Fatalf("providers are %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("provider %d is %q, want %q", i, got[i], want[i])
		}
	}
}

func TestTheNamedTunnelComesFromTheEnvironment(t *testing.T) {
	clearTunnelEnv(t)
	tunnelConfigDir(t, "")
	t.Setenv("MCP_CODER_TUNNEL_CLOUDFLARED", "  webcoder  ")

	if cfg := mustLoadConfig(t); cfg.Tunnel.Cloudflared != "webcoder" {
		t.Errorf("named tunnel is %q, want it trimmed", cfg.Tunnel.Cloudflared)
	}
}

func TestTheNamedTunnelComesFromTheFile(t *testing.T) {
	clearTunnelEnv(t)
	tunnelConfigDir(t, `{"tunnel":{"provider":"cloudflared","cloudflared":"webcoder"}}`)

	cfg := mustLoadConfig(t)
	if cfg.Tunnel.Provider != TunnelCloudflared {
		t.Errorf("provider is %q, want cloudflared", cfg.Tunnel.Provider)
	}
	if cfg.Tunnel.Cloudflared != "webcoder" {
		t.Errorf("named tunnel is %q, want webcoder", cfg.Tunnel.Cloudflared)
	}
}

// A fresh config has no tunnel named, which is what keeps the quick tunnel as
// the default behaviour.
func TestAFreshConfigNamesNoTunnel(t *testing.T) {
	clearTunnelEnv(t)
	tunnelConfigDir(t, "")

	if cfg := mustLoadConfig(t); cfg.Tunnel.Cloudflared != "" {
		t.Errorf("a fresh config already names %q", cfg.Tunnel.Cloudflared)
	}
}

func TestTheCredentialsFileComesFromTheEnvironment(t *testing.T) {
	clearTunnelEnv(t)
	tunnelConfigDir(t, "")
	t.Setenv("MCP_CODER_TUNNEL_CREDENTIALS", "  tunnel.json  ")

	if cfg := mustLoadConfig(t); cfg.Tunnel.Credentials != "tunnel.json" {
		t.Errorf("credentials are %q, want them trimmed", cfg.Tunnel.Credentials)
	}
}

func TestTheCredentialsFileComesFromTheFile(t *testing.T) {
	clearTunnelEnv(t)
	tunnelConfigDir(t, `{"tunnel":{"provider":"cloudflared","cloudflared":"79b790a5","credentials":"tunnel.json"}}`)

	if cfg := mustLoadConfig(t); cfg.Tunnel.Credentials != "tunnel.json" {
		t.Errorf("credentials are %q, want tunnel.json", cfg.Tunnel.Credentials)
	}
}

// A copied app folder is the point of a relative path: it has to resolve against
// wherever the folder landed, not the machine it was configured on.
func TestARelativeCredentialsPathSitsBesideTheConfigFile(t *testing.T) {
	clearTunnelEnv(t)
	dir := tunnelConfigDir(t, `{"tunnel":{"credentials":"tunnel.json"}}`)

	want := filepath.Join(dir, "tunnel.json")
	if got := mustLoadConfig(t).CredentialsFile(); got != want {
		t.Errorf("resolved %q, want %q", got, want)
	}
}

func TestAnAbsoluteCredentialsPathIsUsedAsGiven(t *testing.T) {
	clearTunnelEnv(t)
	tunnelConfigDir(t, "")
	absolute := filepath.Join(t.TempDir(), "tunnel.json")
	t.Setenv("MCP_CODER_TUNNEL_CREDENTIALS", absolute)

	if got := mustLoadConfig(t).CredentialsFile(); got != absolute {
		t.Errorf("resolved %q, want %q", got, absolute)
	}
}

func TestNoCredentialsResolveToNothing(t *testing.T) {
	clearTunnelEnv(t)
	tunnelConfigDir(t, "")

	if got := mustLoadConfig(t).CredentialsFile(); got != "" {
		t.Errorf("resolved %q, want nothing", got)
	}
}

// clearTunnelEnv keeps a real environment from leaking into these tests.
func clearTunnelEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"MCP_CODER_TUNNEL_PROVIDER",
		"MCP_CODER_TUNNEL_CLOUDFLARED",
		"MCP_CODER_TUNNEL_CREDENTIALS",
		"MCP_CODER_AUTH_TOKEN",
	} {
		t.Setenv(name, "")
	}
}

// tunnelConfigDir points LoadConfig at a throwaway folder, holding the given
// config file when one is wanted.
func tunnelConfigDir(t *testing.T, contents string) string {
	t.Helper()

	dir := t.TempDir()
	if contents != "" {
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("MCP_CODER_CONFIG_DIR", dir)
	return dir
}
