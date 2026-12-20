package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"mcp_coder/internal/workspace"
)

// Search fast paths backed by ripgrep and fd.
//
// The native walkers in tools.go stay exactly where they are, for three
// reasons. They are the definition of what a result means here, so the fast
// paths are written to reproduce their output line for line rather than to
// improve on it. They are the fallback whenever an engine is missing, refuses
// a pattern, or dies halfway. And they are what keeps this server working on a
// machine where nothing has been installed.
//
// What the engines buy is traversal: ripgrep searches a large tree in a
// fraction of the time a single-threaded Go walk takes, and fd enumerates one
// in the same way. Notably, fd is used only as an enumerator and the repo's own
// glob matcher still decides what matches, because a subtle difference in glob
// semantics between two code paths would be far worse than a slow walk.

// searchCwd picks a working directory that exists even when the search scope is
// a single file, because a process cannot start in a file.
func searchCwd(walkRoot string) string {
	if info, err := os.Stat(walkRoot); err == nil && !info.IsDir() {
		return filepath.Dir(walkRoot)
	}
	return walkRoot
}

// rgEvent is the subset of ripgrep's --json stream this server reads.
//
// The JSON stream is used rather than rg's text output on purpose: the text
// form separates a path from a line number with a colon or a dash, which is
// ambiguous on a Windows path and on any file whose name contains a colon.
type rgEvent struct {
	Type string `json:"type"`
	Data struct {
		Path       *rgText  `json:"path"`
		Lines      *rgText  `json:"lines"`
		LineNumber *int     `json:"line_number"`
		Stats      *rgStats `json:"stats"`
	} `json:"data"`
}

// rgText is ripgrep's "arbitrary data": valid UTF-8 comes as text, anything
// else as base64 bytes.
type rgText struct {
	Text  string `json:"text"`
	Bytes string `json:"bytes"`
}

// value returns the raw data whichever form it came in, so a Latin-1 line or a
// non-UTF-8 file name reads as it does in the native walk.
func (t *rgText) value() (string, error) {
	if t.Bytes == "" {
		return t.Text, nil
	}
	raw, err := base64.StdEncoding.DecodeString(t.Bytes)
	if err != nil {
		return "", fmt.Errorf("decoding ripgrep bytes: %w", err)
	}
	return string(raw), nil
}

type rgStats struct {
	MatchedLines      int `json:"matched_lines"`
	Matches           int `json:"matches"`
	Searches          int `json:"searches"`
	SearchesWithMatch int `json:"searches_with_match"`
}

