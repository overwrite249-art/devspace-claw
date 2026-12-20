package chatauth

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// The password's hash and the TOTP secret live in files of their own in the
// config folder, which no file tool may read (the server's own files). The
// server reads them again when they change, so a password set at the terminal
// works without a restart and ends the sessions of the one before.
const (
	PasswordFile = "chat-password"
	TOTPFile     = "chat-totp"
)

// Secrets reads the chat's secrets from the config folder. Safe for
// concurrent use.
type Secrets struct {
	dir      string
	mu       sync.Mutex
	password cachedFile
	totp     cachedFile
	// changed hears a secret that changed after it was first read.
	changed func(name string, set bool)
}

// cachedFile is a secret as last read, with what its file looked like then.
type cachedFile struct {
	read  bool
	mod   time.Time
	size  int64
	value string
}

// NewSecrets reads from the config folder dir.
func NewSecrets(dir string) *Secrets {
	return &Secrets{dir: dir}
}

// OnChange has changed told when a secret's file changes after it was first
// read (set false when it went), outside the lock. The tools cannot read the
// config folder, but an agent's bash can write it: a password nobody at the
// PC set must not go unnoticed (Dionysus #353).
func (s *Secrets) OnChange(changed func(name string, set bool)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.changed = changed
}

// Password is the stored hash; false when none is set, and signing in from
// outside is off.
func (s *Secrets) Password() (string, bool) {
	return s.read(&s.password, PasswordFile)
}

// TOTP is the stored secret; false when no code is asked.
func (s *Secrets) TOTP() (string, bool) {
	return s.read(&s.totp, TOTPFile)
}

func (s *Secrets) read(c *cachedFile, name string) (string, bool) {
	s.mu.Lock()
	value, changed := s.refreshLocked(c, name)
	tell := s.changed
	s.mu.Unlock()
	if changed && tell != nil {
		tell(name, value != "")
	}
	return value, value != ""
}

// refreshLocked reads the file again if it changed, a missing one as empty,
// and reports whether its value did since it was last read.
func (s *Secrets) refreshLocked(c *cachedFile, name string) (string, bool) {
	path := filepath.Join(s.dir, name)
	var (
		mod  time.Time
		size int64 = -1
	)
	info, err := os.Stat(path)
	if err == nil {
		mod, size = info.ModTime(), info.Size()
	}
	if c.read && mod.Equal(c.mod) && size == c.size {
		return c.value, false
	}
	value := ""
	if err == nil {
		if data, err := os.ReadFile(path); err == nil {
			value = strings.TrimSpace(string(data))
		}
	}
	changed := c.read && value != c.value
	*c = cachedFile{read: true, mod: mod, size: size, value: value}
	return value, changed
}

// SaveSecret writes value to the file name in the config folder dir, readable
// by this user only, atomically.
func SaveSecret(dir, name, value string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create the config folder: %w", err)
	}
	if err := privateDir(dir); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, name+"-*")
	if err != nil {
		return fmt.Errorf("create a temporary file: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	if _, err := temp.WriteString(value + "\n"); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", name, err)
	}
	if err := privateFile(temp.Name()); err != nil {
		return fmt.Errorf("set %s's permissions: %w", name, err)
	}
	if err := os.Rename(temp.Name(), filepath.Join(dir, name)); err != nil {
		return fmt.Errorf("replace %s: %w", name, err)
	}
	return nil
}

// RemoveSecret deletes the file name in dir; one that is not there is fine.
func RemoveSecret(dir, name string) error {
	if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove %s: %w", name, err)
	}
	return nil
}
