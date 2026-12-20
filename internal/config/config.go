package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// ToolMode controls which tools are available.
type ToolMode string

const (
	ToolModeMinimal ToolMode = "minimal"
	ToolModeFull    ToolMode = "full"
)

// LogLevel represents logging verbosity.
// ResultMode is how a tool result is shaped for the client. Clients differ in
// what they show the model: some only the text content, some only the
// structured content when there is any, some both.
type ResultMode string

const (
	// ResultsMerged puts the text in the structured content as well, as its
	// first field "text", so a client that shows either half shows it all.
	ResultsMerged ResultMode = "merged"
	// ResultsSplit keeps the text in the content and only small metadata in
	// the structured content: for clients that show both.
	ResultsSplit ResultMode = "split"
	// ResultsText sends no structured content; the metadata follows the text
	// as one compact JSON line.
	ResultsText ResultMode = "text"
)

// ResultModes lists the modes in the order they are offered.
func ResultModes() []ResultMode {
	return []ResultMode{ResultsMerged, ResultsSplit, ResultsText}
}

// NormalizeResultMode reads a mode the way people type it; anything unknown
// is the default, merged.
func NormalizeResultMode(m ResultMode) ResultMode {
	switch ResultMode(strings.ToLower(strings.TrimSpace(string(m)))) {
	case ResultsSplit:
		return ResultsSplit
	case ResultsText:
		return ResultsText
	default:
		return ResultsMerged
	}
}

type LogLevel string

const (
	LogSilent LogLevel = "silent"
	LogError  LogLevel = "error"
	LogWarn   LogLevel = "warn"
	LogInfo   LogLevel = "info"
	LogDebug  LogLevel = "debug"
)

// LogFormat controls log output format.
type LogFormat string

const (
	LogJSON LogFormat = "json"
	LogText LogFormat = "text"
)

// LoggingConfig holds logging configuration.
type LoggingConfig struct {
	Level         LogLevel  `json:"level"`
	Format        LogFormat `json:"format"`
	Requests      bool      `json:"requests"`
	ToolCalls     bool      `json:"toolCalls"`
	ShellCommands bool      `json:"shellCommands"`
	TrustProxy    bool      `json:"trustProxy"`
}

// TunnelProvider names the service that publishes the local server. Only
// cloudflared is supported: a named tunnel gives a persistent URL, and without
// one it opens a random quick tunnel.
type TunnelProvider string

const (
	// TunnelCloudflared publishes through cloudflared.
	TunnelCloudflared TunnelProvider = "cloudflared"
	// TunnelOff serves on the local address only.
	TunnelOff TunnelProvider = "off"
)

// TunnelProviders lists the accepted provider values.
func TunnelProviders() []TunnelProvider {
	return []TunnelProvider{TunnelCloudflared, TunnelOff}
}

// normalizeTunnelProvider maps every value to one of the supported providers.
// Values from older configs (auto, ngrok, pinggy) mean "publish somehow", which
// is cloudflared now.
func normalizeTunnelProvider(p TunnelProvider) TunnelProvider {
	if TunnelProvider(strings.ToLower(strings.TrimSpace(string(p)))) == TunnelOff {
		return TunnelOff
	}
	return TunnelCloudflared
}

// TunnelConfig describes how the server publishes itself.
//
// Cloudflared names a tunnel created with "cloudflared tunnel create": the URL
// survives restarts. Left empty, cloudflared opens a quick tunnel with a random
// URL. The hostname is deliberately not stored here: cloudflared never reports
// the route it was given, so PublicBaseURL carries it and there is only one
// place to correct.
//
// Credentials points at the credentials file for that tunnel. cloudflared
// writes one into the user's home folder, which a copied app folder does not
// carry, so a path here keeps the tunnel with the app instead of the machine.
type TunnelConfig struct {
	Provider    TunnelProvider `json:"provider"`
	Cloudflared string         `json:"cloudflared"`
	Credentials string         `json:"credentials"`
}

// NormalizeTunnelDomain turns a pasted link into a bare host name: the scheme
// and trailing slash are dropped and the case is folded.
func NormalizeTunnelDomain(domain string) string {
	domain = strings.TrimSpace(domain)
	domain = strings.TrimPrefix(domain, "https://")
	domain = strings.TrimPrefix(domain, "http://")
	domain = strings.TrimSuffix(domain, "/")
	return strings.ToLower(domain)
}

