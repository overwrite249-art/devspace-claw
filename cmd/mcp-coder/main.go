package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"mcp_coder/internal/config"
	"mcp_coder/internal/server"
	"mcp_coder/internal/shells"
	"mcp_coder/internal/tools"
	"mcp_coder/internal/ui"
	"mcp_coder/internal/version"
)

func main() {
	// Parse CLI arguments
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "serve", "start":
			if !serveArgs(os.Args[2:], os.Stderr) {
				os.Exit(2)
			}
			runServer()
		case "doctor":
			// A script can tell a machine that needs attention from one
			// that is ready.
			if runDoctor() > 0 {
				os.Exit(1)
			}
		case "config":
			os.Exit(runConfig(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
		case "tunnel":
			os.Exit(runTunnel(os.Args[2:], os.Stdout, os.Stderr))
		case "chat":
			os.Exit(runChat(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
		case "roots":
			os.Exit(runRoots(os.Args[2:], os.Stdout, os.Stderr))
		case tools.CopyTreeSubcommand:
			// Hidden: the worktree tool's copy of a seed's target (TODO #172).
			os.Exit(tools.CopyTreeMain(os.Args[2:], os.Stdout))
		case "version", "--version", "-v":
			fmt.Println(version.String())
		case "help", "--help", "-h":
			printHelp()
		default:
			c := ui.New(os.Stderr)
			c.Blank()
			c.Fail("Unknown command: %s", os.Args[1])
			c.Detail("The commands are listed by:")
			c.Command("mcp-coder help")
			c.Blank()
			os.Exit(2)
		}
		return
	}

	// Default: run the server, or say how to configure it first.
	runServer()
}

// loadConfigOrExit loads the configuration, or says why it cannot be used and
// exits. Starting on the defaults instead would serve with no token and the
// default public tunnel, the opposite of what a hand-edited file asked for.
func loadConfigOrExit(out io.Writer) *config.Config {
	cfg, err := config.LoadConfig()
	if err != nil {
		ui.New(out).Blank()
		reportConfigUnusable(err, out)
		ui.New(out).Blank()
		os.Exit(1)
	}
	return cfg
}

// reportNotConfigured explains the one thing that stops the server from
// starting, and how to fix it, then exits.
func reportNotConfigured() {
	reportNotConfiguredTo(os.Stderr)
	os.Exit(1)
}

func reportNotConfiguredTo(out io.Writer) {
	c := ui.New(out)
	c.Blank()
	c.Fail("MCP_CODER is not configured: no folders are allowed yet.")
	c.Detail("Allow a project's folder:")
	c.Command("mcp-coder roots add <folder>")
	c.Detail("or go through every setting:")
	c.Command("mcp-coder config")
	c.Blank()
}

// serveArgs refuses what serve does not take, which is anything: serve
// --port 8000 ran on the configured port and said nothing of the --port.
// It says how a setting is given instead, and reports whether to go on.
func serveArgs(args []string, errOut io.Writer) bool {
	if len(args) == 0 {
		return true
	}
	c := ui.New(errOut)
	c.Fail("serve takes no options: %s", strings.Join(args, " "))
	key, value, _ := strings.Cut(strings.TrimLeft(args[0], "-"), "=")
	if value == "" && len(args) > 1 {
		value = args[1]
	}
	if s, ok := findSetting(key); ok && value != "" {
		c.Detail("Store it, or set it for one run:")
		c.Command("mcp-coder config set %s %s", s.key, value)
		if s.env != "" {
			c.Command("%s=%s mcp-coder serve", s.env, value)
		}
		return false
	}
	c.Detail("Settings are stored with mcp-coder config set <key> <value>;")
	c.Detail("mcp-coder config keys lists them, and mcp-coder help the variables.")
	return false
}

func runServer() {
	cfg := loadConfigOrExit(os.Stderr)
	for _, ignored := range config.IgnoredListenEnvironment() {
		name, _, _ := strings.Cut(ignored, "=")
		ui.New(os.Stderr).Warn("%s is set but not read: the listen address comes from MCP_CODER_%s or config.json", ignored, name)
	}
	if len(cfg.AllowedRoots) == 0 {
		reportNotConfigured()
	}
	runServerWithConfig(cfg)
}

func runServerWithConfig(cfg *config.Config) {
	srv, err := server.New(cfg)
	if err != nil {
		ui.New(os.Stderr).Fail("Cannot start the server: %v", err)
		os.Exit(1)
	}

	if err := srv.Start(); err != nil {
		reportStartError(err, cfg, os.Stderr)
		os.Exit(1)
	}
}

func runDoctor() int {
	return doctorReport(loadConfigOrExit(os.Stdout), os.Stdout)
}

// doctorReport checks cfg and this machine, prints what it found to out, and
// returns how many things need attention.
func doctorReport(cfg *config.Config, out io.Writer) int {
	c := ui.New(out)
	c.Title("MCP_CODER doctor", version.String())
	problems := 0

	c.Section("Configuration")
	if len(cfg.AllowedRoots) > 0 {
		c.OK("Allowed roots: %s", strings.Join(cfg.AllowedRoots, ", "))
	} else {
		problems++
		c.Warn("No allowed roots configured")
		c.Command("mcp-coder config")
	}

	// Check state directory
	if _, err := os.Stat(cfg.StateDir); os.IsNotExist(err) {
		c.OK("State folder will be created: %s", cfg.StateDir)
	} else {
		c.OK("State folder exists: %s", cfg.StateDir)
	}

	// This used to claim PowerShell on Windows and bash on Unix without
	// looking, which said nothing about whether the configured shell exists.
	c.Section("Shell")
	labels := shells.Describe()
	if len(labels) == 0 {
		problems++
		c.Warn("No supported shell was found")
	} else {
		c.OK("Shells found: %d", len(labels))
		for _, label := range labels {
			c.Detail("%s", label)
		}
	}

	tools.SetShell(cfg.Shell)
	if label, fallback, err := tools.ShellStatus(); err != nil {
		problems++
		c.Warn("bash tool: %v", err)
	} else {
		c.OK("bash tool will use %s", label)
		if fallback != "" {
			c.Detail("configured shell unusable: %s", fallback)
		}
	}

	// A tunnel puts the server on the internet, so serve opens none without a
	// token: one asked for with no token is a problem, it will not come up.
	c.Section("Remote access")
	switch {
	case cfg.Tunnel.Provider == config.TunnelOff:
		c.OK("Tunnel off: only this machine reaches the server")
	case cfg.AuthToken == "":
		problems++
		c.Warn("The tunnel is on but no token is set, so serve opens no tunnel:")
		c.Detail("without one, anyone with its URL could run commands here. Make one:")
		c.Command("mcp-coder config token new")
	case cfg.Tunnel.Cloudflared == "":
		c.OK("Quick tunnel (a new URL each start), bearer token required")
	default:
		c.OK("Named tunnel %s, bearer token required", cfg.Tunnel.Cloudflared)
	}

	c.Blank()
	if problems == 0 {
		c.OK("%s", c.Bold("Ready to serve"))
	} else {
		c.Warn("%d thing(s) need attention before the server is useful", problems)
	}
	c.Blank()
	return problems
}

func printHelp() {
	c := ui.New(os.Stdout)
	c.Title("MCP_CODER", version.String())
	c.Line("  MCP coding workspace over HTTP")

	c.Section("Usage")
	c.Line("  mcp-coder [command]")

	c.Section("Commands")
	c.Commands(
		ui.Row{Label: "serve", Value: "Start the MCP server (the default)"},
		ui.Row{Label: "config", Value: "Change settings: interactively, or with get, set and unset"},
		ui.Row{Label: "roots", Value: "List the allowed folders, or add or remove one (no restart)"},
		ui.Row{Label: "tunnel", Value: "Publish the server on a hostname of yours, through Cloudflare"},
		ui.Row{Label: "chat", Value: "Open the chat page; chat send, chat log, chat clear"},
		ui.Row{Label: "doctor", Value: "Check the folders, the shell and remote access"},
		ui.Row{Label: "version", Value: "Print the version of this build"},
		ui.Row{Label: "help", Value: "Show this help; config, roots, tunnel and chat have their own"},
	)

	c.Section("Configuration")
	c.Commands(
		ui.Row{Label: "mcp-coder config", Value: "Go through every setting"},
		ui.Row{Label: "mcp-coder config show", Value: "Print every setting"},
		ui.Row{Label: "mcp-coder config get <key>", Value: "Print one setting"},
		ui.Row{Label: "mcp-coder config set <key> <value>", Value: "Change one setting"},
		ui.Row{Label: "mcp-coder config unset <key>", Value: "Restore its default"},
		ui.Row{Label: "mcp-coder config token [new]", Value: "Print the bearer token, or make a new one"},
		ui.Row{Label: "mcp-coder config path", Value: "Print where config.json is"},
	)

	c.Section("Tunnel")
	c.Commands(
		ui.Row{Label: "mcp-coder tunnel setup [--overwrite-dns] <hostname> [name]", Value: "Create or reuse a tunnel"},
		ui.Row{Label: "mcp-coder tunnel doctor [hostname]", Value: "Find what the tunnel lacks"},
	)

	c.Section("Environment")
	c.Para("Every setting also has a variable, which outranks config.json. The ones a second server needs, and a few more:")
	c.Blank()
	c.Rows(
		ui.Row{Label: "MCP_CODER_PORT", Value: "Listen port (7676); the bare PORT is not read"},
		ui.Row{Label: "MCP_CODER_HOST", Value: "Listen address (127.0.0.1); nor is HOST"},
		ui.Row{Label: "MCP_CODER_CONFIG_DIR", Value: "The folder config.json is in"},
		ui.Row{Label: "MCP_CODER_STATE_DIR", Value: "The folder of the chat log and other state"},
		ui.Row{Label: "MCP_CODER_ALLOWED_ROOTS", Value: "Folders the tools may use, comma-separated"},
		ui.Row{Label: "MCP_CODER_TUNNEL_PROVIDER", Value: "cloudflared, or off"},
		ui.Row{Label: "NO_COLOR", Value: "No colour in this program's output"},
	)
	c.Blank()
}

func splitAndTrim(s, sep string) []string {
	parts := strings.Split(s, sep)
	var result []string
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}
