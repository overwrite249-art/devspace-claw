//go:build windows

package tools

import "os"

// copyOwnership is a no-op on Windows: the replacement takes the directory's
// inherited ACL, as any new file there does.
func copyOwnership(string, os.FileInfo) {}

// copyACL is a no-op on Windows; see copyOwnership.
func copyACL(_, _ string) error { return nil }
