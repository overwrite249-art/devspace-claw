package tools

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"mcp_coder/internal/workspace"
)

// protectedWalk is the server's own files (config, state, credentials; see
// workspace.Protected) found under one walk root. Every walker leaves them
// out: grep and glob, their engines, code_stats, ast_grep and remove.
type protectedWalk struct {
	root string
	rels map[string]bool // relative to root, forward slashes
}

// newProtectedWalk lists the protected entries under walkRoot. It fails when
// walkRoot itself lies inside one, since then the whole walk is off limits.
func newProtectedWalk(walkRoot string) (protectedWalk, error) {
	under := workspace.ProtectedUnder(walkRoot)
	if slices.Contains(under, ".") {
		return protectedWalk{}, fmt.Errorf("%s is inside the server's own files, which the file tools never read or change", walkRoot)
	}
	walk := protectedWalk{root: walkRoot}
	if len(under) > 0 {
		walk.rels = make(map[string]bool, len(under))
		for _, rel := range under {
			walk.rels[rel] = true
		}
	}
	return walk, nil
}

// empty reports whether nothing under the root is protected.
func (p protectedWalk) empty() bool { return len(p.rels) == 0 }

// coversRel reports whether rel (relative to the root, forward slashes) is a
// protected entry or lies under one.
func (p protectedWalk) coversRel(rel string) bool {
	if p.empty() {
		return false
	}
	for {
		if p.rels[rel] {
			return true
		}
		i := strings.LastIndexByte(rel, '/')
		if i < 0 {
			return false
		}
		rel = rel[:i]
	}
}

// covers is coversRel for a path under the root.
func (p protectedWalk) covers(path string) bool {
	if p.empty() {
		return false
	}
	rel, err := filepath.Rel(p.root, path)
	if err != nil {
		return false
	}
	return p.coversRel(filepath.ToSlash(rel))
}

// list returns the protected entries, relative to the root, sorted.
func (p protectedWalk) list() []string {
	rels := make([]string, 0, len(p.rels))
	for rel := range p.rels {
		rels = append(rels, rel)
	}
	slices.Sort(rels)
	return rels
}

// excludeGlobs renders the entries as anchored gitignore-style excludes for
// ripgrep and ast-grep, which anchor a leading / at their working directory;
// prefix is the walk root relative to that directory ("" when it is the same).
func (p protectedWalk) excludeGlobs(prefix string) []string {
	globs := make([]string, 0, len(p.rels))
	for _, rel := range p.list() {
		if prefix != "" && prefix != "." {
			rel = strings.TrimSuffix(prefix, "/") + "/" + rel
		}
		globs = append(globs, "!/"+escapeGlob(rel))
	}
	return globs
}

// escapeGlob makes a path match only itself. Backslash escapes are not
// available on Windows, where those characters are rare in these paths.
func escapeGlob(path string) string {
	if runtime.GOOS == "windows" {
		return path
	}
	var b strings.Builder
	for _, r := range path {
		if strings.ContainsRune("*?[]{}!\\", r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
