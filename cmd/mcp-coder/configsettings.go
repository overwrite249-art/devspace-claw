package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"mcp_coder/internal/config"
	"mcp_coder/internal/shells"
	"mcp_coder/internal/ui"
)

// setting describes one configurable field: how to render it, how to parse a
// new value for it, and which values a caller may pick from. The desktop
// configurator kept this knowledge inside widget callbacks, which is why a
// headless machine could not reach half of it.
type setting struct {
	key     string
	help    string
	env     string
	secret  bool
	show    func(*config.Config) string
	parse   func(*config.Config, string) error
	choices func(*config.Config) []string
	reset   func(*config.Config)
	// live is a setting a running server reads again from config.json
	// (watchConfig); the rest take effect at its next start.
	live bool
	// generate makes a value, for "new" at the prompt: a token made there
	// is not typed, so it never shows on the screen.
	generate func() (string, error)
}

// listed is how a setting reads where settings are listed: one word for no
// value, which was "(none)", "(not set)" or nothing, by setting.
func (s setting) listed(cfg *config.Config) string {
	if value := s.display(cfg); value != "" && value != "(none)" {
		return value
	}
	return "(not set)"
}

// settings lists every field the config command can read and write, in the
// order the interactive prompt presents them.
// display renders a value for the terminal. A secret is reported as set or not
// set rather than printed, because this output ends up in screenshots and pasted
// terminal sessions.
func (s setting) display(cfg *config.Config) string {
	value := s.show(cfg)
	switch {
	case !s.secret:
		return value
	case value == "":
		return "(none)"
	default:
		return "set (hidden)"
	}
}

func settings() []setting {
	return append([]setting{
		rootsSetting(),
		hostSetting(),
		portSetting(),
		publicURLSetting(),
		tunnelProviderSetting(),
		tunnelCloudflaredSetting(),
		tunnelCredentialsSetting(),
		authTokenSetting(),
		shellSetting(),
		toolModeSetting(),
		resultsSetting(),
		boolSetting("skills", "List the .skills folder of a workspace root when the workspace is opened", "MCP_CODER_SKILLS",
			func(c *config.Config) *bool { return &c.SkillsEnabled }),
		logLevelSetting(),
		logFormatSetting(),
		boolSetting("log.requests", "Log one line per HTTP request", "MCP_CODER_LOG_REQUESTS",
			func(c *config.Config) *bool { return &c.Logging.Requests }),
		boolSetting("log.toolCalls", "Log each tool call", "MCP_CODER_LOG_TOOL_CALLS",
			func(c *config.Config) *bool { return &c.Logging.ToolCalls }),
		boolSetting("log.shellCommands", "Log the command line the bash tool runs", "MCP_CODER_LOG_SHELL_COMMANDS",
			func(c *config.Config) *bool { return &c.Logging.ShellCommands }),
		boolSetting("log.trustProxy", "Trust X-Forwarded-For from a reverse proxy", "MCP_CODER_TRUST_PROXY",
			func(c *config.Config) *bool { return &c.Logging.TrustProxy }),
		pathSetting("stateDir", "Where the chat log and other state are kept", "MCP_CODER_STATE_DIR",
			func(c *config.Config) *string { return &c.StateDir }),
		chatLANSetting(),
		chatLANPortSetting(),
		chatLANTLSSetting(),
	}, bridgeSettings()...)
}

// chatLANSetting is chat.lan (TODO #1001): on serves the chat page on this
// machine's private addresses while every connected network is Private and a
// chat password is set; off (the default) keeps it at this machine.
func chatLANSetting() setting {
	return setting{
		key:  "chat.lan",
		help: "on (the chat page on the local network: the private addresses only, while Windows rates every network Private, with the chat password) or off (this machine only)",
		show: func(c *config.Config) string {
			if c.ChatLAN == "on" {
				return "on"
			}
			return "off"
		},
		parse: func(c *config.Config, value string) error {
			switch v := strings.ToLower(strings.TrimSpace(value)); v {
			case "on", "off":
				c.ChatLAN = v
				return nil
			}
			return fmt.Errorf("want on or off, got %q", value)
		},
		reset: func(c *config.Config) { c.ChatLAN = "" },
		live:  true,
	}
}

