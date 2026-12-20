package config

import (
	"fmt"
	"testing"
)

// TestDefaultLoggingIsReadableAndQuiet pins the console defaults. JSON at info
// with per-request logging on meant a plain "serve" printed a wall of machine
// readable lines and buried the tunnel URL.
func TestDefaultLoggingIsReadableAndQuiet(t *testing.T) {
	cfg := DefaultConfig()

	if cfg.Logging.Format != LogText {
		t.Fatalf("default log format is %q, want %q", cfg.Logging.Format, LogText)
	}
	if cfg.Logging.Requests {
		t.Fatal("per-request logging is on by default")
	}
	if !cfg.Logging.ToolCalls {
		t.Fatal("tool call logging is off by default, so nothing useful is reported")
	}
}

// TestLogRequestsEnvTogglesBothWays covers the env var that could previously
// only turn request logging off, which left no way to turn it back on once the
// default changed.
func TestLogRequestsEnvTogglesBothWays(t *testing.T) {
	for _, c := range []struct {
		value string
		want  bool
	}{
		{"1", true},
		{"true", true},
		{"0", false},
	} {
		t.Setenv("MCP_CODER_CONFIG_DIR", t.TempDir())
		t.Setenv("MCP_CODER_LOG_REQUESTS", c.value)

		if got := mustLoadConfig(t).Logging.Requests; got != c.want {
			t.Fatalf("MCP_CODER_LOG_REQUESTS=%q gave requests=%v, want %v", c.value, got, c.want)
		}
	}
}

// The logging switches outrank the file both ways, as every other variable
// does: MCP_CODER_LOG_TOOL_CALLS acted only as 0, MCP_CODER_LOG_SHELL_COMMANDS
// and MCP_CODER_TRUST_PROXY only as 1, so a run could not undo the file's
// choice, and MCP_CODER_LOG_REQUESTS=false turned request logging on. A value
// that is no yes or no leaves the file's.
func TestTheLoggingVariablesOutrankTheFileBothWays(t *testing.T) {
	fields := []struct {
		env, key string
		got      func(*Config) bool
	}{
		{"MCP_CODER_LOG_REQUESTS", "requests", func(c *Config) bool { return c.Logging.Requests }},
		{"MCP_CODER_LOG_TOOL_CALLS", "toolCalls", func(c *Config) bool { return c.Logging.ToolCalls }},
		{"MCP_CODER_LOG_SHELL_COMMANDS", "shellCommands", func(c *Config) bool { return c.Logging.ShellCommands }},
		{"MCP_CODER_TRUST_PROXY", "trustProxy", func(c *Config) bool { return c.Logging.TrustProxy }},
	}
	cases := []struct {
		file  bool
		value string
		want  bool
	}{
		{true, "0", false}, {true, "false", false}, {true, "off", false},
		{false, "1", true}, {false, "true", true}, {false, "yes", true},
		{true, "maybe", true}, {false, "maybe", false},
	}
	for _, f := range fields {
		for _, tt := range cases {
			t.Run(fmt.Sprintf("%s=%s over %v", f.env, tt.value, tt.file), func(t *testing.T) {
				tunnelConfigDir(t, fmt.Sprintf(`{"logging":{%q:%v}}`, f.key, tt.file))
				t.Setenv(f.env, tt.value)
				if got := f.got(mustLoadConfig(t)); got != tt.want {
					t.Errorf("file %s=%v with %s=%q: %v, want %v", f.key, tt.file, f.env, tt.value, got, tt.want)
				}
			})
		}
	}
}

func TestLogRequestsEnvUnsetKeepsTheDefault(t *testing.T) {
	t.Setenv("MCP_CODER_CONFIG_DIR", t.TempDir())
	t.Setenv("MCP_CODER_LOG_REQUESTS", "")

	if mustLoadConfig(t).Logging.Requests {
		t.Fatal("an empty env value turned request logging on")
	}
}