// ripgrepGrep runs a content search through ripgrep.
//
// The second return value is the honest one: false means "I did not answer
// this", and the caller must fall back to the native walk. It is returned for
// a missing engine, a pattern ripgrep will not accept, an include glob whose
// meaning would differ, and any failure to read the stream.
func ripgrepGrep(ctx context.Context, input GrepInput, searchRoot, walkRoot string, protected protectedWalk, contextLines, matchCap int) (GrepOutput, bool) {
	engine := Engine(EngineRipgrep)
	if !engine.Available {
		return GrepOutput{}, false
	}
	// The native include glob is matched against the file name alone.
	// ripgrep's globs are matched against the path, so a pattern containing a
	// separator would quietly mean something else. Those go to the native walk.
	if strings.ContainsAny(input.Include, "/\\") {
		return GrepOutput{}, false
	}

	args := []string{
		"--json",
		"--no-config",
		"--no-messages",
		// The native walk ignores .gitignore and reads dotfiles, so ripgrep is
		// configured to do the same. Anything else would make results depend on
		// whether an engine happened to be installed.
		"--no-ignore",
		"--hidden",
		"--crlf",
		"--max-filesize", strconv.FormatInt(int64(maxSearchFileBytes), 10),
	}
	if input.CaseInsensitive {
		args = append(args, "--ignore-case")
	}
	if contextLines > 0 {
		args = append(args, "--context", strconv.Itoa(contextLines))
	}
	if input.Include != "" {
		args = append(args, "--glob", input.Include)
	}
	for _, name := range sortedSkippedDirs() {
		args = append(args, "--glob", "!"+name+"/")
	}
	// Anchored at the working directory, which is walkRoot for a folder; a
	// single file that is protected never gets this far.
	for _, glob := range protected.excludeGlobs("") {
		args = append(args, "--glob", glob)
	}
	// ripgrep cannot skip a folder by a file it holds, so the cache folders
	// (CACHEDIR.TAG) are found first and excluded like the protected ones;
	// caches filters what a scan cut short missed.
	caches := newCacheFolders(walkRoot)
	if info, statErr := os.Stat(walkRoot); statErr == nil && info.IsDir() {
		for _, rel := range findCacheFolders(ctx, walkRoot) {
			args = append(args, "--glob", "!/"+escapeGlob(rel))
		}
	}
	args = append(args, "--regexp", input.Pattern, "--", walkRoot)

	var (
		lines        []string
		matches      int
		filesMatched int
		seenFiles    = map[string]bool{}
		display      string
		lastPrinted  int
		fileCounted  bool
		parseErrors  int
		capped       bool
		stats        *rgStats
	)

	res := streamLines(ctx, searchCwd(walkRoot), engine.Path, args, searchWalkTimeout, func(line string) bool {
		if strings.TrimSpace(line) == "" {
			return true
		}
		var event rgEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			parseErrors++
			return true
		}

		switch event.Type {
		case "begin":
			display = ""
			lastPrinted = 0
			fileCounted = false
			if event.Data.Path == nil {
				return true
			}
			path, err := event.Data.Path.value()
			if err != nil {
				parseErrors++
				return true
			}
			if protected.covers(path) || caches.holds(path) {
				// The excludes keep these out; this guards a glob that did not.
				return true
			}
			mapped, err := displayPathForWalk(searchRoot, walkRoot, path)
			if err != nil {
				parseErrors++
				return true
			}
			display = mapped
			seenFiles[mapped] = true

		case "match", "context":
			if display == "" || event.Data.LineNumber == nil || event.Data.Lines == nil {
				return true
			}
			lineNo := *event.Data.LineNumber
			raw, err := event.Data.Lines.value()
			if err != nil {
				parseErrors++
				return true
			}
			text := clipLine(strings.TrimRight(raw, "\r\n"))

			// The native renderer marks a break in the printed range with --,
			// and only ever does so when context was requested.
			if contextLines > 0 && lastPrinted > 0 && lineNo > lastPrinted+1 {
				lines = append(lines, "--")
			}
			if event.Type == "match" {
				lines = append(lines, fmt.Sprintf("%s:%d:%s", display, lineNo, text))
				if !fileCounted {
					fileCounted = true
					filesMatched++
				}
				matches++
			} else {
				lines = append(lines, fmt.Sprintf("%s-%d-%s", display, lineNo, text))
			}
			lastPrinted = lineNo

			if matches >= matchCap {
				capped = true
				return false
			}

		case "summary":
			if event.Data.Stats != nil {
				stats = event.Data.Stats
			}
		}
		return true
	})

	unreadable := false
	switch {
	case res.startFailed:
		return GrepOutput{}, false
	case res.timedOut:
		// Out of time: the answer says so. The native walk would only spend
		// the same budget again.
	case res.exitCode == 1 && matches == 0 && parseErrors == 0:
		// ripgrep's "no matches" is an answer, not a failure. Taking it for
		// one ran every empty search again as the native walk.
	case res.exitCode == 2 && stats != nil:
		// It searched to the end (the summary came) but could not read some
		// files: an answer, with that said.
		unreadable = true
	case res.err != nil && !res.stopped:
		// Could not read the stream to a conclusion, or ripgrep rejected the
		// pattern or the path (exit 2, no summary). Go's regexp already
		// accepted it, so the native walk is the one that can answer.
		return GrepOutput{}, false
	}

	filesSearched := len(seenFiles)
	if stats != nil && stats.Searches > filesSearched {
		filesSearched = stats.Searches
	}

	cancelled := ctx.Err() != nil
	reasons := make([]string, 0, 4)
	if capped {
		reasons = append(reasons, "max_matches")
	}
	if res.timedOut {
		reasons = append(reasons, "timeout")
	}
	if cancelled {
		reasons = append(reasons, "cancelled")
	}
	if parseErrors > 0 {
		reasons = append(reasons, "scan_errors")
	}
	if unreadable {
		reasons = append(reasons, "walk_errors")
	}

	out := GrepOutput{
		Matches:       matches,
		FilesSearched: filesSearched,
		FilesMatched:  filesMatched,
		SearchRoot:    searchRoot,
		Complete:      len(reasons) == 0,
		StopReason:    strings.Join(reasons, ","),
		Truncated:     capped || res.timedOut || cancelled,
		TimedOut:      res.timedOut,
		Cancelled:     cancelled,
	}

	output := strings.Join(lines, "\n")
	if matches == 0 {
		output = renderGrepMiss(input, searchRoot, false, filesSearched, 0)
	} else {
		if capped {
			output += fmt.Sprintf("\n\n[truncated after %d matches]", matchCap)
		}
		output += fmt.Sprintf("\n[%d match(es) in %d file(s), %d file(s) searched under %s]",
			matches, filesMatched, filesSearched, searchRoot)
	}
	if res.timedOut {
		output += fmt.Sprintf("\n[search stopped after %s; results are incomplete]", searchWalkTimeout)
	}
	if cancelled {
		output += "\n[search cancelled; results are incomplete]"
	}
	if parseErrors > 0 {
		output += fmt.Sprintf("\n[search could not read %d line(s) of engine output; results are incomplete]", parseErrors)
	}
	if unreadable {
		output += "\n[some files or folders could not be read; results may be incomplete]"
	}
	out.Result = truncateOutput(output)
	return out, true
}

