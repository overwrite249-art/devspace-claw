package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// caseInsensitiveFS reports whether path comparison should ignore case.
// Windows and macOS are case insensitive by default. Linux is not, and folding
// case there would treat /srv/Docs and /srv/docs as the same directory.
var caseInsensitiveFS = runtime.GOOS == "windows" || runtime.GOOS == "darwin"

// IsPathInsideRoot reports whether targetPath is the root itself or sits
// inside it.
func IsPathInsideRoot(targetPath, root string) bool {
	cleanPath := filepath.Clean(targetPath)
	cleanRoot := filepath.Clean(root)

	if caseInsensitiveFS {
		cleanPath = strings.ToLower(cleanPath)
		cleanRoot = strings.ToLower(cleanRoot)
	}

	if cleanPath == cleanRoot {
		return true
	}

	if !strings.HasSuffix(cleanRoot, string(filepath.Separator)) {
		cleanRoot += string(filepath.Separator)
	}
	return strings.HasPrefix(cleanPath, cleanRoot)
}

// maxLinkHops bounds the dangling links physicalPath follows by hand, as the
// system bounds a chain of links.
const maxLinkHops = 40

// physicalPath resolves every symlink in the existing portion of path. If the
// final file does not exist yet, it resolves the nearest existing ancestor and
// then reapplies the missing suffix. That closes the common write escape where
// workspace/link points outside the workspace and the requested file below the
// link has not been created yet. A link whose own target is missing is
// followed too: a write through it creates that target, so taken for a missing
// file in the root it let a write land outside.
func physicalPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("make path absolute: %w", err)
	}

	probe := filepath.Clean(absolute)
	missing := make([]string, 0, 4)
	for hops := 0; ; {
		resolved, evalErr := filepath.EvalSymlinks(probe)
		if evalErr == nil {
			// On Windows a junction is still there to follow (finalPath).
			resolved, evalErr = finalPath(resolved)
		}
		if evalErr == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(evalErr) {
			return "", fmt.Errorf("resolve symlinks in %s: %w", path, evalErr)
		}
		if target, isLink, linkErr := danglingTarget(probe); linkErr != nil {
			return "", fmt.Errorf("resolve symlinks in %s: %w", path, linkErr)
		} else if isLink {
			if hops++; hops > maxLinkHops {
				return "", fmt.Errorf("resolve symlinks in %s: too many links", path)
			}
			probe = target
			continue
		}

		parent := filepath.Dir(probe)
		if parent == probe {
			return "", fmt.Errorf("resolve symlinks in %s: %w", path, evalErr)
		}
		missing = append(missing, filepath.Base(probe))
		probe = parent
	}
}

// danglingTarget is where the link at path points, when path is a link. A
// relative target is taken from the link's folder as the system finds it,
// through any link above it: joined to the folder as written, its ".." climbed
// out of a linked folder the wrong way, inside the root on paper and outside
// it on disk.
func danglingTarget(path string) (string, bool, error) {
	info, err := os.Lstat(path)
	if err != nil || !isLink(info.Mode()) {
		return "", false, nil
	}
	target, err := os.Readlink(path)
	if err != nil {
		return "", true, err
	}
	if !filepath.IsAbs(target) {
		dir, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil {
			return "", true, err
		}
		target = filepath.Join(dir, target)
	}
	return filepath.Clean(target), true, nil
}

// allowedPhysicalPath checks containment after resolving symlinks in both the
// candidate and each configured root. A configured root may itself be a
// symlink; what matters is that the target stays inside that physical root.
func allowedPhysicalPath(path string, allowedRoots []string) (bool, error) {
	physical, err := physicalPath(path)
	if err != nil {
		return false, err
	}
	for _, root := range allowedRoots {
		physicalRoot, rootErr := physicalPath(root)
		if rootErr != nil {
			return false, rootErr
		}
		if IsPathInsideRoot(physical, physicalRoot) {
			return true, nil
		}
	}
	return false, nil
}

