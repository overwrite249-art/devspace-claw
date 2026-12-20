package workspace

import (
	"fmt"
	"path/filepath"
	"sync/atomic"
)

// Protected is one of the server's own files or folders: its configuration
// (the token, the roots), its state (the chat log, workspace ids) or its tunnel
// credentials. A root may well contain them, a parent folder of the install for
// one, and the file tools must still never reach them: reading one hands over
// the token or the tunnel, and writing config.json widens the roots, which the
// server reloads while it runs.
type Protected struct {
	Path string // absolute; a folder protects everything under it
	What string // what it is, for the refusal: "configuration folder"
}

// protected is the list in force, each Path resolved through its symlinks.
// It belongs to the process, like the files it names, so it is kept here,
// where every path the tools touch is resolved.
var protected atomic.Pointer[[]Protected]

// SetProtected replaces the protected list and returns a function that puts
// the previous one back (for tests). Empty paths are ignored.
func SetProtected(list []Protected) (restore func()) {
	resolved := make([]Protected, 0, len(list))
	for _, p := range list {
		if p.Path == "" {
			continue
		}
		physical, err := physicalPath(p.Path)
		if err != nil {
			physical = filepath.Clean(p.Path)
		}
		resolved = append(resolved, Protected{Path: physical, What: p.What})
	}
	previous := protected.Swap(&resolved)
	return func() { protected.Store(previous) }
}

// protectedAt is the protected entry that physical (a path already resolved
// through its symlinks) is, or lies under.
func protectedAt(physical string) (Protected, bool) {
	list := protected.Load()
	if list == nil {
		return Protected{}, false
	}
	for _, p := range *list {
		if IsPathInsideRoot(physical, p.Path) {
			return p, true
		}
	}
	return Protected{}, false
}

// refuseProtected is the error for a path that reaches a protected entry, or
// nil. It resolves the path itself, so a symlink to the config folder is
// caught as well.
func refuseProtected(inputPath, resolved string) error {
	physical, err := physicalPath(resolved)
	if err != nil {
		return err
	}
	if p, ok := protectedAt(physical); ok {
		return fmt.Errorf("path %s is in the server's own %s (%s), which the file tools never read or change; "+
			"settings are changed with 'mcp-coder config' on that machine", inputPath, p.What, p.Path)
	}
	return nil
}

// IsProtected reports whether path is, or lies under, one of the server's own
// files (see Protected), resolving its symlinks first. Walkers that do not go
// through WalkWorkspace call it for each entry they would report or enter.
func IsProtected(path string) bool {
	physical, err := physicalPath(path)
	if err != nil {
		physical = filepath.Clean(path)
	}
	_, ok := protectedAt(physical)
	return ok
}

// ProtectedUnder lists the protected entries at or below dir, as paths
// relative to dir with forward slashes, for engines that take excludes
// (rg --glob '!<rel>', fd --exclude <rel>). dir is resolved through its
// symlinks first. A protected entry that holds dir itself gives ".".
func ProtectedUnder(dir string) []string {
	list := protected.Load()
	if list == nil {
		return nil
	}
	physical, err := physicalPath(dir)
	if err != nil {
		physical = filepath.Clean(dir)
	}
	var under []string
	for _, p := range *list {
		switch {
		case IsPathInsideRoot(physical, p.Path):
			return []string{"."}
		case IsPathInsideRoot(p.Path, physical):
			if rel, err := filepath.Rel(physical, p.Path); err == nil {
				under = append(under, filepath.ToSlash(rel))
			}
		}
	}
	return under
}
