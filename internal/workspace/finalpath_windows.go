//go:build windows

package workspace

import (
	"io/fs"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

// volumeNameDOS asks GetFinalPathNameByHandle for a drive-letter path
// (VOLUME_NAME_DOS, which x/sys does not name).
const volumeNameDOS = 0x0

// finalPath is where path leads once Windows has followed every reparse
// point in it: symlinks, and the junctions and mount points that
// filepath.EvalSymlinks has left alone since Go 1.23 (TODO #65). It opens the
// path (a folder too: FILE_FLAG_BACKUP_SEMANTICS) and asks the handle for its
// name. A path whose target is missing answers a not-exist error.
func finalPath(path string) (string, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", &os.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := windows.CreateFile(name, 0,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer func() { _ = windows.CloseHandle(h) }()
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), volumeNameDOS)
		if err != nil {
			return "", &os.PathError{Op: "resolve", Path: path, Err: err}
		}
		if int(n) < len(buf) {
			return dosPath(windows.UTF16ToString(buf[:n])), nil
		}
		buf = make([]uint16, n+1)
	}
}

// dosPath drops the \\?\ prefix GetFinalPathNameByHandle puts on its answer:
// \\?\C:\x is C:\x, and \\?\UNC\server\share is \\server\share.
func dosPath(p string) string {
	if rest, ok := strings.CutPrefix(p, `\\?\UNC\`); ok {
		return `\\` + rest
	}
	return strings.TrimPrefix(p, `\\?\`)
}

// isLink reports whether a Lstat result is a link to follow by hand: a
// symlink, or a junction or mount point, which Lstat reports as irregular.
func isLink(mode fs.FileMode) bool {
	return mode&(os.ModeSymlink|os.ModeIrregular) != 0
}