// chatLANPortSetting is chat.lanPort: the LAN listener's port, by default
// the server's port + 1.
func chatLANPortSetting() setting {
	return setting{
		key:  "chat.lanPort",
		help: "the LAN chat's port (1-65535; by default the server's port + 1)",
		show: func(c *config.Config) string {
			if c.ChatLANPort > 0 {
				return strconv.Itoa(c.ChatLANPort)
			}
			return strconv.Itoa(c.Port+1) + " (the server's + 1)"
		},
		parse: func(c *config.Config, value string) error {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || n < 1 || n > 65535 {
				return fmt.Errorf("want a port from 1 to 65535, got %q", value)
			}
			if n == c.Port {
				return fmt.Errorf("%d is the server's own port (the tools'): pick another", n)
			}
			c.ChatLANPort = n
			return nil
		},
		reset: func(c *config.Config) { c.ChatLANPort = 0 },
		live:  true,
	}
}

// chatLANTLSSetting is chat.lanTLS: on (the default) serves HTTPS with a
// self-signed certificate; off serves plain HTTP, opened only with a TOTP
// code on (Iris #31826).
func chatLANTLSSetting() setting {
	return setting{
		key:  "chat.lanTLS",
		help: "on (HTTPS with a self-signed certificate; compare its fingerprint on the phone once) or off (plain HTTP: opens only with a TOTP code on, the cookie is readable on the network)",
		show: func(c *config.Config) string {
			if c.ChatLANTLS == "off" {
				return "off"
			}
			return "on"
		},
		parse: func(c *config.Config, value string) error {
			switch v := strings.ToLower(strings.TrimSpace(value)); v {
			case "on", "off":
				c.ChatLANTLS = v
				return nil
			}
			return fmt.Errorf("want on or off, got %q", value)
		},
		reset: func(c *config.Config) { c.ChatLANTLS = "" },
		live:  true,
	}
}

// findSetting looks a key up the way people type it, so "Port" and "port" are
// the same setting.
func findSetting(key string) (setting, bool) {
	want := strings.ToLower(strings.TrimSpace(key))
	for _, s := range settings() {
		if strings.ToLower(s.key) == want {
			return s, true
		}
	}
	return setting{}, false
}

func settingKeys() []string {
	all := settings()
	keys := make([]string, 0, len(all))
	for _, s := range all {
		keys = append(keys, s.key)
	}
	return keys
}

func rootsSetting() setting {
	return setting{
		key:  "roots",
		help: "Folders the tools may read and write, separated by commas",
		env:  "MCP_CODER_ALLOWED_ROOTS",
		show: func(c *config.Config) string { return joinValues(c.AllowedRoots) },
		parse: func(c *config.Config, value string) error {
			roots, err := parseRoots(value)
			if err != nil {
				return err
			}
			c.AllowedRoots = roots
			return nil
		},
		reset: func(c *config.Config) { c.AllowedRoots = []string{} },
		live:  true,
	}
}

// parseRoots stores what the server already expects: absolute paths with
// forward slashes. A folder that is not there is refused here, because the
// alternative is a server that starts and then rejects every path.
func parseRoots(value string) ([]string, error) {
	entries := splitAndTrim(value, ",")
	if len(entries) == 0 {
		return nil, errors.New("name at least one folder")
	}
	roots := make([]string, 0, len(entries))
	for _, entry := range entries {
		abs, err := filepath.Abs(entry)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", entry, err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("cannot find %s", abs)
			}
			return nil, fmt.Errorf("cannot read %s: %w", abs, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s is a file, not a folder", abs)
		}
		roots = append(roots, filepath.ToSlash(abs))
	}
	return roots, nil
}

func hostSetting() setting {
	return setting{
		key:  "host",
		help: "Address to listen on; 127.0.0.1 keeps the server off the network",
		env:  "MCP_CODER_HOST",
		show: func(c *config.Config) string { return c.Host },
		parse: func(c *config.Config, value string) error {
			value = strings.TrimSpace(value)
			if value == "" {
				return errors.New("name an address")
			}
			c.Host = value
			return nil
		},
	}
}

func portSetting() setting {
	return setting{
		key:  "port",
		help: "TCP port to listen on",
		env:  "MCP_CODER_PORT",
		show: func(c *config.Config) string { return strconv.Itoa(c.Port) },
		parse: func(c *config.Config, value string) error {
			value = strings.TrimSpace(value)
			port, err := strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("want a number, got %q", value)
			}
			if port < 1 || port > 65535 {
				return fmt.Errorf("want a port between 1 and 65535, got %d", port)
			}
			c.Port = port
			return nil
		},
	}
}

func publicURLSetting() setting {
	return setting{
		key:  "publicUrl",
		help: "Base URL clients use to reach this server",
		env:  "MCP_CODER_PUBLIC_BASE_URL",
		show: func(c *config.Config) string { return c.PublicBaseURL },
		parse: func(c *config.Config, value string) error {
			value = strings.TrimSpace(value)
			if !strings.HasPrefix(value, "http://") && !strings.HasPrefix(value, "https://") {
				return fmt.Errorf("want a URL starting with http:// or https://, got %q", value)
			}
			c.PublicBaseURL = strings.TrimRight(value, "/")
			return nil
		},
	}
}