// msysDrivePath turns a Git Bash drive path ("/c/Users/x", "/d") into the Windows form ("C:/Users/x",
// "D:/") on Windows. Without it filepath treats "/c/..." as relative to the volume-less root and
// joins it under the working directory: a write meant for C:\Users\x lands in <cwd>\c\Users\x.
func msysDrivePath(p string, windows bool) string {
	if !windows || len(p) < 2 || (p[0] != '/' && p[0] != '\\') {
		return p
	}
	d := p[1]
	if (d < 'a' || d > 'z') && (d < 'A' || d > 'Z') {
		return p
	}
	if len(p) > 2 && p[2] != '/' && p[2] != '\\' {
		return p
	}
	return strings.ToUpper(string(d)) + ":/" + strings.TrimLeft(p[2:], `/\`)
}

// backslashesSeparate reads a backslash as a path separator on every system.
// Callers write Windows paths whatever the server runs on, and on Linux
// "..\..\etc\x" used to be one odd file name inside the root rather than
// the climb it was meant as. A file whose name holds a backslash cannot be
// named through the tools; that is the price, and it is rare.
func backslashesSeparate(p string, windows bool) string {
	if windows || !strings.Contains(p, `\`) {
		return p
	}
	return strings.ReplaceAll(p, `\`, "/")
}

// ResolvePath resolves a relative or absolute path against a working directory
// and validates both its lexical and symlink-resolved locations.
func ResolvePath(inputPath, cwd string, allowedRoots []string) (string, error) {
	inputPath = backslashesSeparate(inputPath, runtime.GOOS == "windows")
	inputPath = msysDrivePath(inputPath, runtime.GOOS == "windows")
	var resolved string
	if filepath.IsAbs(inputPath) {
		resolved = filepath.Clean(inputPath)
	} else if strings.HasPrefix(inputPath, "~/") || strings.HasPrefix(inputPath, `~\`) {
		homeDir, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("cannot resolve home directory: %w", err)
		}
		resolved = filepath.Clean(filepath.Join(homeDir, inputPath[2:]))
	} else {
		resolved = filepath.Clean(filepath.Join(cwd, inputPath))
	}

	lexicallyAllowed := false
	for _, root := range allowedRoots {
		if IsPathInsideRoot(resolved, root) {
			lexicallyAllowed = true
			break
		}
	}
	if !lexicallyAllowed {
		return "", fmt.Errorf("path %s is outside allowed roots", inputPath)
	}

	physicallyAllowed, err := allowedPhysicalPath(resolved, allowedRoots)
	if err != nil {
		return "", err
	}
	if !physicallyAllowed {
		return "", fmt.Errorf("path %s resolves outside allowed roots through a symlink", inputPath)
	}
	if err := refuseProtected(inputPath, resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

// AssertAllowedPath checks that the absolute path is inside one of the allowed
// roots, including after symlink resolution.
func AssertAllowedPath(absPath string, allowedRoots []string) (string, error) {
	cleanPath := filepath.Clean(absPath)
	lexicallyAllowed := false
	for _, root := range allowedRoots {
		if IsPathInsideRoot(cleanPath, root) {
			lexicallyAllowed = true
			break
		}
	}
	if !lexicallyAllowed {
		return "", fmt.Errorf("path %s is outside allowed roots", absPath)
	}

	physicallyAllowed, err := allowedPhysicalPath(cleanPath, allowedRoots)
	if err != nil {
		return "", err
	}
	if !physicallyAllowed {
		return "", fmt.Errorf("path %s resolves outside allowed roots through a symlink", absPath)
	}
	return cleanPath, nil
}

// pathKey returns a comparison key for a path. On a filesystem that ignores
// case, two spellings of one file must collapse to the same key, otherwise
// the same file is treated as two.
func pathKey(path string) string {
	clean := filepath.Clean(path)
	if caseInsensitiveFS {
		return strings.ToLower(clean)
	}
	return clean
}

// WalkWorkspace walks a directory tree, skipping blacklisted directories.
func WalkWorkspace(root string, visitor func(path string, info os.FileInfo) error) error {
	skipDirs := map[string]bool{
		".git":             true,
		".hg":              true,
		".svn":             true,
		".mcp-coder":       true,
		".mcp-coder-state": true,
		"node_modules":     true,
		"dist":             true,
		"build":            true,
		".next":            true,
		".turbo":           true,
		".cache":           true,
	}

	// The protected list holds resolved paths; a root reached through a
	// symlink is resolved once, and each entry below it compared through it.
	physicalRoot, rootErr := physicalPath(root)
	isProtected := func(path string) bool {
		if rootErr == nil {
			if rel, err := filepath.Rel(root, path); err == nil {
				path = filepath.Join(physicalRoot, rel)
			}
		}
		_, ok := protectedAt(path)
		return ok
	}

	return filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // Skip inaccessible paths
		}

		if info.IsDir() {
			if skipDirs[info.Name()] || (path != root && IsCacheDir(path)) {
				return filepath.SkipDir
			}
			if path != root && isProtected(path) {
				return filepath.SkipDir
			}
			return nil
		}
		if isProtected(path) {
			return nil // the server's own file: see Protected
		}

		return visitor(path, info)
	})
}

// RootInfo describes one configured root. A caller that cannot see the server
// console has no other way to learn which projects are reachable, and guessing
// wastes calls on directories that are not allowed.
type RootInfo struct {
	Path         string `json:"path" jsonschema:"Absolute path of the configured root."`
	Exists       bool   `json:"exists" jsonschema:"Whether the path exists on disk right now."`
	IsGitRepo    bool   `json:"isGitRepo" jsonschema:"Whether the root is a git repository."`
	Branch       string `json:"branch,omitempty" jsonschema:"Checked out branch, or a short commit id when the repository has a detached head."`
	LastModified string `json:"lastModified,omitempty" jsonschema:"RFC 3339 timestamp of the root's own modification time."`
	IsDefault    bool   `json:"isDefault" jsonschema:"Whether this is the root that open_workspace opens for path default."`
}

// DescribeRoots inspects each configured root.
func DescribeRoots(roots []string, defaultRoot string) []RootInfo {
	infos := make([]RootInfo, 0, len(roots))
	for _, root := range roots {
		infos = append(infos, describeRoot(root, defaultRoot))
	}
	return infos
}

// describeRoot reads the branch straight from .git/HEAD rather than running
// git, so listing roots stays cheap and works when git is missing.
func describeRoot(root, defaultRoot string) RootInfo {
	clean := filepath.Clean(root)
	info := RootInfo{
		Path:      clean,
		IsDefault: pathKey(clean) == pathKey(defaultRoot),
	}

	stat, err := os.Stat(clean)
	if err != nil {
		return info
	}
	info.Exists = true
	info.LastModified = stat.ModTime().UTC().Format(time.RFC3339)

	gitPath := filepath.Join(clean, ".git")
	if _, err := os.Stat(gitPath); err != nil {
		return info
	}
	info.IsGitRepo = true

	// A worktree or submodule has a .git file pointing elsewhere, so a missing
	// HEAD here means the branch is unknown, not that this is not a repository.
	head, err := os.ReadFile(filepath.Join(gitPath, "HEAD"))
	if err != nil {
		return info
	}
	info.Branch = branchFromHead(string(head))
	return info
}

// branchFromHead extracts a branch name from the contents of .git/HEAD,
// falling back to a short commit id for a detached head.
func branchFromHead(head string) string {
	head = strings.TrimSpace(head)
	if rest, ok := strings.CutPrefix(head, "ref: refs/heads/"); ok {
		return rest
	}
	if rest, ok := strings.CutPrefix(head, "ref: "); ok {
		return rest
	}
	if len(head) > 12 {
		return head[:12]
	}
	return head
}
