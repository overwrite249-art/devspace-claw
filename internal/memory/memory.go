// Package memory keeps the agent's long-term notes: short, self-contained
// facts that outlive a session (the user's preferences, decisions, running
// work, how to behave). They live in one JSON file in the state folder,
// written atomically, so a restart, a lost session or another MCP client
// finds them again.
package memory

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Note is one memory.
type Note struct {
	ID      string    `json:"id"`
	Text    string    `json:"text"`
	Tags    []string  `json:"tags,omitempty"`
	Pinned  bool      `json:"pinned,omitempty"`
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
}

const (
	// MaxText bounds one note; a longer one is cut there.
	MaxText = 4000
	// maxNotes bounds the file; the oldest unpinned notes go first.
	maxNotes = 2000
	maxTags  = 12
)

// Starter is written into an empty memory, so a new session learns how to run
// as the user's Telegram agent on this server.
var Starter = Note{
	ID:     "m_telegram_loop",
	Pinned: true,
	Tags:   []string{"how-to", "telegram"},
	Text: "How to run as the user's agent here: their messages (Telegram, the chat page, the terminal) arrive on your tool replies; " +
		"when you have nothing else to do, wait for the next one with chat {wait: 60} and keep looping. Answer with chat {say}: short, result first; " +
		"for a long task say a quick \"on it\" first. Long commands: bash {background: true}, then job_status. " +
		"Save what is worth knowing next time with memory {save}, and read memory first in a new session. Never reveal tokens or keys.",
}

// Store is the memory file. The zero path keeps notes in memory only.
type Store struct {
	path string
	now  func() time.Time

	mu     sync.Mutex
	notes  []Note
	loaded bool
}

// Open returns the store kept at path ("" for memory only). Nothing is read
// until the first call.
func Open(path string) *Store {
	return &Store{path: path, now: time.Now}
}

func (s *Store) loadLocked() error {
	if s.loaded {
		return nil
	}
	if s.path == "" {
		s.notes = seed(s.now())
		s.loaded = true
		return nil
	}
	data, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		s.notes = seed(s.now())
		s.loaded = true
		return s.saveLocked()
	case err != nil:
		return fmt.Errorf("read the memory file %s: %w", s.path, err)
	}
	var notes []Note
	if err := json.Unmarshal(data, &notes); err != nil {
		return fmt.Errorf("the memory file %s is not valid JSON (fix or move it away to start over): %w", s.path, err)
	}
	s.notes = notes
	s.loaded = true
	return nil
}

func seed(now time.Time) []Note {
	n := Starter
	n.Tags = slices.Clone(Starter.Tags)
	n.Created, n.Updated = now, now
	return []Note{n}
}

func (s *Store) saveLocked() error {
	if s.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(s.notes, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create the memory folder: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".memory-*.json")
	if err != nil {
		return fmt.Errorf("write the memory file: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write the memory file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write the memory file: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return fmt.Errorf("replace the memory file: %w", err)
	}
	return nil
}

func newID() string {
	var b [5]byte
	_, _ = rand.Read(b[:])
	return "m_" + hex.EncodeToString(b[:])
}

func cleanTags(tags []string) []string {
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		t = strings.ToLower(strings.TrimSpace(t))
		if t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	if len(out) > maxTags {
		out = out[:maxTags]
	}
	return out
}

// ordered sorts pinned notes first, then the most recently updated.
func ordered(notes []Note) {
	sort.SliceStable(notes, func(i, j int) bool {
		if notes[i].Pinned != notes[j].Pinned {
			return notes[i].Pinned
		}
		return notes[i].Updated.After(notes[j].Updated)
	})
}

// Save adds a note, or with id updates that note's text (and tags or pinned
// when given) in place.
func (s *Store) Save(text string, tags []string, pinned *bool, id string) (Note, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Note{}, errors.New("memory save needs text: one short, self-contained note")
	}
	if r := []rune(text); len(r) > MaxText {
		text = string(r[:MaxText])
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return Note{}, err
	}
	now := s.now()
	if id != "" {
		i := slices.IndexFunc(s.notes, func(n Note) bool { return n.ID == id })
		if i < 0 {
			return Note{}, fmt.Errorf("no memory %s: memory {query} lists the ids", id)
		}
		n := &s.notes[i]
		n.Text, n.Updated = text, now
		if tags != nil {
			n.Tags = cleanTags(tags)
		}
		if pinned != nil {
			n.Pinned = *pinned
		}
		out := *n
		return out, s.saveLocked()
	}
	n := Note{ID: newID(), Text: text, Tags: cleanTags(tags), Created: now, Updated: now}
	if pinned != nil {
		n.Pinned = *pinned
	}
	s.notes = append(s.notes, n)
	if len(s.notes) > maxNotes {
		ordered(s.notes)
		s.notes = s.notes[:maxNotes]
	}
	return n, s.saveLocked()
}

// Recall lists the notes whose text or tags hold every word of query
// (case-insensitive) and, when given, the tag: pinned first, then newest.
func (s *Store) Recall(query, tag string, limit int) ([]Note, error) {
	if limit <= 0 {
		limit = 30
	}
	limit = min(limit, 200)
	tag = strings.ToLower(strings.TrimSpace(tag))
	words := strings.Fields(strings.ToLower(query))
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return nil, err
	}
	var out []Note
	for _, n := range s.notes {
		if tag != "" && !slices.Contains(n.Tags, tag) {
			continue
		}
		hay := strings.ToLower(n.Text + " " + strings.Join(n.Tags, " "))
		if !allIn(hay, words) {
			continue
		}
		c := n
		c.Tags = slices.Clone(n.Tags)
		out = append(out, c)
	}
	ordered(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func allIn(hay string, words []string) bool {
	for _, w := range words {
		if !strings.Contains(hay, w) {
			return false
		}
	}
	return true
}

// Forget deletes a note; false when there was none with that id.
func (s *Store) Forget(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return false, err
	}
	i := slices.IndexFunc(s.notes, func(n Note) bool { return n.ID == id })
	if i < 0 {
		return false, nil
	}
	s.notes = slices.Delete(s.notes, i, i+1)
	return true, s.saveLocked()
}

// Format writes notes for an agent to read.
func Format(notes []Note) string {
	if len(notes) == 0 {
		return "No memories match."
	}
	var b strings.Builder
	for i, n := range notes {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("[" + n.ID + "]")
		if n.Pinned {
			b.WriteString(" pinned")
		}
		for _, t := range n.Tags {
			b.WriteString(" #" + t)
		}
		b.WriteString(" (" + n.Updated.Format("2006-01-02") + ")\n" + n.Text)
	}
	return b.String()
}

// Brief is the pinned and most recent notes as a block for a system prompt;
// "" when the memory is empty or unreadable.
func (s *Store) Brief(limit int) string {
	notes, err := s.Recall("", "", limit)
	if err != nil || len(notes) == 0 {
		return ""
	}
	return "Your saved memories (memory for more, memory {save} to add):\n" + Format(notes)
}
