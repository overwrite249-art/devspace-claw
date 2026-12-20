package tools

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// An outline is the map of a file: where its functions, types, classes or
// headings start, one line each, with the line number. It lets a model find
// the part of a 4000-line file it needs and then read only that, instead of
// paging through the whole file or guessing with grep.
//
// It is deliberately pattern based rather than a parser: it has to work on
// half-written code, on a dozen languages, without any dependency, and a
// missed or extra entry costs one line of output, not a wrong edit.

const (
	maxOutlineEntries  = 300
	maxOutlineSigBytes = 160
)

// outlineSyntax says which lines of one kind of file are worth listing.
type outlineSyntax struct {
	rules    []*regexp.Regexp
	markdown bool // headings, ignoring fenced code
}

func rx(patterns ...string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(patterns))
	for i, p := range patterns {
		out[i] = regexp.MustCompile(p)
	}
	return out
}

const jvmModifiers = `((public|private|protected|internal|static|final|abstract|sealed|open|override|virtual|async|suspend|synchronized|native|data|partial|inline|export)\s+)`

var (
	jsSyntax = outlineSyntax{rules: rx(
		`^\s*(export\s+)?(default\s+)?(declare\s+)?(abstract\s+)?(async\s+)?(function\*?|class|interface|enum|namespace|type)\s+\w`,
		`^\s*(export\s+)?(const|let|var)\s+\w+\s*(:[^=]+)?=\s*(async\s+)?(function\b|\([^)]*\)\s*(:[^=]+)?=>|\w+\s*=>)`,
		`^\s+(public\s+|private\s+|protected\s+|static\s+|async\s+|get\s+|set\s+|readonly\s+)*\w+\s*(<[^>]*>)?\([^)]*\)\s*(:\s*[^{;]+)?\{\s*$`,
	)}
	jvmSyntax = outlineSyntax{rules: rx(
		`^\s*`+jvmModifiers+`*(class|interface|enum|record|struct|object|trait|fun|func|namespace|protocol|extension)\s+\w`,
		`^\s*`+jvmModifiers+`+[\w<>\[\],.?\s]+\s+\w+\s*\(`,
	)}
	cSyntax = outlineSyntax{rules: rx(
		`^[A-Za-z_][\w\s\*&:<>,~]*[\s\*&]\w[\w:~]*\s*\([^;]*$`,
		`^\s*(class|struct|enum|union|namespace|typedef|template)\b`,
		`^#\s*define\s+\w+`,
	)}
	rustSyntax = outlineSyntax{rules: rx(
		`^\s*(pub(\([^)]*\))?\s+)?(default\s+)?(const\s+)?(async\s+)?(unsafe\s+)?(extern\s+"[^"]*"\s+)?(fn|struct|enum|trait|impl|mod|type|union|static|macro_rules!)\b`,
		`^\s*(pub(\([^)]*\))?\s+)?const\s+\w+\s*:`,
	)}
	syntaxByExt = map[string]outlineSyntax{
		".go": {rules: rx(`^(func|type|const|var)\b`)},
		".js": jsSyntax, ".jsx": jsSyntax, ".mjs": jsSyntax, ".cjs": jsSyntax,
		".ts": jsSyntax, ".tsx": jsSyntax, ".mts": jsSyntax, ".cts": jsSyntax,
		".py":   {rules: rx(`^\s*(async\s+def|def|class)\s+\w`)},
		".rs":   rustSyntax,
		".java": jvmSyntax, ".kt": jvmSyntax, ".kts": jvmSyntax, ".cs": jvmSyntax,
		".scala": jvmSyntax, ".swift": jvmSyntax, ".dart": jvmSyntax,
		".c": cSyntax, ".h": cSyntax, ".cc": cSyntax, ".cpp": cSyntax, ".cxx": cSyntax, ".hpp": cSyntax, ".hh": cSyntax,
		".rb":       {rules: rx(`^\s*(def|class|module)\s+\w`)},
		".php":      {rules: rx(`^\s*((public|private|protected|static|abstract|final)\s+)*(function|class|interface|trait|enum)\s+\w`)},
		".lua":      {rules: rx(`^\s*(local\s+)?function\s+[\w.:]+`)},
		".sh":       {rules: rx(`^\s*(function\s+\w+|\w[\w-]*\s*\(\)\s*\{?)`)},
		".bash":     {rules: rx(`^\s*(function\s+\w+|\w[\w-]*\s*\(\)\s*\{?)`)},
		".ps1":      {rules: rx(`(?i)^\s*function\s+\S`)},
		".sql":      {rules: rx(`(?i)^\s*create\s+(or\s+replace\s+)?(unique\s+)?(temp(orary)?\s+)?(materialized\s+)?(table|view|function|procedure|index|trigger|type)\b`)},
		".proto":    {rules: rx(`^\s*(message|service|enum|rpc)\s+\w`)},
		".toml":     {rules: rx(`^\[[^\]]+\]`)},
		".yml":      {rules: rx(`^[A-Za-z_][\w.-]*:`)},
		".yaml":     {rules: rx(`^[A-Za-z_][\w.-]*:`)},
		".md":       {markdown: true},
		".mdx":      {markdown: true},
		".markdown": {markdown: true},
	}

	markdownHeading = regexp.MustCompile(`^#{1,6}\s+\S`)
	markdownFence   = regexp.MustCompile("^\\s*(```|~~~)")

	// A line that opens a block but is a statement, not a declaration.
	statementWords = map[string]bool{
		"if": true, "for": true, "while": true, "switch": true, "catch": true, "return": true,
		"else": true, "do": true, "try": true, "with": true, "sizeof": true, "new": true,
		"throw": true, "await": true, "foreach": true, "using": true,
	}
)

