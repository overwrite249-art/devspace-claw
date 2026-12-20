package tools

import (
	"context"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"mcp_coder/internal/workspace"
)

// cacheFolders answers whether a path lies in a cache folder (a folder holding
// a CACHEDIR.TAG, workspace.IsCacheDir) below a walk root, remembering each
// folder it looked at. The walk root itself is never one: a caller who scopes
// a search to a cache folder means to search it.
type cacheFolders struct {
	root string
	memo map[string]bool
}

func newCacheFolders(root string) *cacheFolders {
	return &cacheFolders{root: root, memo: map[string]bool{}}
}

// isCache reports whether dir, below the root, is a cache folder.
func (c *cacheFolders) isCache(dir string) bool {
	if dir == c.root {
		return false
	}
	cached, ok := c.memo[dir]
	if !ok {
		cached = workspace.IsCacheDir(dir)
		c.memo[dir] = cached
	}
	return cached
}

// holds reports whether path lies inside a cache folder below the root.
func (c *cacheFolders) holds(path string) bool {
	rel, err := filepath.Rel(c.root, filepath.Dir(path))
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return false
	}
	dir := c.root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		dir = filepath.Join(dir, part)
		if c.isCache(dir) {
			return true
		}
	}
	return false
}

// Bounds on the folder-only scan that finds cache folders for ripgrep, which
// cannot skip them itself. Past them, results are still filtered (holds), the
// search is only slower.
const (
	maxCacheScanDirs = 20000
	cacheScanBudget  = 2 * time.Second
)

// findCacheFolders lists the cache folders under root, relative with forward
// slashes, walking folders only and never into a skipped or cache folder.
func findCacheFolders(ctx context.Context, root string) []string {
	var found []string
	start := time.Now()
	dirs := 0
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return nil
		}
		dirs++
		if ctx.Err() != nil || dirs > maxCacheScanDirs || time.Since(start) > cacheScanBudget {
			return filepath.SkipAll
		}
		if path == root {
			return nil
		}
		if skippedDirs[entry.Name()] {
			return filepath.SkipDir
		}
		if workspace.IsCacheDir(path) {
			if rel, relErr := filepath.Rel(root, path); relErr == nil {
				found = append(found, filepath.ToSlash(rel))
			}
			return filepath.SkipDir
		}
		return nil
	})
	return found
}
