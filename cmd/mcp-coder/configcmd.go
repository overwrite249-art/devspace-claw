package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"mcp_coder/internal/config"
	"mcp_coder/internal/ui"
)

const configFileName = config.FileName

// runConfig implements the config command and returns the process exit code, so
// that a script can tell a refused value from an applied one. What was asked
// for goes to out, alone, so $(mcp-coder config token) is the token; notes,
// warnings and errors go to errOut.
func runConfig(args []string, in io.Reader, out, errOut io.Writer) int {
	if len(args) == 0 {
		return runConfigWizard(in, out)
	}

	switch strings.ToLower(args[0]) {
	case "get", "show", "list":
		return runConfigGet(args[1:], out, errOut)
	case "set":
		return runConfigSet(args[1:], out, errOut)
	case "unset", "reset":
		return runConfigUnset(args[1:], out, errOut)
	case "token":
		return runConfigToken(args[1:], out, errOut)
	case "chat-password":
		return runConfigChatPassword(args[1:], in, out, errOut)
	case "chat-totp":
		return runConfigChatTOTP(args[1:], in, out, errOut)
	case "keys":
		for _, key := range settingKeys() {
			_, _ = fmt.Fprintln(out, key)
		}
		return 0
	case "path":
		return runConfigPath(out, errOut)
	case "help", "--help", "-h":
		printConfigUsage(out)
		return 0
	default:
		ui.New(errOut).Fail("Unknown config command: %s", args[0])
		printConfigUsage(errOut)
		return 2
	}
}

func runConfigGet(args []string, out, errOut io.Writer) int {
	cfg := loadStoredConfig(errOut)
	if cfg == nil {
		return 1
	}
	if len(args) == 0 {
		printConfigTable(cfg, out)
		return 0
	}
	s, ok := findSetting(args[0])
	if !ok {
		return reportUnknownKey(args[0], errOut)
	}
	_, _ = fmt.Fprintln(out, s.display(cfg))
	return 0
}

func runConfigSet(args []string, out, errOut io.Writer) int {
	c, e := ui.New(out), ui.New(errOut)
	if len(args) < 2 {
		e.Fail("Usage: mcp-coder config set <key> <value>")
		return 2
	}
	s, ok := findSetting(args[0])
	if !ok {
		return reportUnknownKey(args[0], errOut)
	}
	cfg := loadStoredConfig(errOut)
	if cfg == nil {
		return 1
	}
	// The remaining arguments are joined so that an unquoted Windows path with
	// spaces in it still arrives as one value.
	if err := s.parse(cfg, strings.Join(args[1:], " ")); err != nil {
		e.Fail("Cannot set %s: %v", s.key, err)
		return 1
	}
	if err := writeConfigFile(cfg); err != nil {
		e.Fail("Cannot save: %v", err)
		return 1
	}
	c.OK("%s = %s", c.Bold(s.key), s.display(cfg))
	c.Detail("Saved %s", configFilePath(cfg))
	whenItApplies(c, s.live)
	warnIfShadowed(s, errOut)
	return 0
}

func runConfigUnset(args []string, out, errOut io.Writer) int {
	c, e := ui.New(out), ui.New(errOut)
	if len(args) != 1 {
		e.Fail("Usage: mcp-coder config unset <key>")
		return 2
	}
	s, ok := findSetting(args[0])
	if !ok {
		return reportUnknownKey(args[0], errOut)
	}
	cfg := loadStoredConfig(errOut)
	if cfg == nil {
		return 1
	}
	defaults := config.DefaultConfig()
	if s.reset != nil {
		s.reset(cfg)
	} else if err := s.parse(cfg, s.show(defaults)); err != nil {
		e.Fail("Cannot restore the default for %s: %v", s.key, err)
		return 1
	}
	if err := writeConfigFile(cfg); err != nil {
		e.Fail("Cannot save: %v", err)
		return 1
	}
	c.OK("%s = %s %s", c.Bold(s.key), s.display(cfg), c.Dim("(default)"))
	c.Detail("Saved %s", configFilePath(cfg))
	whenItApplies(c, s.live)
	warnIfShadowed(s, errOut)
	return 0
}

func runConfigPath(out, errOut io.Writer) int {
	// The path needs no parsing, so it is still given for a file to fix. It
	// stands alone on its line, for $(mcp-coder config path).
	path := config.FilePath(storedConfigDir())
	_, _ = fmt.Fprintln(out, path)
	if _, err := os.Stat(path); err != nil {
		ui.New(errOut).Note("Not created yet: the first saved setting creates it.")
	}
	return 0
}

