package chatauth

import (
	"fmt"
	"os"
	"path/filepath"
)

// PrivateFile makes path this user's alone, as the chat's secrets are: for
// the server's other state files, such as the build queue's learned peaks
// (Apollo F18, TODO #121).
func PrivateFile(path string) error { return privateFile(path) }

// OwnerOnly reports whether path is this user's alone (on Windows a
// protected DACL of this user and SYSTEM only; elsewhere no group or other
// bits).
func OwnerOnly(path string) bool { return ownerOnly(path) }

// WritePrivate writes data to path atomically, the file this user's alone
// before it gets its name: a temporary file in the same folder, made private,
// then renamed, so the content never sits under an inherited ACL (Iris F3,
// TODO #1006). The folder is made private too.
func WritePrivate(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	if err := privateDir(dir); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, filepath.Base(path)+"-*")
	if err != nil {
		return fmt.Errorf("create a temporary file: %w", err)
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	// Private while still empty: nothing is written under the inherited ACL.
	if err := privateFile(temp.Name()); err != nil {
		_ = temp.Close()
		return fmt.Errorf("set %s's permissions: %w", filepath.Base(path), err)
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}