func tunnelProviderSetting() setting {
	providers := config.TunnelProviders()
	allowed := make([]string, 0, len(providers))
	for _, provider := range providers {
		allowed = append(allowed, string(provider))
	}

	return choiceSetting("tunnel.provider", "Tunnel provider: cloudflared (a named tunnel keeps the URL) or off", "MCP_CODER_TUNNEL_PROVIDER",
		allowed,
		func(c *config.Config) string { return string(c.Tunnel.Provider) },
		func(c *config.Config, value string) { c.Tunnel.Provider = config.TunnelProvider(value) })
}

// tunnelCloudflaredSetting names a tunnel made with "cloudflared tunnel create".
//
// The hostname routed to it is not asked for here. cloudflared never reports
// one, so publicUrl supplies it and the tunnel refuses to start without it,
// which keeps the public URL in a single place.
func tunnelCloudflaredSetting() setting {
	return setting{
		key:  "tunnel.cloudflared",
		help: "Named Cloudflare tunnel to run, with publicUrl set to its hostname; blank means a new URL each run",
		env:  "MCP_CODER_TUNNEL_CLOUDFLARED",
		show: func(c *config.Config) string { return c.Tunnel.Cloudflared },
		parse: func(c *config.Config, value string) error {
			name := strings.TrimSpace(value)
			if name == "" {
				return errors.New("name the tunnel, or reset it to go back to a quick tunnel")
			}
			if strings.ContainsAny(name, "/ ") {
				return fmt.Errorf("want a tunnel name or UUID, got %q", value)
			}
			c.Tunnel.Cloudflared = name
			return nil
		},
		reset: func(c *config.Config) { c.Tunnel.Cloudflared = "" },
	}
}

// tunnelCredentialsSetting keeps a named tunnel's credentials with the app.
//
// cloudflared stores them under the home folder, which is not copied with the
// app folder, so a machine that has never logged in cannot run the tunnel. A
// relative path is resolved against the config folder, which is what makes a
// copied folder self-contained.
func tunnelCredentialsSetting() setting {
	return setting{
		key:  "tunnel.credentials",
		help: "Cloudflare tunnel credentials file; a relative path sits beside config.json",
		env:  "MCP_CODER_TUNNEL_CREDENTIALS",
		show: func(c *config.Config) string { return c.Tunnel.Credentials },
		parse: func(c *config.Config, value string) error {
			path := strings.TrimSpace(value)
			if path == "" {
				return errors.New("give the path to the credentials file, or reset it to use the cloudflared default")
			}
			c.Tunnel.Credentials = path
			return nil
		},
		reset: func(c *config.Config) { c.Tunnel.Credentials = "" },
	}
}

// minAuthTokenLength is the shortest token accepted. A public URL is scanned
// within minutes of being routed, so a memorable token is a weak lock on a
// remote shell; 16 characters is the point where guessing stops being the
// cheapest way in.
const minAuthTokenLength = 16

// authTokenSetting protects every endpoint but the health check with a bearer
// token. It is stored in the config file, which is created private, and never
// printed back.
func authTokenSetting() setting {
	return setting{
		key:      "authToken",
		generate: newAuthToken,
		help:     "Bearer token clients send on every request; mcp-coder config token new makes one",
		env:      "MCP_CODER_AUTH_TOKEN",
		secret:   true,
		show:     func(c *config.Config) string { return c.AuthToken },
		parse: func(c *config.Config, value string) error {
			token := strings.TrimSpace(value)
			if token == "" {
				return errors.New("paste a token, or reset it to serve without authentication")
			}
			if strings.ContainsAny(token, " \t\r\n") {
				return errors.New("a bearer token cannot contain whitespace")
			}
			if len(token) < minAuthTokenLength {
				return fmt.Errorf("want at least %d characters, got %d; mcp-coder config token new makes one", minAuthTokenLength, len(token))
			}
			c.AuthToken = token
			return nil
		},
		reset: func(c *config.Config) { c.AuthToken = "" },
	}
}

// shellSetting reuses the detection the bash tool uses, so an unusable choice
// is refused here with the same explanation doctor would print later.
func shellSetting() setting {
	return setting{
		key:     "shell",
		help:    "Shell the bash tool runs commands with; auto picks the first one detected",
		env:     "MCP_CODER_SHELL",
		show:    func(c *config.Config) string { return c.Shell },
		choices: func(c *config.Config) []string { return shells.Options(c.Shell) },
		parse: func(c *config.Config, value string) error {
			value = strings.TrimSpace(value)
			if value == "" {
				return errors.New("name a shell, or auto to pick the first one detected")
			}
			if _, err := shells.Resolve(value); err != nil {
				return err
			}
			c.Shell = value
			return nil
		},
	}
}

