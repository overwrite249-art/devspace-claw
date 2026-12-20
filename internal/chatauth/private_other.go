//go:build !windows

package chatauth

import (
	"fmt"
	"os"
)

// privateDir makes dir this user's alone (0700): MkdirAll's mode does not
// change a folder that was already there.
func privateDir(dir string) error {
	if info, err := os.Stat(dir); err == nil && info.Mode().Perm() == 0o700 {
		return nil
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("make %s this user's alone: %w", dir, err)
	}
	return nil
}

// ownerOnly reports whether path has no group or other permission bits.
func ownerOnly(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().Perm()&0o077 == 0
}

// privateFile makes path readable by this user only (0600).
func privateFile(path string) error {
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("make %s this user's alone: %w", path, err)
	}
	return nil
}
