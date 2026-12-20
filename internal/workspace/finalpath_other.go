//go:build !windows

package workspace

import (
	"io/fs"
	"os"
)

// finalPath has nothing left to follow here: filepath.EvalSymlinks has
// resolved every link.
func finalPath(path string) (string, error) { return path, nil }

// isLink reports whether a Lstat result is a symlink.
func isLink(mode fs.FileMode) bool { return mode&os.ModeSymlink != 0 }