// outlineEntry renders one matched line: indentation kept (two spaces per
// tab, at most eight), the opening brace dropped, the rest cut to a sane size.
func outlineEntry(line int, text string) string {
	text = strings.ReplaceAll(text, "\t", "  ")
	indent := len(text) - len(strings.TrimLeft(text, " "))
	trimmed := strings.TrimSpace(text)
	trimmed = strings.TrimSpace(strings.TrimSuffix(trimmed, "{"))
	if len(trimmed) > maxOutlineSigBytes {
		cut := maxOutlineSigBytes
		for cut > 0 && !isRuneStartByte(trimmed[cut]) {
			cut--
		}
		trimmed = trimmed[:cut] + "…"
	}
	return fmt.Sprintf("%d:%s%s", line, strings.Repeat(" ", 1+min(indent, 8)), trimmed)
}

func isRuneStartByte(b byte) bool { return b&0xC0 != 0x80 }

// firstWord is the first identifier of a line, for the statement filter.
func firstWord(text string) string {
	text = strings.TrimSpace(text)
	end := 0
	for end < len(text) && (text[end] == '_' || text[end] >= 'a' && text[end] <= 'z' || text[end] >= 'A' && text[end] <= 'Z' || text[end] >= '0' && text[end] <= '9') {
		end++
	}
	return text[:end]
}

// outlineOneFile is readOneFile's counterpart for outline mode.
func outlineOneFile(absPath, displayPath string) FileRead {
	out := FileRead{Path: normalizeRelativePath(displayPath), Outline: true}

	info, err := os.Stat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			out.Error = fileNotFound(displayPath)
		} else {
			out.Error = fmt.Sprintf("failed to stat file: %v", err)
		}
		return out
	}
	if info.IsDir() {
		out.Error = fmt.Sprintf("path is a directory, not a file: %s", displayPath)
		return out
	}

	syntax, ok := syntaxByExt[strings.ToLower(filepath.Ext(absPath))]
	if !ok {
		out.Error = fmt.Sprintf("outline has no patterns for %q files; use grep -n on a likely keyword, or read with offset and limit", filepath.Ext(absPath))
		return out
	}

	out.Bytes = info.Size()
	out.ModifiedAt = fingerprintTime(info.ModTime())
	if sum, hashErr := hashFile(absPath); hashErr == nil {
		out.Sha256 = sum
	}

	file, err := os.Open(absPath)
	if err != nil {
		out.Error = fmt.Sprintf("failed to open file: %v", err)
		return out
	}
	defer func() { _ = file.Close() }()
	if looksBinary(file) {
		out.Binary = true
		return out
	}
	out.LineEnding = sniffLineEnding(absPath)

	reader := newLineReader(file)
	var entries []string
	total, more := 0, 0
	fenced := false
	for {
		text, _, lineErr := reader.next(true)
		if lineErr == io.EOF {
			break
		}
		if lineErr != nil {
			out.Error = fmt.Sprintf("failed to read file: %v", lineErr)
			return out
		}
		total++

		matched := false
		if syntax.markdown {
			if markdownFence.MatchString(text) {
				fenced = !fenced
			} else if !fenced {
				matched = markdownHeading.MatchString(text)
			}
		} else {
			for _, rule := range syntax.rules {
				if rule.MatchString(text) {
					matched = !statementWords[firstWord(text)]
					break
				}
			}
		}
		if !matched {
			continue
		}
		if len(entries) >= maxOutlineEntries {
			more++
			continue
		}
		entries = append(entries, outlineEntry(total, text))
	}

	out.TotalLines = total
	out.ReturnedLines = len(entries)
	out.OutlineMore = more
	out.Content = strings.Join(entries, "\n")
	return out
}

// outlineFooter says what the listing is and how to use it.
func outlineFooter(file FileRead) string {
	switch {
	case file.ReturnedLines == 0:
		return fmt.Sprintf("[outline: no declarations found in %d line(s); try grep -n]", file.TotalLines)
	case file.OutlineMore > 0:
		return fmt.Sprintf("[outline: first %d entries of %d, %d line(s) in the file; numbers are line numbers, read a part with offset and limit]",
			file.ReturnedLines, file.ReturnedLines+file.OutlineMore, file.TotalLines)
	}
	return fmt.Sprintf("[outline: %d entries, %d line(s) in the file; numbers are line numbers, read a part with offset and limit]",
		file.ReturnedLines, file.TotalLines)
}