// fdWalk records how an fd enumeration ended.
type fdWalk struct {
	stopped  bool
	timedOut bool
	errors   int
}

// fdListFiles streams every file under walkRoot through fd, calling onRel with
// each path relative to the walk root. Returning false from onRel stops the
// enumeration.
func fdListFiles(ctx context.Context, walkRoot string, includeIgnored bool, onRel func(string) bool) (fdWalk, bool) {
	engine := Engine(EngineFd)
	walk := fdWalk{}
	if !engine.Available {
		return walk, false
	}

	args := []string{
		"--type", "f",
		"--type", "l",
		"--color", "never",
		"--no-ignore",
		"--hidden",
		"--absolute-path",
	}
	if !includeIgnored {
		for _, name := range sortedSkippedDirs() {
			args = append(args, "--exclude", name)
		}
	}
	// fd prunes cache folders itself (0.7 s down to 0.02 s on a tree with
	// 60 GB of Cargo targets). An fd too old for the flag fails, and the
	// native walk answers.
	args = append(args, "--ignore-contain", workspace.CacheDirTag)
	// "." is fd's match-everything pattern; the path that follows is the scope.
	args = append(args, ".", walkRoot)
	// The server's own files are never listed. The caller has already refused
	// a walk root inside them. Nor are cache folders (CACHEDIR.TAG).
	protected, _ := newProtectedWalk(walkRoot)
	caches := newCacheFolders(walkRoot)

	res := streamLines(ctx, searchCwd(walkRoot), engine.Path, args, searchWalkTimeout, func(line string) bool {
		path := strings.TrimSpace(line)
		if path == "" {
			return true
		}
		rel, err := filepath.Rel(walkRoot, path)
		if err != nil {
			walk.errors++
			return true
		}
		rel = filepath.ToSlash(rel)
		if rel == "." || strings.HasPrefix(rel, "../") || protected.coversRel(rel) || caches.holds(path) {
			return true
		}
		return onRel(rel)
	})

	switch {
	case res.startFailed:
		return walk, false
	case res.err != nil && !res.stopped:
		return walk, false
	case res.exitCode == 2:
		return walk, false
	}

	walk.stopped = res.stopped
	walk.timedOut = res.timedOut
	return walk, true
}

