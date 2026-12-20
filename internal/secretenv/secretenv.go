// Package secretenv keeps the server's own secrets from the programs it
// runs: the bearer token (MCP_CODER_AUTH_TOKEN), the named tunnel's
// credentials file and cloudflared's token. A command, every build script it
// started, and the git and engines the server runs inherited its whole
// environment and could read them (TODO #65, #201).
package secretenv

import (
	"os"
	"runtime"
	"strings"
)

// names are the server's secrets.
var names = []string{"MCP_CODER_AUTH_TOKEN", "MCP_CODER_TUNNEL_CREDENTIALS", "TUNNEL_TOKEN", "MCP_CODER_TELEGRAM_TOKEN", "MCP_CODER_AGENT_API_KEY", "MCP_CODER_AGENT_MCP_TOKEN"}

// caseless is whether environment names ignore case, as on Windows.
var caseless = runtime.GOOS == "windows"

// Env is the server's environment less its secrets: what every program it
// runs for an agent gets.
func Env() []string { return Filter(os.Environ()) }

// Filter drops the secrets from environ. Windows keeps per-drive folders as
// entries named "=C:", which are kept.
func Filter(environ []string) []string {
	out := make([]string, 0, len(environ))
	for _, entry := range environ {
		name := entry
		if i := strings.IndexByte(entry[min(1, len(entry)):], '='); i >= 0 {
			name = entry[:i+min(1, len(entry))]
		}
		if !IsSecret(name) {
			out = append(out, entry)
		}
	}
	return out
}

// Values are the server's secret values set in its environment (the token,
// cloudflared's), for the room's masking (redact.SetValues, TODO #1012); the
// credentials file's path is not one.
func Values() []string {
	var out []string
	for _, name := range names {
		if v := os.Getenv(name); v != "" && name != "MCP_CODER_TUNNEL_CREDENTIALS" {
			out = append(out, v)
		}
	}
	return out
}

// IsSecret reports whether an environment variable is one of the server's
// secrets.
func IsSecret(name string) bool {
	for _, secret := range names {
		if name == secret || (caseless && strings.EqualFold(name, secret)) {
			return true
		}
	}
	return false
}
