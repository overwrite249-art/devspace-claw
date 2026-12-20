// Package agent is the built-in agent: a language model that answers the
// user's chat messages by itself, using the tools of one MCP server. It is
// what OpenClaw does for a model, a personal assistant you message, here with
// this server's sandboxed workspace (files, shell, background jobs, TODO list)
// as its hands.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Turn is one entry of the conversation, provider-neutral.
type Turn struct {
	// Role is user, assistant or tool.
	Role string `json:"role"`
	// Text is what was said; for a tool turn, the tool's answer.
	Text string `json:"text,omitempty"`
	// Calls are the tools an assistant turn called.
	Calls []Call `json:"calls,omitempty"`
	// CallID and Name name the call a tool turn answers.
	CallID string `json:"callId,omitempty"`
	Name   string `json:"name,omitempty"`
	// IsError marks a tool answer that is an error.
	IsError bool `json:"isError,omitempty"`
}

// Call is one tool call the model asked for.
type Call struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// ToolSpec is a tool as offered to the model.
type ToolSpec struct {
	Name        string
	Description string
	Schema      json.RawMessage
}

// Reply is one model answer: text, tool calls or both.
type Reply struct {
	Text  string
	Calls []Call
}

// Model is a chat model that can call tools.
type Model interface {
	Complete(ctx context.Context, system string, turns []Turn, tools []ToolSpec) (Reply, error)
}

// httpModel holds what both providers share.
type httpModel struct {
	base   string
	key    string
	model  string
	client *http.Client
}

func (m httpModel) post(ctx context.Context, url string, headers map[string]string, body any, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return fmt.Errorf("model request: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return fmt.Errorf("model answer: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("model API answered HTTP %d: %s", resp.StatusCode, clip(string(raw), 600))
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("model answer is not JSON: %w", err)
	}
	return nil
}

// NewModel returns the model a provider name stands for.
func NewModel(provider, base, key, model string) Model {
	h := httpModel{base: strings.TrimRight(base, "/"), key: key, model: model, client: &http.Client{Timeout: 10 * time.Minute}}
	if provider == "anthropic" {
		if h.base == "" {
			h.base = "https://api.anthropic.com"
		}
		return anthropicModel{h}
	}
	if h.base == "" {
		h.base = "https://api.openai.com/v1"
	}
	return openAIModel{h}
}

// openAIModel speaks /chat/completions.
type openAIModel struct{ httpModel }

