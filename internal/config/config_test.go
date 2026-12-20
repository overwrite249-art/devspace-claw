package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Settings that were removed (lang, toolNaming, skillPaths) may still sit in an
// older config.json; they must be ignored without breaking the load.
func TestLoadConfigIgnoresRemovedSettings(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "config.json")
	if err := os.WriteFile(configPath, []byte(`{"port":9192,"lang":"de","toolNaming":"legacy","skillPaths":["x"],"widgets":"off","allowedHosts":["x"],"worktreeRoot":"x","agentDir":"y"}`), 0600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("MCP_CODER_CONFIG_DIR", configDir)

	cfg := mustLoadConfig(t)
	if cfg.Port != 9192 {
		t.Fatalf("expected port from file, got %d", cfg.Port)
	}
}

// The config folder holds config.json, so a copy of its path inside the file
// only breaks when the folder is renamed. The file must not steer it, and a
// saved config must not carry it (or the removed log.assets) forward.
func TestConfigDirIsNotReadFromOrWrittenToTheFile(t *testing.T) {
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "config.json")
	stale := filepath.Join(configDir, "gone")
	body := `{"port":9193,"configDir":` + strconv.Quote(stale) + `,"logging":{"assets":true,"requests":true}}`
	if err := os.WriteFile(configPath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCP_CODER_CONFIG_DIR", configDir)

	cfg := mustLoadConfig(t)
	if cfg.ConfigDir != configDir {
		t.Fatalf("ConfigDir = %s, want %s: the file must not override it", cfg.ConfigDir, configDir)
	}
	if cfg.Port != 9193 || !cfg.Logging.Requests {
		t.Fatalf("the rest of the file should still load: %+v", cfg)
	}

	saved, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"configDir", "assets"} {
		if strings.Contains(string(saved), key) {
			t.Errorf("saved config still contains %q: %s", key, saved)
		}
	}
}

// The environment outranks config.json, as `config show` and `config set` say
// it does. Once a file existed it used to be the other way round: a dev
// instance started with PORT and MCP_CODER_TUNNEL_PROVIDER=off beside a saved
// file kept the file's port and opened the file's public tunnel.
func TestTheEnvironmentOutranksTheConfigFile(t *testing.T) {
	file := `{"host":"127.0.0.1","port":7676,"allowedRoots":["/file"],"publicBaseUrl":"http://file","authToken":"file-token",
		"stateDir":"/file/state","toolMode":"full","shell":"bash","skillsEnabled":true,"results":"split",
		"tunnel":{"provider":"cloudflared","cloudflared":"file-tunnel","credentials":"file.json"},
		"logging":{"level":"info","format":"text","requests":false}}`
	tests := []struct {
		env, value string
		got        func(*Config) string
		want       string
	}{
		{"MCP_CODER_HOST", "10.0.0.9", func(c *Config) string { return c.Host }, "10.0.0.9"},
		{"MCP_CODER_PORT", "7699", func(c *Config) string { return strconv.Itoa(c.Port) }, "7699"},
		{"MCP_CODER_ALLOWED_ROOTS", "/env/a, /env/b", func(c *Config) string { return strings.Join(c.AllowedRoots, ",") }, "/env/a,/env/b"},
		{"MCP_CODER_PUBLIC_BASE_URL", "http://env", func(c *Config) string { return c.PublicBaseURL }, "http://env"},
		{"MCP_CODER_AUTH_TOKEN", "env-token", func(c *Config) string { return c.AuthToken }, "env-token"},
		{"MCP_CODER_STATE_DIR", "/env/state", func(c *Config) string { return c.StateDir }, "/env/state"},
		{"MCP_CODER_TOOL_MODE", "minimal", func(c *Config) string { return string(c.ToolMode) }, "minimal"},
		{"MCP_CODER_SHELL", "zsh", func(c *Config) string { return c.Shell }, "zsh"},
		{"MCP_CODER_SKILLS", "off", func(c *Config) string { return strconv.FormatBool(c.SkillsEnabled) }, "false"},
		{"MCP_CODER_RESULTS", "text", func(c *Config) string { return string(c.Results) }, "text"},
		{"MCP_CODER_TUNNEL_PROVIDER", "off", func(c *Config) string { return string(c.Tunnel.Provider) }, "off"},
		{"MCP_CODER_TUNNEL_CLOUDFLARED", "env-tunnel", func(c *Config) string { return c.Tunnel.Cloudflared }, "env-tunnel"},
		{"MCP_CODER_TUNNEL_CREDENTIALS", "env.json", func(c *Config) string { return c.Tunnel.Credentials }, "env.json"},
		{"MCP_CODER_LOG_LEVEL", "debug", func(c *Config) string { return string(c.Logging.Level) }, "debug"},
		{"MCP_CODER_LOG_FORMAT", "json", func(c *Config) string { return string(c.Logging.Format) }, "json"},
		{"MCP_CODER_LOG_REQUESTS", "1", func(c *Config) string { return strconv.FormatBool(c.Logging.Requests) }, "true"},
	}
	for _, tt := range tests {
		t.Run(tt.env, func(t *testing.T) {
			clearTunnelEnv(t)
			tunnelConfigDir(t, file)
			t.Setenv(tt.env, tt.value)
			if got := tt.got(mustLoadConfig(t)); got != tt.want {
				t.Errorf("with %s=%s set: %q, want %q", tt.env, tt.value, got, tt.want)
			}
		})
	}
}