// CredentialsFile resolves where a named tunnel's credentials live.
//
// A relative path is taken from the configuration folder, so the setting a
// copied app folder carries keeps working wherever that folder lands. An
// absolute path is used as given, for a machine that already has one.
func (c *Config) CredentialsFile() string {
	path := strings.TrimSpace(c.Tunnel.Credentials)
	if path == "" {
		return ""
	}
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(c.ConfigDir, path)
}

// Config holds all MCP_CODER server configuration.
type Config struct {
	Host          string   `json:"host"`
	Port          int      `json:"port"`
	AllowedRoots  []string `json:"allowedRoots"`
	PublicBaseURL string   `json:"publicBaseUrl"`
	AuthToken     string   `json:"authToken"`
	StateDir      string   `json:"stateDir"`
	// ConfigDir is where config.json lives, so it can never be read from that
	// file or saved into it: a stored copy only breaks when the folder is
	// renamed. MCP_CODER_CONFIG_DIR overrides the default.
	ConfigDir     string     `json:"-"`
	ToolMode      ToolMode   `json:"toolMode"`
	Shell         string     `json:"shell"`
	SkillsEnabled bool       `json:"skillsEnabled"`
	Results       ResultMode `json:"results,omitempty"`
	// SlotHeavyCPU is the build slots' CPU gate for a heavy run beside
	// another (slots.Rules.HeavyCPU): 0, the default, is none (TODO #939).
	// A running server takes a change within seconds.
	SlotHeavyCPU float64 `json:"slotHeavyCpu,omitempty"`
	// SlotGrowth is how the slots count the running runs' growth to their
	// peaks (slots.growth, TODO #972): "" or "optimistic" (the largest in
	// full, the rest at a quarter), or "cautious" (all in full). Live.
	SlotGrowth string `json:"slotGrowth,omitempty"`
	// SlotGrowthLargest is the share the largest running growth counts at
	// while optimistic (slots.largestShare, 0 to 1; unset is 1). Live.
	SlotGrowthLargest *float64 `json:"slotGrowthLargest,omitempty"`
	// SlotMode is how heavy runs are admitted (slots.mode, TODO #980): ""
	// or "lanes" (a merge lane and two build lanes, no estimates), or
	// "estimate" (by the learned peaks). Live.
	SlotMode string `json:"slotMode,omitempty"`
	// SlotBuildLanes is how many build lanes lanes mode opens (slots.buildLanes,
	// 1 or 2; 0 is 2; TODO #983). Live.
	SlotBuildLanes int `json:"slotBuildLanes,omitempty"`
	// SlotFreeze is "off" to kill a run at low memory as before; "" or "on"
	// freezes it first (slots.freeze, TODO #973). Live.
	SlotFreeze string `json:"slotFreeze,omitempty"`
	// ChatLAN is "on" to serve the chat on the local network (chat.lan, TODO
	// #1001): the private addresses, a Private network, the chat password.
	// ChatLANPort is its port (0: the server's + 1); ChatLANTLS "off" serves
	// plain HTTP, only with a TOTP code on. Live.
	ChatLAN     string        `json:"chatLan,omitempty"`
	ChatLANPort int           `json:"chatLanPort,omitempty"`
	ChatLANTLS  string        `json:"chatLanTls,omitempty"`
	Tunnel      TunnelConfig  `json:"tunnel"`
	Logging     LoggingConfig `json:"logging"`
	// Telegram bridges the chat to a Telegram bot (telegram.go).
	Telegram TelegramConfig `json:"telegram"`
	// Agent is the built-in agent that answers the chat by itself, with this
	// server's tools (agent.go).
	Agent AgentConfig `json:"agent"`
}

// DefaultConfig returns a Config with sensible defaults.
// All paths default to the directory containing the executable (portable mode).
func DefaultConfig() *Config {
	exeDir := exeDir()
	configDir := filepath.Join(exeDir, ".mcp-coder")

	return &Config{
		Host:          "127.0.0.1",
		Port:          7676,
		AllowedRoots:  []string{},
		PublicBaseURL: "http://127.0.0.1:7676",
		StateDir:      filepath.Join(exeDir, ".mcp-coder-state"),
		ConfigDir:     configDir,
		ToolMode:      ToolModeFull,
		Shell:         "auto",
		SkillsEnabled: true,
		Results:       ResultsMerged,
		Tunnel: TunnelConfig{
			Provider: TunnelCloudflared,
		},
		Logging: LoggingConfig{
			Level:         LogInfo,
			Format:        LogText,
			Requests:      false,
			ToolCalls:     true,
			ShellCommands: false,
			TrustProxy:    false,
		},
	}
}

