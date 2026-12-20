package chat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// LegacyHintDir is where the hint inbox that chat replaced kept its notes.
func LegacyHintDir() string {
	if dir := strings.TrimSpace(os.Getenv("MCP_CODER_HINT_DIR")); dir != "" {
		return dir
	}
	if dir := strings.TrimSpace(os.Getenv("MCP_CODER_STATE_DIR")); dir != "" {
		return filepath.Join(dir, "hints")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".mcp-coder", "hints")
	}
	return ""
}

// ImportHints moves notes still waiting in the old hint inbox into the chat as
// user messages, oldest first, and reports how many it moved. A note is moved
// to the inbox's consumed folder once posted, so a second run finds nothing.
func (s *Store) ImportHints(dir string) int {
	if strings.TrimSpace(dir) == "" {
		return 0
	}
	pending := filepath.Join(dir, "pending")
	entries, err := os.ReadDir(pending)
	if err != nil {
		return 0
	}
	type hint struct {
		name string
		Text string    `json:"text"`
		At   time.Time `json:"createdAt"`
	}
	var hints []hint
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(pending, entry.Name()))
		if err != nil {
			continue
		}
		h := hint{name: entry.Name()}
		if json.Unmarshal(data, &h) != nil || strings.TrimSpace(h.Text) == "" {
			continue
		}
		hints = append(hints, h)
	}
	sort.SliceStable(hints, func(i, j int) bool { return hints[i].At.Before(hints[j].At) })

	consumed := filepath.Join(dir, "consumed")
	_ = os.MkdirAll(consumed, 0o755)
	moved := 0
	for _, h := range hints {
		if _, err := s.PostAt(FromUser, h.Text, "hint", "", h.At); err != nil {
			continue
		}
		moved++
		if os.Rename(filepath.Join(pending, h.name), filepath.Join(consumed, h.name)) != nil {
			_ = os.Remove(filepath.Join(pending, h.name))
		}
	}
	return moved
}
