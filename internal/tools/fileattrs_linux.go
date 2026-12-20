//go:build linux

package tools

import (
	"errors"
	"fmt"
	"syscall"
)

// aclAccessXattr holds a file's POSIX access ACL on Linux.
const aclAccessXattr = "system.posix_acl_access"

// copyACL gives to the access ACL of from, or none when from has none (a
// temporary file can inherit one from the directory's default ACL).
func copyACL(from, to string) error {
	size, err := syscall.Getxattr(from, aclAccessXattr, nil)
	if err == nil && size > 0 {
		buf := make([]byte, size)
		n, err := syscall.Getxattr(from, aclAccessXattr, buf)
		if err != nil {
			return fmt.Errorf("reading the ACL: %w", err)
		}
		if err := syscall.Setxattr(to, aclAccessXattr, buf[:n], 0); err != nil {
			return fmt.Errorf("setting the ACL: %w", err)
		}
		return nil
	}
	if err != nil && !errors.Is(err, syscall.ENODATA) && !errors.Is(err, syscall.ENOTSUP) {
		return fmt.Errorf("reading the ACL: %w", err)
	}
	_ = syscall.Removexattr(to, aclAccessXattr)
	return nil
}