// LoadConfig loads the configuration: the defaults, then config.json, then the
// environment. A variable set for a run outranks the saved file, as
// `config show` reports and `config set` leaves it: with the file first, a dev
// instance started with PORT and MCP_CODER_TUNNEL_PROVIDER=off beside a saved
// config.json took the file's port and opened the file's public tunnel.
//
// A config.json that exists but cannot be read or parsed is an error, never
// the defaults: those carry no token and no roots, and the next save would
// write them over the file the user meant.
func LoadConfig() (*Config, error) {
	cfg := DefaultConfig()
	// The folder decides which file is read, so it comes before the file.
	if v := os.Getenv("MCP_CODER_CONFIG_DIR"); v != "" {
		cfg.ConfigDir = v
	}
	if err := mergeConfigFile(cfg, FilePath(cfg.ConfigDir)); err != nil {
		return nil, err
	}
	applyEnvironment(cfg)

	// A config file written by hand can leave the provider out entirely.
	cfg.Results = NormalizeResultMode(cfg.Results)
	cfg.Tunnel.Provider = normalizeTunnelProvider(cfg.Tunnel.Provider)
	cfg.Tunnel.Cloudflared = strings.TrimSpace(cfg.Tunnel.Cloudflared)
	cfg.AuthToken = strings.TrimSpace(cfg.AuthToken)

	return cfg, nil
}

// applyEnvironment sets over cfg what the environment names.
func applyEnvironment(cfg *Config) {
	// MCP_CODER_HOST and MCP_CODER_PORT, never the bare HOST and PORT: those
	// are every toolchain's (tcsh exports HOST, Node dev setups HOST=0.0.0.0,
	// containers PORT), and read here an exported HOST=0.0.0.0 put the server
	// on every interface. IgnoredListenEnvironment names them for a warning.
	if v := os.Getenv("MCP_CODER_HOST"); v != "" {
		cfg.Host = v
	}
	if v := os.Getenv("MCP_CODER_PORT"); v != "" {
		if port, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && port > 0 && port < 65536 {
			cfg.Port = port
		}
	}
	if v := os.Getenv("MCP_CODER_ALLOWED_ROOTS"); v != "" {
		cfg.AllowedRoots = splitAndTrim(v, ",")
	}
	if v := os.Getenv("MCP_CODER_PUBLIC_BASE_URL"); v != "" {
		cfg.PublicBaseURL = v
	}
	if v := os.Getenv("MCP_CODER_AUTH_TOKEN"); v != "" {
		cfg.AuthToken = strings.TrimSpace(v)
	}
	if v := os.Getenv("MCP_CODER_STATE_DIR"); v != "" {
		cfg.StateDir = v
	}
	if v := os.Getenv("MCP_CODER_TOOL_MODE"); v != "" {
		cfg.ToolMode = ToolMode(v)
	}
	if v := os.Getenv("MCP_CODER_SHELL"); v != "" {
		cfg.Shell = v
	}
	if v, ok := envBool("MCP_CODER_SKILLS"); ok {
		cfg.SkillsEnabled = v
	}

	// Logging config
	if v := os.Getenv("MCP_CODER_RESULTS"); v != "" {
		cfg.Results = ResultMode(v)
	}

	if v := os.Getenv("MCP_CODER_LOG_LEVEL"); v != "" {
		cfg.Logging.Level = LogLevel(v)
	}
	if v := os.Getenv("MCP_CODER_LOG_FORMAT"); v != "" {
		cfg.Logging.Format = LogFormat(v)
	}
	// Both ways, as every variable outranks the file: read as only 0 or only
	// 1, these could not undo the file's choice for a run.
	if v, ok := envBool("MCP_CODER_LOG_REQUESTS"); ok {
		cfg.Logging.Requests = v
	}
	if v, ok := envBool("MCP_CODER_LOG_TOOL_CALLS"); ok {
		cfg.Logging.ToolCalls = v
	}
	if v, ok := envBool("MCP_CODER_LOG_SHELL_COMMANDS"); ok {
		cfg.Logging.ShellCommands = v
	}
	if v, ok := envBool("MCP_CODER_TRUST_PROXY"); ok {
		cfg.Logging.TrustProxy = v
	}

	// Tunnel config
	if v := os.Getenv("MCP_CODER_TUNNEL_PROVIDER"); v != "" {
		cfg.Tunnel.Provider = TunnelProvider(strings.ToLower(strings.TrimSpace(v)))
	}
	if v := os.Getenv("MCP_CODER_TUNNEL_CLOUDFLARED"); v != "" {
		cfg.Tunnel.Cloudflared = strings.TrimSpace(v)
	}
	if v := os.Getenv("MCP_CODER_TUNNEL_CREDENTIALS"); v != "" {
		cfg.Tunnel.Credentials = strings.TrimSpace(v)
	}
	applyBridgeEnvironment(cfg)
}

