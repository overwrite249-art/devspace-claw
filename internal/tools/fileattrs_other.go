//go:build !linux && !windows

package tools

// copyACL is a no-op where POSIX ACLs are not read through xattrs.
func copyACL(_, _ string) error { return nil }