// walkOrderLess orders paths the way filepath.WalkDir visits them: names are
// compared segment by segment, and a directory's contents follow it. Without
// this, fd's parallel output would come back in a different order than the
// native walk for the same tree, which would make results look unstable.
func walkOrderLess(a, b string) bool {
	left := strings.Split(a, "/")
	right := strings.Split(b, "/")
	for i := 0; i < len(left) && i < len(right); i++ {
		if left[i] != right[i] {
			return left[i] < right[i]
		}
	}
	return len(left) < len(right)
}

// fdGlob answers a glob through fd's traversal while keeping this repo's own
// matcher as the authority on what the pattern means.
func fdGlob(ctx context.Context, input GlobInput, pattern, searchRoot, walkRoot string, resultCap int) (GlobOutput, bool) {
	// Collect more than the cap so the reported page is the same page the
	// native walk would have returned, then trim after ordering.
	collectCap := resultCap * 4
	if collectCap > 4000 {
		collectCap = 4000
	}
	if collectCap < resultCap {
		collectCap = resultCap
	}

	var collected []string
	walk, ok := fdListFiles(ctx, walkRoot, false, func(rel string) bool {
		if !MatchGlob(pattern, rel) {
			return true
		}
		display, err := displayPathForWalk(searchRoot, walkRoot, filepath.Join(walkRoot, filepath.FromSlash(rel)))
		if err != nil {
			return true
		}
		collected = append(collected, display)
		return len(collected) < collectCap
	})
	if !ok {
		return GlobOutput{}, false
	}
	// fd lists in parallel, so a collection stopped at collectCap is an
	// arbitrary subset, and its first page after sorting need not be the
	// native walk's. Only a complete collection answers.
	if walk.stopped {
		return GlobOutput{}, false
	}

	sort.Slice(collected, func(i, j int) bool { return walkOrderLess(collected[i], collected[j]) })

	capped := false
	if len(collected) > resultCap {
		collected = collected[:resultCap]
		capped = true
	}

	cancelled := ctx.Err() != nil
	reasons := make([]string, 0, 4)
	if capped {
		reasons = append(reasons, "max_results")
	}
	if walk.timedOut {
		reasons = append(reasons, "timeout")
	}
	if cancelled {
		reasons = append(reasons, "cancelled")
	}
	if walk.errors > 0 {
		reasons = append(reasons, "walk_errors")
	}

	result := strings.Join(collected, "\n")
	if result == "" {
		result = fmt.Sprintf("No files found matching: %s (searched %s)", input.Pattern, searchRoot)
	}
	if capped {
		result += fmt.Sprintf("\n\n[truncated after %d files]", resultCap)
	}
	if walk.timedOut {
		result += fmt.Sprintf("\n[search stopped after %s; results are incomplete]", searchWalkTimeout)
	}
	if cancelled {
		result += "\n[search cancelled; results are incomplete]"
	}
	if walk.errors > 0 {
		result += fmt.Sprintf("\n[search had %d filesystem error(s); results are incomplete]", walk.errors)
	}

	return GlobOutput{
		Result:     truncateOutput(result),
		Paths:      collected,
		Matches:    len(collected),
		SearchRoot: searchRoot,
		Complete:   len(reasons) == 0,
		StopReason: strings.Join(reasons, ","),
		Truncated:  capped || walk.timedOut || cancelled,
		TimedOut:   walk.timedOut,
		Cancelled:  cancelled,
	}, true
}

func sortedSkippedDirs() []string {
	names := make([]string, 0, len(skippedDirs))
	for name := range skippedDirs {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