// applyBridgeEnvironment sets the Telegram and agent settings the
// environment names.
func applyBridgeEnvironment(cfg *Config) {
	if v := os.Getenv("MCP_CODER_TELEGRAM_TOKEN"); v != "" {
		cfg.Telegram.Token = strings.TrimSpace(v)
	}
	if v := os.Getenv("MCP_CODER_TELEGRAM_ALLOW"); v != "" {
		if ids, err := ParseTelegramUsers(v); err == nil {
			cfg.Telegram.AllowedUsers = ids
		}
	}
	if v, ok := envBool("MCP_CODER_TELEGRAM_SHOW_TOOLS"); ok {
		cfg.Telegram.ShowTools = &v
	}
	if v, ok := envBool("MCP_CODER_AGENT"); ok {
		cfg.Agent.Enabled = v
	}
	if v := os.Getenv("MCP_CODER_AGENT_PROVIDER"); v != "" {
		cfg.Agent.Provider = strings.ToLower(strings.TrimSpace(v))
	}
	if v := os.Getenv("MCP_CODER_AGENT_MODEL"); v != "" {
		cfg.Agent.Model = strings.TrimSpace(v)
	}
	if v := os.Getenv("MCP_CODER_AGENT_BASE_URL"); v != "" {
		cfg.Agent.BaseURL = strings.TrimSpace(v)
	}
	if v := os.Getenv("MCP_CODER_AGENT_API_KEY"); v != "" {
		cfg.Agent.APIKey = strings.TrimSpace(v)
	}
	if v := os.Getenv("MCP_CODER_AGENT_MCP_URL"); v != "" {
		cfg.Agent.MCPURL = strings.TrimSpace(v)
	}
	if v := os.Getenv("MCP_CODER_AGENT_MCP_TOKEN"); v != "" {
		cfg.Agent.MCPToken = strings.TrimSpace(v)
	}
	if v := os.Getenv("MCP_CODER_AGENT_MAX_STEPS"); v != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n > 0 {
			cfg.Agent.MaxSteps = n
		}
	}
}

// envBool reads a yes-or-no variable: 0, false, off or no, and 1, true, on or
// yes. ok is false when it is unset or says neither, which leaves the setting
// as the file or the default has it.
func envBool(name string) (value, ok bool) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
	case "0", "false", "off", "no":
		return false, true
	case "1", "true", "on", "yes":
		return true, true
	}
	return false, false
}