func printConfigTable(cfg *config.Config, out io.Writer) {
	c := ui.New(out)
	c.Title("MCP_CODER settings", "")
	c.Blank()
	rows := []ui.Row{{Label: "file", Value: configFilePath(cfg)}}
	for _, s := range settings() {
		rows = append(rows, ui.Row{Label: s.key, Value: s.listed(cfg)})
	}
	c.Rows(rows...)
	printShadows(c)
	c.Blank()
}

// printShadows lists what the environment currently overrides.
func printShadows(c *ui.Printer) {
	shadows := envShadows()
	if len(shadows) == 0 {
		return
	}
	c.Section("Overridden by the environment for this session")
	for _, shadow := range shadows {
		c.Warn("%s", shadow)
	}
}

// envShadows reports settings whose stored value is currently overridden by an
// environment variable, so a value on screen that the server will not use is
// never a silent surprise.
func envShadows() []string {
	var shadows []string
	for _, s := range settings() {
		if value, ok := lookupShadow(s); ok {
			shadows = append(shadows, fmt.Sprintf("%s from %s=%s", s.key, s.env, value))
		}
	}
	return shadows
}

// lookupShadow is the variable's value as it may be printed: a secret's is
// only said to be set, since this output ends up in screenshots.
func lookupShadow(s setting) (string, bool) {
	if s.env == "" {
		return "", false
	}
	value := strings.TrimSpace(os.Getenv(s.env))
	if value == "" {
		return "", false
	}
	if s.secret {
		return "(set, hidden)", true
	}
	return value, true
}

func warnIfShadowed(s setting, out io.Writer) {
	if value, ok := lookupShadow(s); ok {
		ui.New(out).Warn("%s=%s overrides this until it is cleared", s.env, value)
	}
}

func reportUnknownKey(key string, out io.Writer) int {
	c := ui.New(out)
	c.Fail("Unknown setting: %s", key)
	c.Detail("Known settings: %s", strings.Join(settingKeys(), ", "))
	return 2
}

// loadStoredConfig reads the values on disk without applying environment
// overrides, so that saving cannot bake a temporary environment variable into
// the file. A file that cannot be read or parsed is reported on out and gives
// nil: the command must stop, since saving the defaults would replace the
// token, roots and tunnel the user wrote.
func loadStoredConfig(out io.Writer) *config.Config {
	cfg, err := config.LoadStored(storedConfigDir())
	if err != nil {
		reportConfigUnusable(err, out)
		return nil
	}
	return cfg
}

// storedConfigDir is the folder config.json is read from and saved to.
func storedConfigDir() string {
	if env := strings.TrimSpace(os.Getenv("MCP_CODER_CONFIG_DIR")); env != "" {
		return env
	}
	return config.DefaultConfig().ConfigDir
}

// reportConfigUnusable says why the configuration cannot be used. The error
// names the file, the line and what to do.
func reportConfigUnusable(err error, out io.Writer) {
	c := ui.New(out)
	c.Fail("The configuration cannot be used.")
	c.Detail("%v", err)
}

func configFilePath(cfg *config.Config) string {
	return config.FilePath(cfg.ConfigDir)
}

// writeConfigFile saves the configuration atomically. The desktop configurator
// wrote in place, which leaves unreadable JSON behind if the write is
// interrupted.
func writeConfigFile(cfg *config.Config) error {
	return config.Save(cfg)
}

func printConfigUsage(out io.Writer) {
	c := ui.New(out)
	c.Section("Usage")
	c.Commands(
		ui.Row{Label: "mcp-coder config", Value: "Interactive configuration"},
		ui.Row{Label: "mcp-coder config show", Value: "Print every setting"},
		ui.Row{Label: "mcp-coder config get <key>", Value: "Print one setting"},
		ui.Row{Label: "mcp-coder config set <key> <value>", Value: "Change one setting"},
		ui.Row{Label: "mcp-coder config unset <key>", Value: "Restore the default"},
		ui.Row{Label: "mcp-coder config keys", Value: "List the setting names"},
		ui.Row{Label: "mcp-coder config token", Value: "Print the bearer token"},
		ui.Row{Label: "mcp-coder config token new", Value: "Store a new token and print it"},
		ui.Row{Label: "mcp-coder config chat-password", Value: "Set the password a phone signs in to the chat with"},
		ui.Row{Label: "mcp-coder config chat-password --generate", Value: "Make one and print it once"},
		ui.Row{Label: "mcp-coder config chat-password --off", Value: "Keep the chat at this machine"},
		ui.Row{Label: "mcp-coder config chat-totp on|off", Value: "Ask a phone for a TOTP code too"},
		ui.Row{Label: "mcp-coder config path", Value: "Print the config file location"},
	)
	c.Blank()
}
