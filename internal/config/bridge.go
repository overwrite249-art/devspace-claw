package config

import (
	"fmt"
	"strconv"
	"strings"
)

// TelegramConfig connects the chat to a Telegram bot made with @BotFather.
//
// The bot is a door to a shell on this machine, so it answers only the
// Telegram user ids in AllowedUsers. Anyone else is told their id and nothing
// more, which is how the owner learns theirs on the first message.
type TelegramConfig struct {
	// Token is the bot token from @BotFather (MCP_CODER_TELEGRAM_TOKEN).
	// Empty leaves Telegram off.
	Token string `json:"token,omitempty"`
	// AllowedUsers are the numeric Telegram user ids the bot obeys
	// (MCP_CODER_TELEGRAM_ALLOW, comma separated).
	AllowedUsers []int64 `json:"allowedUsers,omitempty"`
	// ShowTools sends a short line for each tool the built-in agent calls;
	// nil is on.
	ShowTools *bool `json:"showTools,omitempty"`
}

// Enabled reports whether a bot token is set.
func (t TelegramConfig) Enabled() bool { return strings.TrimSpace(t.Token) != "" }

// ToolLines reports whether the agent's tool calls are shown in Telegram.
func (t TelegramConfig) ToolLines() bool { return t.ShowTools == nil || *t.ShowTools }

// Allowed reports whether a Telegram user id may use the bot.
func (t TelegramConfig) Allowed(id int64) bool {
	for _, allowed := range t.AllowedUsers {
		if allowed == id {
			return true
		}
	}
	return false
}

// ParseTelegramUsers reads a list of user ids: commas or spaces between.
func ParseTelegramUsers(value string) ([]int64, error) {
	var ids []int64
	for _, field := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		id, err := strconv.ParseInt(strings.TrimSpace(field), 10, 64)
		if err != nil || id == 0 {
			return nil, fmt.Errorf("%q is not a Telegram user id (a number; message the bot and it tells you yours)", field)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// Agent providers.
const (
	// AgentOpenAI speaks the OpenAI chat-completions API, which OpenRouter,
	// Groq, Together, DeepSeek, Ollama, LM Studio and vLLM all serve too.
	AgentOpenAI = "openai"
	// AgentAnthropic speaks the Anthropic Messages API.
	AgentAnthropic = "anthropic"
)

// AgentConfig is the built-in agent: a model that answers the chat by
// itself, calling the tools of one MCP server (by default this one), the way
// OpenClaw turns a model into an assistant you message.
type AgentConfig struct {
	// Enabled turns the agent on (MCP_CODER_AGENT).
	Enabled bool `json:"enabled"`
	// Provider is openai (any compatible API) or anthropic.
	Provider string `json:"provider,omitempty"`
	// Model names the model, e.g. gpt-4.1 or claude-sonnet-4-5.
	Model string `json:"model,omitempty"`
	// BaseURL is the API's base, e.g. https://openrouter.ai/api/v1; empty is
	// the provider's own.
	BaseURL string `json:"baseUrl,omitempty"`
	// APIKey is the provider's key (MCP_CODER_AGENT_API_KEY).
	APIKey string `json:"apiKey,omitempty"`
	// MCPURL is the one MCP server whose tools the agent uses; empty is
	// this server's own /mcp, on the loopback address.
	MCPURL string `json:"mcpUrl,omitempty"`
	// MCPToken is the bearer token for MCPURL (MCP_CODER_AGENT_MCP_TOKEN);
	// this server's own needs none here: its token is used.
	MCPToken string `json:"mcpToken,omitempty"`
	// MaxSteps bounds the model calls of one answer; 0 is 40.
	MaxSteps int `json:"maxSteps,omitempty"`
	// Prompt is added to the agent's system prompt: who it is, how to talk.
	Prompt string `json:"prompt,omitempty"`
}

// ProviderName is the provider, defaulted.
func (a AgentConfig) ProviderName() string {
	if strings.EqualFold(strings.TrimSpace(a.Provider), AgentAnthropic) {
		return AgentAnthropic
	}
	return AgentOpenAI
}

// ModelName is the model, defaulted by provider.
func (a AgentConfig) ModelName() string {
	if m := strings.TrimSpace(a.Model); m != "" {
		return m
	}
	if a.ProviderName() == AgentAnthropic {
		return "claude-sonnet-4-5"
	}
	return "gpt-4.1"
}

// Steps is MaxSteps, defaulted.
func (a AgentConfig) Steps() int {
	if a.MaxSteps > 0 {
		return a.MaxSteps
	}
	return 40
}
