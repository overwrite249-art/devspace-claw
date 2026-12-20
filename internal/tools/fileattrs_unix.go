//go:build !windows

package tools

import (
	"os"
	"syscall"
)

// copyOwnership gives path the owner and group in info. Without the right to
// give a file away it keeps at least the group, which any member may set.
func copyOwnership(path string, info os.FileInfo) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return
	}
	if os.Chown(path, int(st.Uid), int(st.Gid)) != nil {
		_ = os.Chown(path, -1, int(st.Gid))
	}
}