// mergeConfigFile reads the config file at path over cfg: each value the file
// gives replaces cfg's, and one it leaves out or empty keeps it. A missing
// file changes nothing; one that cannot be read or parsed is an error
// and leaves cfg as it was.
func mergeConfigFile(cfg *Config, path string) error {
	data, err := readConfigFile(path)
	if err != nil || data == nil {
		return err
	}
	var fileConfig Config
	if err := json.Unmarshal(data, &fileConfig); err != nil {
		return parseError(path, data, err)
	}
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(data, &raw)
	if fileConfig.Host != "" {
		cfg.Host = fileConfig.Host
	}
	if fileConfig.Port != 0 {
		cfg.Port = fileConfig.Port
	}
	if len(fileConfig.AllowedRoots) > 0 {
		cfg.AllowedRoots = fileConfig.AllowedRoots
	}
	if fileConfig.PublicBaseURL != "" {
		cfg.PublicBaseURL = fileConfig.PublicBaseURL
	}
	if fileConfig.AuthToken != "" {
		cfg.AuthToken = fileConfig.AuthToken
	}
	if fileConfig.StateDir != "" {
		cfg.StateDir = fileConfig.StateDir
	}
	if fileConfig.ToolMode != "" {
		cfg.ToolMode = fileConfig.ToolMode
	}
	if fileConfig.Shell != "" {
		cfg.Shell = fileConfig.Shell
	}
	if fileConfig.Tunnel.Provider != "" {
		cfg.Tunnel.Provider = fileConfig.Tunnel.Provider
	}
	if fileConfig.Tunnel.Cloudflared != "" {
		cfg.Tunnel.Cloudflared = fileConfig.Tunnel.Cloudflared
	}
	if fileConfig.Tunnel.Credentials != "" {
		cfg.Tunnel.Credentials = fileConfig.Tunnel.Credentials
	}
	if _, ok := raw["skillsEnabled"]; ok {
		cfg.SkillsEnabled = fileConfig.SkillsEnabled
	}
	if fileConfig.Results != "" {
		cfg.Results = fileConfig.Results
	}
	if fileConfig.Logging.Level != "" {
		cfg.Logging.Level = fileConfig.Logging.Level
	}
	if fileConfig.Logging.Format != "" {
		cfg.Logging.Format = fileConfig.Logging.Format
	}
	if rawLogging, ok := raw["logging"]; ok {
		var loggingRaw map[string]json.RawMessage
		_ = json.Unmarshal(rawLogging, &loggingRaw)
		if _, ok := loggingRaw["requests"]; ok {
			cfg.Logging.Requests = fileConfig.Logging.Requests
		}
		if _, ok := loggingRaw["toolCalls"]; ok {
			cfg.Logging.ToolCalls = fileConfig.Logging.ToolCalls
		}
		if _, ok := loggingRaw["shellCommands"]; ok {
			cfg.Logging.ShellCommands = fileConfig.Logging.ShellCommands
		}
		if _, ok := loggingRaw["trustProxy"]; ok {
			cfg.Logging.TrustProxy = fileConfig.Logging.TrustProxy
		}
	}
	return nil
}

// readConfigFile returns the file's bytes without a BOM, or nil when there is
// no file. Any other failure to read it is an error.
func readConfigFile(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w; make it readable or move it aside, then try again", path, err)
	}
	return stripBOM(data), nil
}

// parseError says which file failed to parse and, for a syntax error, on which
// line, and that nothing was changed, so the user knows the file is theirs to fix.
func parseError(path string, data []byte, err error) error {
	where := ""
	var syntax *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syntax):
		where = fmt.Sprintf(" on line %d", lineAt(data, syntax.Offset))
	case errors.As(err, &typeErr):
		where = fmt.Sprintf(" on line %d", lineAt(data, typeErr.Offset))
	}
	return fmt.Errorf("%s does not parse%s: %w; fix the file or move it aside, then try again (nothing was changed)", path, where, err)
}

// lineAt is the 1-based line of the byte at offset.
func lineAt(data []byte, offset int64) int {
	offset = min(max(offset, 0), int64(len(data)))
	return bytes.Count(data[:offset], []byte("\n")) + 1
}

// ShellCommand returns the appropriate shell command for the current OS.
func (c *Config) ShellCommand() string {
	if v := os.Getenv("MCP_CODER_SHELL"); v != "" {
		return v
	}
	if runtime.GOOS == "windows" {
		return "powershell.exe"
	}
	return "bash"
}

// ShellArgs returns shell arguments for command execution.
func (c *Config) ShellArgs(command string) []string {
	if runtime.GOOS == "windows" {
		return []string{"-NoProfile", "-NonInteractive", "-Command", command}
	}
	return []string{"-c", command}
}

func splitAndTrim(s, sep string) []string {
	parts := strings.Split(s, sep)
	result := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

// stripBOM removes UTF-8 BOM (Byte Order Mark) from data.
// PowerShell's Set-Content -Encoding UTF8 adds a BOM that breaks json.Unmarshal.
func stripBOM(data []byte) []byte {
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		return data[3:]
	}
	return data
}

// exeDir returns the directory containing the running executable.
// Falls back to current directory if detection fails.
func exeDir() string {
	if exe, err := os.Executable(); err == nil {
		return filepath.Dir(exe)
	}
	return "."
}

// IgnoredListenEnvironment lists the bare HOST and PORT variables that are set
// but not read (as NAME=value), each one only while its MCP_CODER_ name is
// unset, so the CLI can say they no longer choose the listen address.
func IgnoredListenEnvironment() []string {
	var ignored []string
	for _, name := range []string{"HOST", "PORT"} {
		if v := os.Getenv(name); v != "" && os.Getenv("MCP_CODER_"+name) == "" {
			ignored = append(ignored, name+"="+v)
		}
	}
	return ignored
}