func (m openAIModel) Complete(ctx context.Context, system string, turns []Turn, tools []ToolSpec) (Reply, error) {
	msgs := []map[string]any{{"role": "system", "content": system}}
	for _, t := range turns {
		switch t.Role {
		case "user":
			msgs = append(msgs, map[string]any{"role": "user", "content": t.Text})
		case "assistant":
			msg := map[string]any{"role": "assistant", "content": t.Text}
			if len(t.Calls) > 0 {
				var calls []map[string]any
				for _, c := range t.Calls {
					calls = append(calls, map[string]any{"id": c.ID, "type": "function",
						"function": map[string]any{"name": c.Name, "arguments": string(argsOrEmpty(c.Arguments))}})
				}
				msg["tool_calls"] = calls
			}
			msgs = append(msgs, msg)
		case "tool":
			msgs = append(msgs, map[string]any{"role": "tool", "tool_call_id": t.CallID, "content": t.Text})
		}
	}
	body := map[string]any{"model": m.model, "messages": msgs}
	if len(tools) > 0 {
		var defs []map[string]any
		for _, tool := range tools {
			defs = append(defs, map[string]any{"type": "function", "function": map[string]any{
				"name": tool.Name, "description": tool.Description, "parameters": schemaOrObject(tool.Schema)}})
		}
		body["tools"] = defs
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content   *string `json:"content"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	headers := map[string]string{}
	if m.key != "" {
		headers["Authorization"] = "Bearer " + m.key
	}
	if err := m.post(ctx, m.base+"/chat/completions", headers, body, &out); err != nil {
		return Reply{}, err
	}
	if len(out.Choices) == 0 {
		return Reply{}, errors.New("the model answered with no choices")
	}
	var r Reply
	msg := out.Choices[0].Message
	if msg.Content != nil {
		r.Text = *msg.Content
	}
	for i, c := range msg.ToolCalls {
		id := c.ID
		if id == "" {
			id = fmt.Sprintf("call_%d", i)
		}
		r.Calls = append(r.Calls, Call{ID: id, Name: c.Function.Name, Arguments: json.RawMessage(argsOrEmpty([]byte(c.Function.Arguments)))})
	}
	return r, nil
}

// anthropicModel speaks /v1/messages.
type anthropicModel struct{ httpModel }

func (m anthropicModel) Complete(ctx context.Context, system string, turns []Turn, tools []ToolSpec) (Reply, error) {
	var msgs []map[string]any
	// Consecutive tool answers go back as one user message of results.
	var results []map[string]any
	flush := func() {
		if len(results) > 0 {
			msgs = append(msgs, map[string]any{"role": "user", "content": results})
			results = nil
		}
	}
	for _, t := range turns {
		switch t.Role {
		case "user":
			flush()
			msgs = append(msgs, map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": nonEmpty(t.Text)}}})
		case "assistant":
			flush()
			var blocks []map[string]any
			if strings.TrimSpace(t.Text) != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": t.Text})
			}
			for _, c := range t.Calls {
				var input any = map[string]any{}
				if len(c.Arguments) > 0 {
					_ = json.Unmarshal(c.Arguments, &input)
				}
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": c.ID, "name": c.Name, "input": input})
			}
			if len(blocks) == 0 {
				blocks = append(blocks, map[string]any{"type": "text", "text": "(no answer)"})
			}
			msgs = append(msgs, map[string]any{"role": "assistant", "content": blocks})
		case "tool":
			results = append(results, map[string]any{"type": "tool_result", "tool_use_id": t.CallID,
				"content": nonEmpty(t.Text), "is_error": t.IsError})
		}
	}
	flush()
	body := map[string]any{"model": m.model, "max_tokens": 8192, "system": system, "messages": msgs}
	if len(tools) > 0 {
		var defs []map[string]any
		for _, tool := range tools {
			defs = append(defs, map[string]any{"name": tool.Name, "description": tool.Description, "input_schema": schemaOrObject(tool.Schema)})
		}
		body["tools"] = defs
	}
	var out struct {
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
	}
	headers := map[string]string{"anthropic-version": "2023-06-01"}
	if m.key != "" {
		headers["x-api-key"] = m.key
	}
	if err := m.post(ctx, m.base+"/v1/messages", headers, body, &out); err != nil {
		return Reply{}, err
	}
	var r Reply
	var text []string
	for _, b := range out.Content {
		switch b.Type {
		case "text":
			text = append(text, b.Text)
		case "tool_use":
			r.Calls = append(r.Calls, Call{ID: b.ID, Name: b.Name, Arguments: json.RawMessage(argsOrEmpty(b.Input))})
		}
	}
	r.Text = strings.Join(text, "\n")
	return r, nil
}

func argsOrEmpty(raw []byte) []byte {
	if len(bytes.TrimSpace(raw)) == 0 {
		return []byte("{}")
	}
	return raw
}

func schemaOrObject(raw json.RawMessage) any {
	var schema map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &schema) != nil || schema == nil {
		return map[string]any{"type": "object", "properties": map[string]any{}}
	}
	if _, ok := schema["type"]; !ok {
		schema["type"] = "object"
	}
	return schema
}

func nonEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "(empty)"
	}
	return s
}

// clip cuts s to n bytes with a marker.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut] + fmt.Sprintf("… [%d more bytes]", len(s)-cut)
}