func mustLoadConfig(t *testing.T) *Config {
	t.Helper()
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func mustLoadStored(t *testing.T, dir string) *Config {
	t.Helper()
	cfg, err := LoadStored(dir)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// TestAConfigFileThatDoesNotParseIsAnError pins D#1225: the server used to
// start on the defaults (no token, the default public tunnel) when config.json
// had a typo or a wrong type, and say nothing.
func TestAConfigFileThatDoesNotParseIsAnError(t *testing.T) {
	tests := []struct {
		name     string
		contents string
		line     string
	}{
		{name: "a syntax error", contents: "{\n  \"authToken\": \"secret\",\n  \"port\": 8123,,\n}\n", line: "on line 3"},
		{name: "a wrong type", contents: "{\n  \"authToken\": \"secret\",\n  \"port\": \"8123\"\n}\n", line: "on line 3"},
		{name: "cut short", contents: "{\"authToken\": \"sec", line: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("MCP_CODER_CONFIG_DIR", dir)
			if err := os.WriteFile(FilePath(dir), []byte(tt.contents), 0o600); err != nil {
				t.Fatal(err)
			}

			for name, load := range map[string]func() (*Config, error){
				"LoadConfig": LoadConfig,
				"LoadStored": func() (*Config, error) { return LoadStored(dir) },
			} {
				cfg, err := load()
				if err == nil {
					t.Fatalf("%s gave %+v and no error", name, cfg)
				}
				if msg := err.Error(); !strings.Contains(msg, FilePath(dir)) || !strings.Contains(msg, tt.line) {
					t.Errorf("%s error %q should name the file and say %q", name, msg, tt.line)
				}
			}
		})
	}
}

func TestAMissingConfigFileGivesTheDefaults(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("MCP_CODER_CONFIG_DIR", dir)
	if cfg := mustLoadConfig(t); cfg.Port != DefaultConfig().Port || cfg.ConfigDir != dir {
		t.Errorf("LoadConfig with no file: port %d, dir %q", cfg.Port, cfg.ConfigDir)
	}
	if cfg := mustLoadStored(t, dir); cfg.Port != DefaultConfig().Port || cfg.ConfigDir != dir {
		t.Errorf("LoadStored with no file: port %d, dir %q", cfg.Port, cfg.ConfigDir)
	}
}

// TestTheSharedHostAndPortVariablesAreNotRead: HOST and PORT belong to every
// toolchain (tcsh exports HOST, Node dev setups export HOST=0.0.0.0, PaaS and
// containers export PORT). Read, and outranking config.json, an exported
// HOST=0.0.0.0 put the server on every interface, with no token by default.
func TestTheSharedHostAndPortVariablesAreNotRead(t *testing.T) {
	clearTunnelEnv(t)
	tunnelConfigDir(t, `{"host":"127.0.0.1","port":7676}`)
	t.Setenv("HOST", "0.0.0.0")
	t.Setenv("PORT", "8080")
	cfg := mustLoadConfig(t)
	if cfg.Host != "127.0.0.1" || cfg.Port != 7676 {
		t.Errorf("with HOST=0.0.0.0 PORT=8080 exported: %s:%d, want the file's 127.0.0.1:7676", cfg.Host, cfg.Port)
	}
	if got := strings.Join(IgnoredListenEnvironment(), " "); got != "HOST=0.0.0.0 PORT=8080" {
		t.Errorf("IgnoredListenEnvironment = %q, want both named so the CLI can warn", got)
	}
	t.Setenv("MCP_CODER_HOST", "127.0.0.2")
	if got := IgnoredListenEnvironment(); len(got) != 1 || got[0] != "PORT=8080" {
		t.Errorf("with MCP_CODER_HOST set, IgnoredListenEnvironment = %v, want only PORT", got)
	}
}
