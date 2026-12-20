// Package telegram is a small client for the Telegram Bot API: the long poll
// for updates, sending text, the typing indicator and downloading a photo.
// It holds no state of its own; the server's bridge (internal/server) decides
// who may talk and where the messages go.
package telegram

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
	"unicode/utf8"
)

// DefaultAPI is the Bot API's base address.
const DefaultAPI = "https://api.telegram.org"

// MaxText is the longest text one Telegram message holds.
const MaxText = 4096

// Client talks to one bot.
type Client struct {
	token string
	api   string
	http  *http.Client
}

// New returns a client for the bot with token. api is the Bot API base
// ("" is DefaultAPI), which a test points at its own server.
func New(token, api string) *Client {
	if api == "" {
		api = DefaultAPI
	}
	return &Client{token: strings.TrimSpace(token), api: strings.TrimRight(api, "/"), http: &http.Client{Timeout: 75 * time.Second}}
}

// User is a Telegram account.
type User struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	FirstName string `json:"first_name"`
	Username  string `json:"username"`
}

// Chat is where a message was sent.
type Chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

// PhotoSize is one size of a photo.
type PhotoSize struct {
	FileID   string `json:"file_id"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	FileSize int    `json:"file_size"`
}

// Document is a file sent as a file.
type Document struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	MimeType string `json:"mime_type"`
	FileSize int    `json:"file_size"`
}

// Media is a voice note, audio, video, round video, GIF or sticker: what the
// bridge needs to say about one.
type Media struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	Duration int    `json:"duration"`
	FileSize int    `json:"file_size"`
	Emoji    string `json:"emoji"`
}

// Message is an incoming message.
type Message struct {
	MessageID int64       `json:"message_id"`
	From      *User       `json:"from"`
	Chat      Chat        `json:"chat"`
	Date      int64       `json:"date"`
	Text      string      `json:"text"`
	Caption   string      `json:"caption"`
	Photo     []PhotoSize `json:"photo"`
	Document  *Document   `json:"document"`
	Voice     *Media      `json:"voice"`
	Audio     *Media      `json:"audio"`
	Video     *Media      `json:"video"`
	VideoNote *Media      `json:"video_note"`
	Animation *Media      `json:"animation"`
	Sticker   *Media      `json:"sticker"`
	// ReplyTo is the message this one answers, when it is a reply.
	ReplyTo *Message `json:"reply_to_message"`
}

// Update is one event from getUpdates.
type Update struct {
	UpdateID        int64            `json:"update_id"`
	Message         *Message         `json:"message"`
	EditedMessage   *Message         `json:"edited_message"`
	MessageReaction *ReactionUpdated `json:"message_reaction"`
}

// Reaction is one reaction on a message: an emoji, a custom emoji or a paid star.
type Reaction struct {
	Type          string `json:"type"`
	Emoji         string `json:"emoji"`
	CustomEmojiID string `json:"custom_emoji_id"`
}

// ReactionUpdated is a user changing their reaction on a message.
type ReactionUpdated struct {
	Chat        Chat       `json:"chat"`
	MessageID   int64      `json:"message_id"`
	User        *User      `json:"user"`
	Date        int64      `json:"date"`
	OldReaction []Reaction `json:"old_reaction"`
	NewReaction []Reaction `json:"new_reaction"`
}

// Emojis writes reactions as one string ("👍🔥"; ⭐ for a paid one).
func Emojis(list []Reaction) string {
	var b strings.Builder
	for _, r := range list {
		switch r.Type {
		case "emoji":
			b.WriteString(r.Emoji)
		case "custom_emoji":
			b.WriteString("(custom emoji)")
		case "paid":
			b.WriteString("⭐")
		}
	}
	return b.String()
}

// AllowedUpdates are the updates the bridge reads: messages, their edits and reactions.
var AllowedUpdates = []string{"message", "edited_message", "message_reaction"}

// APIError is an answer with ok false.
type APIError struct {
	Method      string
	Code        int
	Description string
	RetryAfter  int
}

func (e *APIError) Error() string {
	return fmt.Sprintf("telegram %s: %d %s", e.Method, e.Code, e.Description)
}

type envelope struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

// call posts params as JSON to method and decodes the result into out.
func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	body, err := json.Marshal(params)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.api+"/bot"+c.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		// The URL holds the token: never let it reach a log.
		var uerr interface{ Unwrap() error }
		if errors.As(err, &uerr) && uerr.Unwrap() != nil {
			return fmt.Errorf("telegram %s: %w", method, uerr.Unwrap())
		}
		return fmt.Errorf("telegram %s: request failed", method)
	}
	defer resp.Body.Close()
	var env envelope
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&env); err != nil {
		return fmt.Errorf("telegram %s: HTTP %d, unreadable answer: %w", method, resp.StatusCode, err)
	}
	if !env.OK {
		return &APIError{Method: method, Code: env.ErrorCode, Description: env.Description, RetryAfter: env.Parameters.RetryAfter}
	}
	if out != nil {
		return json.Unmarshal(env.Result, out)
	}
	return nil
}

// Me is the bot's own account (getMe): a check that the token works.
func (c *Client) Me(ctx context.Context) (User, error) {
	var u User
	err := c.call(ctx, "getMe", struct{}{}, &u)
	return u, err
}

// Updates long-polls for messages after offset, waiting up to wait.
func (c *Client) Updates(ctx context.Context, offset int64, wait time.Duration) ([]Update, error) {
	var out []Update
	err := c.call(ctx, "getUpdates", map[string]any{
		"offset":          offset,
		"timeout":         int(wait / time.Second),
		"allowed_updates": AllowedUpdates,
	}, &out)
	return out, err
}

// Send sends text to a chat, split into as many messages as it needs.
func (c *Client) Send(ctx context.Context, chatID int64, text string) error {
	for _, part := range Split(text, MaxText) {
		if err := c.call(ctx, "sendMessage", map[string]any{
			"chat_id":                  chatID,
			"text":                     part,
			"disable_web_page_preview": true,
		}, nil); err != nil {
			return err
		}
	}
	return nil
}

// React sets an emoji reaction on a message ("" removes it): the bridge puts
// 👀 on what it delivered, so the user sees it arrived.
func (c *Client) React(ctx context.Context, chatID, messageID int64, emoji string) error {
	reaction := []map[string]string{}
	if emoji != "" {
		reaction = append(reaction, map[string]string{"type": "emoji", "emoji": emoji})
	}
	return c.call(ctx, "setMessageReaction", map[string]any{"chat_id": chatID, "message_id": messageID, "reaction": reaction}, nil)
}

// Typing shows "typing…" in a chat for about five seconds.
func (c *Client) Typing(ctx context.Context, chatID int64) error {
	return c.call(ctx, "sendChatAction", map[string]any{"chat_id": chatID, "action": "typing"}, nil)
}

// SetCommands sets the bot's command menu.
func (c *Client) SetCommands(ctx context.Context, commands map[string]string, order []string) error {
	list := make([]map[string]string, 0, len(order))
	for _, name := range order {
		list = append(list, map[string]string{"command": name, "description": commands[name]})
	}
	return c.call(ctx, "setMyCommands", map[string]any{"commands": list}, nil)
}

// Download fetches a file the bot received, up to limit bytes.
func (c *Client) Download(ctx context.Context, fileID string, limit int64) ([]byte, error) {
	var file struct {
		FilePath string `json:"file_path"`
		FileSize int64  `json:"file_size"`
	}
	if err := c.call(ctx, "getFile", map[string]any{"file_id": fileID}, &file); err != nil {
		return nil, err
	}
	if file.FileSize > limit {
		return nil, fmt.Errorf("the file is %d bytes; the limit is %d", file.FileSize, limit)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.api+"/file/bot"+c.token+"/"+file.FilePath, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New("telegram file download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("telegram file download: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("the file is over %d bytes", limit)
	}
	return data, nil
}

// Split cuts text into parts of at most limit bytes, at a line break where
// one is near the end, else at a space, else at a rune boundary.
func Split(text string, limit int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	var parts []string
	for len(text) > limit {
		cut := strings.LastIndex(text[:limit], "\n")
		if cut < limit/2 {
			cut = strings.LastIndex(text[:limit], " ")
		}
		if cut < limit/2 {
			cut = limit
			for cut > 0 && !utf8.RuneStart(text[cut]) {
				cut--
			}
		}
		parts = append(parts, strings.TrimSpace(text[:cut]))
		text = strings.TrimSpace(text[cut:])
	}
	if text != "" {
		parts = append(parts, text)
	}
	return parts
}