func toolModeSetting() setting {
	return choiceSetting("toolMode", "full exposes every tool, minimal exposes the core file tools", "MCP_CODER_TOOL_MODE",
		[]string{string(config.ToolModeFull), string(config.ToolModeMinimal)},
		func(c *config.Config) string { return string(c.ToolMode) },
		func(c *config.Config, value string) { c.ToolMode = config.ToolMode(value) })
}

func resultsSetting() setting {
	modes := make([]string, 0, 3)
	for _, m := range config.ResultModes() {
		modes = append(modes, string(m))
	}
	s := choiceSetting("results",
		"How tool results reach the client: merged (text in the structured content too, for clients that show only one half), split (text and metadata apart, for clients that show both), text (no structured content)",
		"MCP_CODER_RESULTS", modes,
		func(c *config.Config) string { return string(config.NormalizeResultMode(c.Results)) },
		func(c *config.Config, value string) { c.Results = config.ResultMode(value) })
	s.live = true
	return s
}

// whenItApplies says when a saved change takes effect: a running server reads
// the roots and the results shape again within seconds, and the rest when it
// starts.
func whenItApplies(c *ui.Printer, live bool) {
	if live {
		c.Detail("A running server takes it within a few seconds.")
		return
	}
	c.Detail("Start the server, or restart a running one, to apply it:")
	c.Command("mcp-coder serve")
}

func logLevelSetting() setting {
	return choiceSetting("log.level", "How much the server writes to its log", "MCP_CODER_LOG_LEVEL",
		[]string{
			string(config.LogSilent),
			string(config.LogError),
			string(config.LogWarn),
			string(config.LogInfo),
			string(config.LogDebug),
		},
		func(c *config.Config) string { return string(c.Logging.Level) },
		func(c *config.Config, value string) { c.Logging.Level = config.LogLevel(value) })
}

func logFormatSetting() setting {
	return choiceSetting("log.format", "text is for people, json is for log collectors", "MCP_CODER_LOG_FORMAT",
		[]string{string(config.LogText), string(config.LogJSON)},
		func(c *config.Config) string { return string(c.Logging.Format) },
		func(c *config.Config, value string) { c.Logging.Format = config.LogFormat(value) })
}

func choiceSetting(key, help, env string, allowed []string, show func(*config.Config) string, apply func(*config.Config, string)) setting {
	return setting{
		key:     key,
		help:    help,
		env:     env,
		show:    show,
		choices: func(*config.Config) []string { return allowed },
		parse: func(c *config.Config, value string) error {
			picked, err := parseChoice(value, allowed)
			if err != nil {
				return err
			}
			apply(c, picked)
			return nil
		},
	}
}

func boolSetting(key, help, env string, field func(*config.Config) *bool) setting {
	return setting{
		key:     key,
		help:    help,
		env:     env,
		show:    func(c *config.Config) string { return strconv.FormatBool(*field(c)) },
		choices: func(*config.Config) []string { return []string{"true", "false"} },
		parse: func(c *config.Config, value string) error {
			parsed, err := parseBool(value)
			if err != nil {
				return err
			}
			*field(c) = parsed
			return nil
		},
	}
}

func pathSetting(key, help, env string, field func(*config.Config) *string) setting {
	return setting{
		key:  key,
		help: help,
		env:  env,
		show: func(c *config.Config) string { return *field(c) },
		parse: func(c *config.Config, value string) error {
			value = strings.TrimSpace(value)
			if value == "" {
				return errors.New("name a folder")
			}
			abs, err := filepath.Abs(value)
			if err != nil {
				return fmt.Errorf("%s: %w", value, err)
			}
			*field(c) = abs
			return nil
		},
	}
}

// parseBool accepts what people actually type at a prompt, not only the two
// words Go's parser knows.
func parseBool(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "t", "y", "on", "true", "yes":
		return true, nil
	case "0", "f", "n", "off", "false", "no":
		return false, nil
	}
	return false, fmt.Errorf("want true or false, got %q", strings.TrimSpace(value))
}

func parseChoice(value string, allowed []string) (string, error) {
	want := strings.ToLower(strings.TrimSpace(value))
	for _, candidate := range allowed {
		if strings.ToLower(candidate) == want {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("want one of %s, got %q", strings.Join(allowed, ", "), strings.TrimSpace(value))
}

func joinValues(values []string) string {
	if len(values) == 0 {
		return "(none)"
	}
	return strings.Join(values, ", ")
}
