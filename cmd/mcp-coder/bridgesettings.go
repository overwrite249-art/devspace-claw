package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"mcp_coder/internal/config"
)

// bridgeSettings are the Telegram bridge's and the built-in agent's.
func bridgeSettings() []setting {
	return []setting{
		{
			key:    "telegram.token",
			help:   "Telegram bot token from @BotFather; set, the chat is reachable from Telegram",
			env:    "MCP_CODER_TELEGRAM_TOKEN",
			secret: true,
			show:   func(c *config.Config) string { return c.Telegram.Token },
			parse: func(c *config.Config, value string) error {
				token := strings.TrimSpace(value)
				if !strings.Contains(token, ":") || strings.ContainsAny(token, " \t\r\n") {
					return errors.New("a bot token looks like 123456:ABC-DEF...; @BotFather gives one with /newbot")
				}
				c.Telegram.Token = token
				return nil
			},
			reset: func(c *config.Config) { c.Telegram.Token = "" },
		},
		{
			key:  "telegram.allowedUsers",
			help: "Telegram user ids the bot obeys, comma separated (message the bot: it tells you yours)",
			env:  "MCP_CODER_TELEGRAM_ALLOW",
			show: func(c *config.Config) string {
				ids := make([]string, len(c.Telegram.AllowedUsers))
				for i, id := range c.Telegram.AllowedUsers {
					ids[i] = strconv.FormatInt(id, 10)
				}
				return strings.Join(ids, ",")
			},
			parse: func(c *config.Config, value string) error {
				ids, err := config.ParseTelegramUsers(value)
				if err != nil {
					return err
				}
				if len(ids) == 0 {
					return errors.New("name at least one user id, or reset the setting")
				}
				c.Telegram.AllowedUsers = ids
				return nil
			},
			reset: func(c *config.Config) { c.Telegram.AllowedUsers = nil },
		},
		{
			key:     "telegram.showTools",
			help:    "Send a short line to Telegram for each tool the built-in agent calls",
			env:     "MCP_CODER_TELEGRAM_SHOW_TOOLS",
			show:    func(c *config.Config) string { return strconv.FormatBool(c.Telegram.ToolLines()) },
			choices: func(*config.Config) []string { return []string{"true", "false"} },
			parse: func(c *config.Config, value string) error {
				v, err := parseBool(value)
				if err != nil {
					return err
				}
				c.Telegram.ShowTools = &v
				return nil
			},
			reset: func(c *config.Config) { c.Telegram.ShowTools = nil },
		},
		boolSetting("agent.enabled", "Run the built-in agent: a model answers the chat (and Telegram) by itself with this server's tools", "MCP_CODER_AGENT",
			func(c *config.Config) *bool { return &c.Agent.Enabled }),
		choiceSetting("agent.provider", "Model API: openai (also OpenRouter, Groq, Ollama, any compatible) or anthropic", "MCP_CODER_AGENT_PROVIDER",
			[]string{config.AgentOpenAI, config.AgentAnthropic},
			func(c *config.Config) string { return c.Agent.ProviderName() },
			func(c *config.Config, v string) { c.Agent.Provider = v }),
		textSetting("agent.model", "Model name, e.g. gpt-4.1, claude-sonnet-4-5, openai/gpt-4.1 on OpenRouter", "MCP_CODER_AGENT_MODEL", false,
			func(c *config.Config) *string { return &c.Agent.Model }),
		urlSetting("agent.baseUrl", "Model API base URL; empty is the provider's own (OpenRouter: https://openrouter.ai/api/v1, Ollama: http://127.0.0.1:11434/v1)", "MCP_CODER_AGENT_BASE_URL",
			func(c *config.Config) *string { return &c.Agent.BaseURL }),
		textSetting("agent.apiKey", "The model API's key", "MCP_CODER_AGENT_API_KEY", true,
			func(c *config.Config) *string { return &c.Agent.APIKey }),
		urlSetting("agent.mcpUrl", "The one MCP server the agent uses; empty is this server's own /mcp", "MCP_CODER_AGENT_MCP_URL",
			func(c *config.Config) *string { return &c.Agent.MCPURL }),
		textSetting("agent.mcpToken", "Bearer token for agent.mcpUrl (this server's own needs none)", "MCP_CODER_AGENT_MCP_TOKEN", true,
			func(c *config.Config) *string { return &c.Agent.MCPToken }),
		{
			key:  "agent.maxSteps",
			help: "Most model calls for one answer (default 40)",
			env:  "MCP_CODER_AGENT_MAX_STEPS",
			show: func(c *config.Config) string { return strconv.Itoa(c.Agent.Steps()) },
			parse: func(c *config.Config, value string) error {
				n, err := strconv.Atoi(strings.TrimSpace(value))
				if err != nil || n < 1 || n > 500 {
					return fmt.Errorf("want a number from 1 to 500, got %q", value)
				}
				c.Agent.MaxSteps = n
				return nil
			},
			reset: func(c *config.Config) { c.Agent.MaxSteps = 0 },
		},
		textSetting("agent.prompt", "Added to the agent's system prompt: its name, tone, standing rules", "", false,
			func(c *config.Config) *string { return &c.Agent.Prompt }),
	}
}

// textSetting is a free-text setting; empty resets it.
func textSetting(key, help, env string, secret bool, field func(*config.Config) *string) setting {
	return setting{
		key:    key,
		help:   help,
		env:    env,
		secret: secret,
		show:   func(c *config.Config) string { return *field(c) },
		parse: func(c *config.Config, value string) error {
			*field(c) = strings.TrimSpace(value)
			return nil
		},
		reset: func(c *config.Config) { *field(c) = "" },
	}
}

// urlSetting is an http(s) URL setting; empty resets it.
func urlSetting(key, help, env string, field func(*config.Config) *string) setting {
	s := textSetting(key, help, env, false, field)
	s.parse = func(c *config.Config, value string) error {
		value = strings.TrimSpace(value)
		if value != "" && !strings.HasPrefix(value, "http://") && !strings.HasPrefix(value, "https://") {
			return fmt.Errorf("want a URL starting with http:// or https://, got %q", value)
		}
		*field(c) = strings.TrimRight(value, "/")
		return nil
	}
	return s
}
