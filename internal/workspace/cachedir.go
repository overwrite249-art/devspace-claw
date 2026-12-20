package workspace

import (
	"os"
	"path/filepath"
)

// CacheDirTag is the file that marks a folder as a cache (bford.info/cachedir):
// Cargo puts one in every target folder, whatever CARGO_TARGET_DIR names it,
// and other build tools do the same. Walks that skip build folders skip a
// folder holding one, since a name list cannot know target-core is one.
const CacheDirTag = "CACHEDIR.TAG"

// IsCacheDir reports whether dir holds a CACHEDIR.TAG. Its presence is the
// test, not its signature line, which is how fd's --ignore-contain prunes
// too: the fast path and the native walk must agree on every folder.
func IsCacheDir(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, CacheDirTag))
	return err == nil && !info.IsDir()
}
