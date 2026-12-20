package tools

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"mcp_coder/internal/workspace"
)

// When tokei is missing, code_stats still answers: files and lines per language
// counted here, without telling comments from code (tokei parses each language
// for that). Git's own list of tracked and new files keeps .gitignored files
// out, as tokei does; outside a repository hidden folders and skippedDirs are
// left out.

// builtinLanguages names languages by file extension.
var builtinLanguages = map[string]string{
	".go": "Go", ".rs": "Rust", ".py": "Python", ".js": "JavaScript", ".mjs": "JavaScript",
	".cjs": "JavaScript", ".jsx": "JSX", ".ts": "TypeScript", ".tsx": "TSX", ".java": "Java",
	".kt": "Kotlin", ".c": "C", ".h": "C Header", ".cc": "C++", ".cpp": "C++", ".hpp": "C++ Header",
	".cs": "C#", ".swift": "Swift", ".rb": "Ruby", ".php": "PHP", ".sh": "Shell", ".bash": "Shell",
	".ps1": "PowerShell", ".lua": "Lua", ".sql": "SQL", ".html": "HTML", ".css": "CSS",
	".scss": "Sass", ".vue": "Vue", ".svelte": "Svelte", ".slint": "Slint", ".md": "Markdown",
	".json": "JSON", ".toml": "TOML", ".yaml": "YAML", ".yml": "YAML", ".xml": "XML",
	".proto": "Protocol Buffers", ".dart": "Dart", ".zig": "Zig", ".nim": "Nim", ".m": "Objective-C",
}

// builtinStat is one language's count.
type builtinStat struct {
	language             string
	files, lines, blanks int
}

// builtinCodeStats counts the files under abs (shown as display) per language.
func builtinCodeStats(ctx context.Context, abs, display string, exclude []string, includeIgnored bool) (string, error) {
	files, err := countedFiles(ctx, abs, includeIgnored)
	if err != nil {
		return "", err
	}
	protected, err := newProtectedWalk(abs)
	if err != nil {
		return "", err
	}
	stats := map[string]*builtinStat{}
	caches := newCacheFolders(abs)
	for _, path := range files {
		rel, _ := filepath.Rel(abs, path)
		if excluded(filepath.ToSlash(rel), exclude) || protected.coversRel(filepath.ToSlash(rel)) || caches.holds(path) {
			continue
		}
		language, ok := builtinLanguages[strings.ToLower(filepath.Ext(path))]
		if !ok {
			continue
		}
		lines, blanks, err := countLines(path)
		if err != nil {
			continue
		}
		s := stats[language]
		if s == nil {
			s = &builtinStat{language: language}
			stats[language] = s
		}
		s.files++
		s.lines += lines
		s.blanks += blanks
	}
	if len(stats) == 0 {
		return fmt.Sprintf("No countable source files under %s (tokei is not installed: counted here).", display), nil
	}
	rows := make([]*builtinStat, 0, len(stats))
	total := builtinStat{language: "Total"}
	for _, s := range stats {
		rows = append(rows, s)
		total.files += s.files
		total.lines += s.lines
		total.blanks += s.blanks
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].lines != rows[j].lines {
			return rows[i].lines > rows[j].lines
		}
		return rows[i].language < rows[j].language
	})
	var b strings.Builder
	fmt.Fprintf(&b, "%-18s %7s %9s %9s %9s\n", "Language", "Files", "Lines", "Non-blank", "Blanks")
	for _, s := range append(rows, &total) {
		fmt.Fprintf(&b, "%-18s %7d %9d %9d %9d\n", s.language, s.files, s.lines, s.lines-s.blanks, s.blanks)
	}
	b.WriteString("(tokei is not installed, so these are counted here: comments are not told apart from code.)")
	return b.String(), nil
}

// countedFiles lists the files to count: git's tracked and untracked-but-not-
// ignored files when abs is in a repository (and ignored files are not
// wanted), else a walk.
func countedFiles(ctx context.Context, abs string, includeIgnored bool) ([]string, error) {
	if info, err := os.Stat(abs); err == nil && !info.IsDir() {
		return []string{abs}, nil
	}
	if !includeIgnored {
		// A copied tree's own config or hooks must not run a program: no
		// fsmonitor, hooks from nowhere, no index written, and no secrets
		// for what still runs (the workspace's git, TODO #201).
		cmd := workspace.GitCommand(ctx, "-C", abs, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
		if out, err := cmd.Output(); err == nil {
			var files []string
			for _, name := range bytes.Split(out, []byte{0}) {
				if len(name) > 0 {
					files = append(files, filepath.Join(abs, filepath.FromSlash(string(name))))
				}
			}
			return files, nil
		}
	}
	var files []string
	err := filepath.WalkDir(abs, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := entry.Name()
		if entry.IsDir() {
			if path != abs && (skippedDirs[name] || (!includeIgnored && strings.HasPrefix(name, ".")) || workspace.IsCacheDir(path)) {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Type().IsRegular() {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", abs, err)
	}
	return files, nil
}

// excluded reports whether rel (slash-separated) matches one of the globs, as a
// whole or by any of its path's tails (vendor/* matches a/vendor/x).
func excluded(rel string, globs []string) bool {
	for _, glob := range globs {
		glob = strings.TrimSpace(glob)
		if glob == "" {
			continue
		}
		parts := strings.Split(rel, "/")
		for i := range parts {
			tail, _ := filepath.Match(glob, strings.Join(parts[i:], "/"))
			name, _ := filepath.Match(glob, parts[i])
			if tail || name {
				return true
			}
		}
	}
	return false
}

// countLines counts a file's lines and its blank ones.
func countLines(path string) (lines, blanks int, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		lines++
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			blanks++
		}
	}
	return lines, blanks, scanner.Err()
}
