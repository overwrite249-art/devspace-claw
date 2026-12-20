package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// FileName is the configuration file inside the config folder.
const FileName = "config.json"

var utf8BOM = []byte{0xef, 0xbb, 0xbf}

// FilePath is the configuration file inside dir.
func FilePath(dir string) string {
	return filepath.Join(dir, FileName)
}

// LoadStored reads the file in dir over the defaults, without the environment,
// so that saving cannot bake a temporary environment variable into the file.
// A missing file gives the defaults. One that cannot be read or parsed is an
// error: the defaults saved back would replace the token, roots and tunnel the
// user wrote with nothing.
func LoadStored(dir string) (*Config, error) {
	cfg := DefaultConfig()
	path := FilePath(dir)
	data, err := readConfigFile(path)
	if err != nil {
		return nil, err
	}
	if data != nil {
		if err := json.Unmarshal(data, cfg); err != nil {
			return nil, parseError(path, data, err)
		}
	}
	cfg.ConfigDir = dir
	return cfg, nil
}

// Save writes the configuration to its folder atomically: a temporary file
// renamed over the old one, so an interrupted write never leaves unreadable
// JSON behind.
func Save(cfg *Config) error {
	if err := os.MkdirAll(cfg.ConfigDir, 0o700); err != nil {
		return fmt.Errorf("create config folder: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("encode configuration: %w", err)
	}
	data = append(data, '\n')

	temp, err := os.CreateTemp(cfg.ConfigDir, "config-*.json")
	if err != nil {
		return fmt.Errorf("create temporary file: %w", err)
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()

	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write temporary file: %w", err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("flush temporary file: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close temporary file: %w", err)
	}
	if err := os.Chmod(tempName, 0o600); err != nil {
		return fmt.Errorf("set permissions: %w", err)
	}
	path := FilePath(cfg.ConfigDir)
	if err := os.Rename(tempName, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}

// SaveRoots stores roots as the allowed roots in dir's file and leaves its
// other settings as they are.
func SaveRoots(dir string, roots []string) error {
	cfg, err := LoadStored(dir)
	if err != nil {
		return err
	}
	cfg.AllowedRoots = append([]string{}, roots...)
	return Save(cfg)
}

// StoredRoots is the allowed roots as dir's file holds them; nil when the file
// is missing or names none.
func StoredRoots(dir string) ([]string, error) {
	data, err := os.ReadFile(FilePath(dir))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read %s: %w", FilePath(dir), err)
	}
	var file struct {
		AllowedRoots []string `json:"allowedRoots"`
	}
	if err := json.Unmarshal(bytes.TrimPrefix(data, utf8BOM), &file); err != nil {
		return nil, fmt.Errorf("parse %s: %w", FilePath(dir), err)
	}
	return file.AllowedRoots, nil
}
