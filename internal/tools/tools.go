package tools

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"mcp_coder/internal/shells"
	"mcp_coder/internal/slots"
	"mcp_coder/internal/workspace"
)

const (
	defaultReadLimitLines  = 2000
	maxReadLimitLines      = 5000
	defaultReadBudgetBytes = 32 * 1024
	maxReadBudgetBytes     = 64 * 1024
	maxToolOutputBytes     = 256 * 1024
	maxSearchFileBytes     = 2 * 1024 * 1024
	maxSearchMatches       = 500
	defaultSearchMatches   = 100
	defaultGlobResults     = 200
)

// skippedDirs are folders whose contents are never the source someone is
// looking for: version-control metadata, fetched dependencies, and this
// server's own state.
//
// "dist" and "build" used to be listed here as well. Plenty of projects keep
// real, hand-written source in a folder by one of those names, and a search
// that silently cannot see a folder that exists is worse than one that walks
// some generated output.
var skippedDirs = map[string]bool{
	".git": true, ".hg": true, ".svn": true,
	"node_modules": true,
	".next":        true, ".turbo": true, ".cache": true,
	".mcp-coder": true, ".mcp-coder-state": true,
}

var configuredShell = "auto"

// SetShell records the shell preference for the bash tool. It accepts "auto",
// any id reported by the shells package, or an absolute path to an interpreter.
//
// The value is no longer lowercased: an absolute path on a case sensitive
// filesystem has to survive intact. Resolving here rather than on first use
// means a misconfigured shell is visible in startup output instead of
// surfacing as a confusing failure on some later command.
func SetShell(shell string) {
	configuredShell = strings.TrimSpace(shell)
	if configuredShell == "" {
		configuredShell = "auto"
	}
	shells.Reset()
	setSelection(computeSelection(configuredShell))
}

// maxBatchReadFiles caps how many files one read call may fetch, so a batch
// read cannot quietly turn into a whole-repository dump.
const maxBatchReadFiles = 20

// ReadInput represents the input for the read tool.
type ReadInput struct {
	WorkspaceID  string   `json:"workspaceId"`
	Path         string   `json:"path,omitempty" jsonschema:"File relative to the workspace root (or paths)."`
	Paths        []string `json:"paths,omitempty" jsonschema:"Up to 20 files to read in one call, relative to the workspace root; each gets its own entry in files[], errors included. offset and limit apply to each."`
	Offset       int      `json:"offset,omitempty" jsonschema:"First line to read, counting from 1 (the default)."`
	Limit        int      `json:"limit,omitempty" jsonschema:"Lines to read: 2000 by default, at most 5000."`
	MaxBytes     int      `json:"maxBytes,omitempty" jsonschema:"Content bytes for the whole call: 32768 by default, at most 65536. Metadata and cursors always come."`
	Outline      bool     `json:"outline,omitempty" jsonschema:"List declarations (functions, types, headings) with line numbers instead of the content; then read a part with offset and limit."`
	MetadataOnly bool     `json:"metadataOnly,omitempty" jsonschema:"Only totalLines, bytes, sha256, modifiedAt and lineEnding, no content: to refresh a precondition or check for a change."`
}

// FileRead is one file's worth of read result, including enough metadata to
// tell a partial read from a complete one and to guard the next write.
//
// Anything the text result already says (line range, budget share) stays out
// of the JSON, so the structured half of a read carries only what the text
// cannot: the hash, size and timestamp used to guard the next write.
type FileRead struct {
	Path               string `json:"path" jsonschema:"Path that was read, relative to the workspace root."`
	Content            string `json:"-"` // served once, in the text result
	StartLine          int    `json:"-"`
	EndLine            int    `json:"-"`
	ReturnedLines      int    `json:"-"`
	ContentBudgetBytes int    `json:"-"`
	TotalLines         int    `json:"totalLines,omitempty" jsonschema:"How many lines the whole file has. Always the true count, even when only part of the file was returned."`
	NextLine           int    `json:"nextLine,omitempty" jsonschema:"Offset that would read the next page. Absent once the end of the file has been reached."`
	IsTruncated        bool   `json:"isTruncated,omitempty" jsonschema:"Whether lines remain unread because of the line limit or content budget. Absent means the file was seen through to its end."`
	TruncatedByBytes   bool   `json:"truncatedByBytes,omitempty" jsonschema:"Whether this file's share of the aggregate maxBytes budget stopped the read before the line limit did."`
	PastEndOfFile      bool   `json:"pastEndOfFile,omitempty" jsonschema:"Whether the requested offset is past the last line of the file."`
	Binary             bool   `json:"binary,omitempty" jsonschema:"Whether the file looks binary (it contains NUL bytes), so no content was returned."`
	Outline            bool   `json:"-"` // Content is an outline, not the file
	OutlineMore        int    `json:"-"` // outline entries beyond the cap
	ClippedLines       int    `json:"clippedLines,omitempty" jsonschema:"How many returned lines were longer than 4 KiB and were cut short, each marked in the text."`
	Bytes              int64  `json:"bytes,omitempty" jsonschema:"Size of the whole file on disk."`
	Sha256             string `json:"sha256,omitempty" jsonschema:"SHA-256 of the whole file as stored on disk, even when only part of it was returned. Pass it back as expectedSha256 on write or edit to be told if the file changed in the meantime."`
	ModifiedAt         string `json:"modifiedAt,omitempty" jsonschema:"Modification time of the file, RFC 3339 in UTC. Usable as expectedModifiedAt."`
	LineEnding         string `json:"lineEnding,omitempty" jsonschema:"Line ending found in the file: LF, CRLF, mixed or none."`
	Error              string `json:"error,omitempty" jsonschema:"Why this file could not be read. Only used for a paths batch; a single path failure is returned as a tool error instead."`
}

// ReadOutput represents the output for the read tool.
type ReadOutput struct {
	Result          string     `json:"-"`
	Files           []FileRead `json:"files,omitempty" jsonschema:"One entry per requested path, in the order requested. Only present for a paths batch; a single path read reports its metadata at the top level instead."`
	ContentBytes    int        `json:"-"`
	ContentBudget   int        `json:"-"`
	BudgetExhausted bool       `json:"budgetExhausted,omitempty" jsonschema:"Whether at least one file was cut short by the aggregate content budget."`

	// The fields below describe the single requested file, so the common case
	// needs no indexing. They are absent when paths was used.
	Path             string `json:"path,omitempty" jsonschema:"Path that was read. Absent when paths was used; see files[]."`
	StartLine        int    `json:"-"`
	EndLine          int    `json:"-"`
	ReturnedLines    int    `json:"-"`
	TotalLines       int    `json:"totalLines,omitempty" jsonschema:"True line count for a single path read."`
	NextLine         int    `json:"nextLine,omitempty" jsonschema:"Offset that reads the next page for a single path read. Absent at end of file."`
	IsTruncated      bool   `json:"isTruncated,omitempty" jsonschema:"Whether a single path read left lines unread. Absent means the file was seen to its end."`
	TruncatedByBytes bool   `json:"truncatedByBytes,omitempty" jsonschema:"Whether maxBytes rather than limit cut a single path read short."`
	Binary           bool   `json:"binary,omitempty" jsonschema:"Whether a single path read found a binary file, so no content was returned."`
	Bytes            int64  `json:"bytes,omitempty" jsonschema:"File size for a single path read."`
	Sha256           string `json:"sha256,omitempty" jsonschema:"SHA-256 for a single path read, ready to use as expectedSha256."`
	ModifiedAt       string `json:"modifiedAt,omitempty" jsonschema:"Modification time for a single path read."`
	LineEnding       string `json:"lineEnding,omitempty" jsonschema:"Line ending for a single path read."`
}

// MarshalJSON leaves files[] out of a single path read, whose metadata is
// already at the top level. Repeating it doubled the size of every read.
func (o ReadOutput) MarshalJSON() ([]byte, error) {
	type plain ReadOutput
	view := plain(o)
	if o.Path != "" {
		view.Files = nil
	}
	return json.Marshal(view)
}

// ReadFile reads one file, or a batch of them, and reports exactly how much of
// each one came back.
func ReadFile(ctx context.Context, req *mcp.CallToolRequest, input ReadInput, wsRoot string) (*mcp.CallToolResult, ReadOutput, error) {
	requested, single, err := readTargets(input)
	if err != nil {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, ReadOutput{}, nil
	}

	contentBudget := normalizeReadBudget(input.MaxBytes)
	if input.MetadataOnly {
		contentBudget = 0
	}
	out := ReadOutput{ContentBudget: contentBudget}
	remaining := contentBudget
	for index, relative := range requested {
		absPath, pathErr := resolveWorkspacePath(wsRoot, relative)
		if pathErr != nil {
			out.Files = append(out.Files, FileRead{
				Path:  normalizeRelativePath(relative),
				Error: pathErr.Error(),
			})
			continue
		}

		share := 0
		if !input.MetadataOnly && remaining > 0 {
			share = remaining / (len(requested) - index)
		}
		var file FileRead
		if input.Outline && !input.MetadataOnly {
			file = outlineOneFile(absPath, relative)
		} else {
			file = readOneFile(absPath, relative, input.Offset, input.Limit, input.MetadataOnly, share)
		}
		out.Files = append(out.Files, file)
		out.ContentBytes += len(file.Content)
		remaining -= len(file.Content)
		if file.TruncatedByBytes {
			out.BudgetExhausted = true
		}
	}

	// A single path keeps the original contract: the failure is a tool error,
	// not a row in a report that a caller might skim past.
	if single && out.Files[0].Error != "" {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("%s", out.Files[0].Error))
		return result, ReadOutput{}, nil
	}

	if single {
		file := out.Files[0]
		out.Path = file.Path
		out.StartLine = file.StartLine
		out.EndLine = file.EndLine
		out.ReturnedLines = file.ReturnedLines
		out.TotalLines = file.TotalLines
		out.NextLine = file.NextLine
		out.IsTruncated = file.IsTruncated
		out.TruncatedByBytes = file.TruncatedByBytes
		out.Binary = file.Binary
		out.Bytes = file.Bytes
		out.Sha256 = file.Sha256
		out.ModifiedAt = file.ModifiedAt
		out.LineEnding = file.LineEnding
	}
	out.Result = renderRead(out.Files, single, input.MetadataOnly)

	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: out.Result},
		},
	}, out, nil
}

// readTargets works out which files were asked for, and whether this is the
// single file form whose error handling differs.
func readTargets(input ReadInput) ([]string, bool, error) {
	var paths []string
	if strings.TrimSpace(input.Path) != "" {
		paths = append(paths, input.Path)
	}
	for _, path := range input.Paths {
		if strings.TrimSpace(path) != "" {
			paths = append(paths, path)
		}
	}

	switch {
	case len(paths) == 0:
		return nil, false, fmt.Errorf("read needs path, or a paths array with at least one entry")
	case len(paths) > maxBatchReadFiles:
		return nil, false, fmt.Errorf("read accepts at most %d paths at once, got %d", maxBatchReadFiles, len(paths))
	}
	return paths, len(input.Paths) == 0, nil
}

// readOneFile reads one file and describes how much of it came back.
//
// The scan deliberately runs to the end of the file even after the limit is
// full: totalLines has to be the real count, because a caller that cannot see
// how much it is missing will assume it is missing nothing.
func readOneFile(absPath, displayPath string, offset, rawLimit int, metadataOnly bool, contentBudget int) FileRead {
	out := FileRead{
		Path:               normalizeRelativePath(displayPath),
		ContentBudgetBytes: contentBudget,
	}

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

	// Binary content is never dumped into a text result: it costs a huge
	// number of tokens and is unreadable anyway.
	if looksBinary(file) {
		out.Binary = true
		return out
	}
	out.LineEnding = sniffLineEnding(absPath)

	// The size guard only applies to an unbounded request for content. Asking
	// for one page of a huge file, or for metadata alone, is always allowed.
	if !metadataOnly && rawLimit == 0 && info.Size() > maxSearchFileBytes {
		out.Error = fmt.Sprintf("file is too large (%d bytes). Read with offset/limit or inspect with shell", info.Size())
		return out
	}

	if offset <= 0 {
		offset = 1
	}
	limit := rawLimit
	if limit <= 0 {
		limit = defaultReadLimitLines
	}
	if limit > maxReadLimitLines {
		limit = maxReadLimitLines
	}

	reader := newLineReader(file)

	var lines []string
	total := 0
	contentBytes := 0
	for {
		wanted := total+1 >= offset && !metadataOnly && len(lines) < limit && !out.TruncatedByBytes
		text, clipped, lineErr := reader.next(wanted)
		if lineErr == io.EOF {
			break
		}
		if lineErr != nil {
			out.Error = fmt.Sprintf("failed to read file: %v", lineErr)
			return out
		}
		total++
		if !wanted {
			continue
		}

		required := len(text)
		if len(lines) > 0 {
			required++ // newline used by strings.Join
		}
		if contentBytes+required > contentBudget {
			out.TruncatedByBytes = true
			continue
		}
		lines = append(lines, text)
		contentBytes += required
		if clipped {
			out.ClippedLines++
		}
	}

	out.TotalLines = total
	if metadataOnly {
		return out
	}
	if total == 0 {
		return out
	}
	if offset > total {
		out.StartLine = offset
		out.PastEndOfFile = true
		return out
	}

	out.ReturnedLines = len(lines)
	out.Content = strings.Join(lines, "\n")
	out.IsTruncated = len(lines) == 0 || offset+len(lines)-1 < total
	if len(lines) == 0 {
		out.NextLine = offset
		return out
	}

	out.StartLine = offset
	out.EndLine = offset + len(lines) - 1
	if out.IsTruncated {
		out.NextLine = out.EndLine + 1
	}
	return out
}

func normalizeReadBudget(raw int) int {
	if raw <= 0 {
		return defaultReadBudgetBytes
	}
	if raw > maxReadBudgetBytes {
		return maxReadBudgetBytes
	}
	return raw
}

// sniffLineEnding reports the line ending style of a file from its first
// 64 KiB, which is enough to tell LF from CRLF and to notice a mix of both.
func sniffLineEnding(absPath string) string {
	file, err := os.Open(absPath)
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()

	buffer := make([]byte, 64*1024)
	read, err := file.Read(buffer)
	if read <= 0 || (err != nil && err != io.EOF) {
		return "none"
	}
	sample := string(buffer[:read])

	feeds := strings.Count(sample, "\n")
	pairs := strings.Count(sample, "\r\n")
	switch {
	case feeds == 0:
		return "none"
	case pairs == 0:
		return "LF"
	case pairs == feeds:
		return "CRLF"
	default:
		return "mixed"
	}
}

// renderRead lays the result out as text. A single file is still returned as
// its own content, followed by one line saying how much of it that was.
func renderRead(files []FileRead, single, metadataOnly bool) string {
	if single {
		file := files[0]
		switch {
		case file.Binary:
			return describeBinary(file)
		case metadataOnly:
			return describeFileMetadata(file)
		case file.PastEndOfFile:
			return fmt.Sprintf("[offset %d is past the end of %s, which has %d line(s)]",
				file.StartLine, file.Path, file.TotalLines)
		case file.TotalLines == 0:
			return fmt.Sprintf("[%s is empty: 0 lines, %d bytes]", file.Path, file.Bytes)
		}
		return truncateOutput(file.Content + "\n\n" + readFooter(file))
	}

	var report strings.Builder
	for index, file := range files {
		if index > 0 {
			report.WriteString("\n\n")
		}
		switch {
		case file.Error != "":
			fmt.Fprintf(&report, "=== %s === error: %s", file.Path, file.Error)
		case file.Binary:
			fmt.Fprintf(&report, "=== %s === binary file, %s, sha256 %s", file.Path, formatSize(file.Bytes), shortSha(file.Sha256))
		case metadataOnly:
			report.WriteString(describeFileMetadata(file))
		case file.PastEndOfFile:
			fmt.Fprintf(&report, "=== %s === offset %d is past the end of the file, which has %d line(s)",
				file.Path, file.StartLine, file.TotalLines)
		case file.TotalLines == 0:
			fmt.Fprintf(&report, "=== %s === empty file, 0 lines", file.Path)
		default:
			fmt.Fprintf(&report, "=== %s === %s\n%s", file.Path, readFooter(file), file.Content)
		}
	}
	return truncateOutput(report.String())
}

// readFooter is the line that says whether the whole file was seen, so a
// partial read can never be mistaken for a complete one.
func readFooter(file FileRead) string {
	if file.Outline {
		return outlineFooter(file)
	}
	footer := readFooterBase(file)
	if file.ClippedLines > 0 {
		footer += fmt.Sprintf(" [%d line(s) longer than %d bytes were cut short]", file.ClippedLines, maxReadLineBytes)
	}
	return footer
}

func readFooterBase(file FileRead) string {
	if file.TruncatedByBytes && file.ReturnedLines == 0 {
		return fmt.Sprintf("[0 lines returned of %d; no complete line fit the %d-byte content share, read this file alone, raise maxBytes, or inspect the long line with the shell; retry offset %d]",
			file.TotalLines, file.ContentBudgetBytes, file.NextLine)
	}
	if file.TruncatedByBytes {
		return fmt.Sprintf("[lines %d-%d of %d; content byte budget reached, continue with offset %d]",
			file.StartLine, file.EndLine, file.TotalLines, file.NextLine)
	}
	if file.IsTruncated {
		return fmt.Sprintf("[lines %d-%d of %d; %d line(s) not shown, continue with offset %d]",
			file.StartLine, file.EndLine, file.TotalLines, file.TotalLines-file.EndLine, file.NextLine)
	}
	return fmt.Sprintf("[lines %d-%d of %d; end of file]", file.StartLine, file.EndLine, file.TotalLines)
}

// describeFileMetadata renders a metadataOnly entry.
func describeFileMetadata(file FileRead) string {
	if file.Error != "" {
		return fmt.Sprintf("%s: %s", file.Path, file.Error)
	}
	if file.Binary {
		return fmt.Sprintf("%s: binary file, %s, modified %s, sha256 %s", file.Path, formatSize(file.Bytes), file.ModifiedAt, shortSha(file.Sha256))
	}
	return fmt.Sprintf("%s: %d line(s), %s, %s line endings, modified %s, sha256 %s",
		file.Path, file.TotalLines, formatSize(file.Bytes), file.LineEnding, file.ModifiedAt, shortSha(file.Sha256))
}

// WriteInput represents the input for the write tool.
type WriteInput struct {
	WorkspaceID        string `json:"workspaceId"`
	Path               string `json:"path" jsonschema:"File relative to the workspace root."`
	Content            string `json:"content,omitempty" jsonschema:"The whole new content as text (or contentBase64)."`
	ContentBase64      string `json:"contentBase64,omitempty" jsonschema:"The content base64 encoded, stored byte for byte: for text full of quotes or backslashes, or binary data."`
	ExpectedSha256     string `json:"expectedSha256,omitempty" jsonschema:"sha256 from your last read, write or edit (or its 12-character prefix): a file changed since is refused, not overwritten."`
	ExpectedModifiedAt string `json:"expectedModifiedAt,omitempty" jsonschema:"Older precondition: modifiedAt from your last read (prefer expectedSha256)."`
}

// WriteOutput represents the output for the write tool.
type WriteOutput struct {
	Result     string `json:"-"`
	Path       string `json:"path" jsonschema:"Path that was written, relative to the workspace root."`
	Created    bool   `json:"created" jsonschema:"True when the file did not exist before this call, false when an existing file was overwritten."`
	Bytes      int64  `json:"bytes" jsonschema:"Size on disk after the write, verified by reading the file back."`
	Sha256     string `json:"sha256" jsonschema:"SHA-256 of the file as now stored on disk. Pass it as expectedSha256 on your next write or edit of this file."`
	ModifiedAt string `json:"modifiedAt" jsonschema:"Modification time after the write, RFC 3339 in UTC."`
	LineEnding string `json:"lineEnding" jsonschema:"Line ending the file now uses: LF, CRLF, mixed or none."`
}

// MkdirInput represents a directory creation operation.
type MkdirInput struct {
	WorkspaceID string `json:"workspaceId"`
	Path        string `json:"path" jsonschema:"Directory to create, relative to the workspace root."`
}

// MkdirOutput represents the output for mkdir.
type MkdirOutput struct {
	Result string `json:"-"`
}

// MoveInput represents a file or directory move/rename operation.
type MoveInput struct {
	WorkspaceID string `json:"workspaceId"`
	SourcePath  string `json:"sourcePath" jsonschema:"Existing file or directory, relative to the workspace root."`
	TargetPath  string `json:"targetPath" jsonschema:"Destination, relative to the workspace root."`
	Overwrite   bool   `json:"overwrite,omitempty" jsonschema:"Replace an existing destination."`
}

// MoveOutput represents the output for move.
type MoveOutput struct {
	Result string `json:"-"`
}

// WriteFile creates or overwrites a file.
func WriteFile(ctx context.Context, req *mcp.CallToolRequest, input WriteInput, wsRoot string) (*mcp.CallToolResult, WriteOutput, error) {
	absPath, pathErr := resolveEntryPath(wsRoot, input.Path)
	if pathErr == nil {
		// A symlink is written through, not replaced by a plain file.
		absPath, pathErr = linkTarget(wsRoot, absPath)
	}
	if pathErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(pathErr)
		return result, WriteOutput{}, nil
	}

	// Held across the whole check-and-write, because several agents share this
	// endpoint: without it, two writes to one file can both pass their
	// precondition and the second silently discards the first.
	release, lockErr := lockPath(ctx, absPath, CallerName(ctx), defaultLockWait)
	if lockErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(lockErr)
		return result, WriteOutput{}, nil
	}
	defer release()

	// The precondition is checked before any directory is created, so a refused
	// write leaves the filesystem exactly as it found it.
	want := precondition{Sha256: input.ExpectedSha256, ModifiedAt: input.ExpectedModifiedAt}
	if err := want.check(absPath, input.Path); err != nil {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, WriteOutput{}, nil
	}

	existed := false
	if info, statErr := os.Stat(absPath); statErr == nil && !info.IsDir() {
		existed = true
	} else if statErr == nil {
		// Said before the write fails on the rename, with the temporary
		// file's name in its error.
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("%s is a directory; write takes a file path, such as %s/name", input.Path, strings.TrimRight(input.Path, "/\\")))
		return result, WriteOutput{}, nil
	}

	dir := filepath.Dir(absPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("failed to create directory: %v", err))
		return result, WriteOutput{}, nil
	}

	payload, verbatim, decodeErr := resolveWriteContent(input)
	if decodeErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(decodeErr)
		return result, WriteOutput{}, nil
	}
	keptCRLF := false
	if !verbatim {
		var content string
		content, keptCRLF = matchExistingLineEnding(absPath, input.Content)
		payload = []byte(content)
	}

	written, err := writeFileAtomic(absPath, payload)
	if err != nil {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, WriteOutput{}, nil
	}

	detail := "overwrote existing file"
	if !existed {
		detail = "created"
	}
	note := otherWriter(ctx, wsRoot, input.Path)
	recordChange(ctx, ChangeWrite, wsRoot, input.Path, written, detail)

	state, _ := statFile(absPath)
	out := WriteOutput{
		Path:       normalizeRelativePath(input.Path),
		Created:    !existed,
		Bytes:      written,
		Sha256:     state.Sha256,
		ModifiedAt: state.ModifiedAt,
		LineEnding: sniffLineEnding(absPath),
	}

	verb := "overwritten"
	if !existed {
		verb = "created"
	}
	if keptCRLF {
		verb += ", CRLF kept"
	}
	result := fmt.Sprintf("Wrote %s: %d bytes, %s. sha256 %s", input.Path, written, verb, shortSha(state.Sha256))
	if note != "" {
		result += "\n" + note
	}
	out.Result = result

	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: result},
		},
	}, out, nil
}

// resolveWriteContent returns the bytes a write should store. verbatim is true
// when the caller supplied base64, which is written exactly as decoded: an
// agent that base64-encodes its content is opting out of any text handling.
func resolveWriteContent(input WriteInput) (payload []byte, verbatim bool, err error) {
	if input.ContentBase64 == "" {
		return nil, false, nil
	}
	if input.Content != "" {
		return nil, false, fmt.Errorf("pass either content or contentBase64, not both")
	}
	decoded, err := decodeBase64Lenient(input.ContentBase64)
	if err != nil {
		return nil, false, fmt.Errorf("contentBase64 is not valid base64: %v", err)
	}
	return decoded, true, nil
}

// decodeBase64Lenient accepts standard or URL alphabets, with or without
// padding, and ignores whitespace that clients wrap into long values.
func decodeBase64Lenient(s string) ([]byte, error) {
	s = strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\n', '\r', '\t':
			return -1
		}
		return r
	}, s)
	s = strings.TrimRight(s, "=")
	if strings.ContainsAny(s, "-_") {
		return base64.RawURLEncoding.DecodeString(s)
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// MakeDirectory creates a directory and all missing parents inside a workspace.
func MakeDirectory(ctx context.Context, req *mcp.CallToolRequest, input MkdirInput, wsRoot string) (*mcp.CallToolResult, MkdirOutput, error) {
	absPath, pathErr := resolveWorkspacePath(wsRoot, input.Path)
	if pathErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(pathErr)
		return result, MkdirOutput{}, nil
	}

	if err := os.MkdirAll(absPath, 0755); err != nil {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("failed to create directory: %v", err))
		return result, MkdirOutput{}, nil
	}

	recordChange(ctx, ChangeMkdir, wsRoot, input.Path, 0, "")

	result := fmt.Sprintf("Created directory %s.", input.Path)
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: result}},
	}, MkdirOutput{Result: result}, nil
}

// MovePath moves or renames a file/directory inside a workspace.
func MovePath(ctx context.Context, req *mcp.CallToolRequest, input MoveInput, wsRoot string) (*mcp.CallToolResult, MoveOutput, error) {
	sourceAbs, sourceErr := resolveEntryPath(wsRoot, input.SourcePath)
	if sourceErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(sourceErr)
		return result, MoveOutput{}, nil
	}
	targetAbs, targetErr := resolveEntryPath(wsRoot, input.TargetPath)
	if targetErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(targetErr)
		return result, MoveOutput{}, nil
	}

	// Both ends are held, since a move is only safe if neither the thing being
	// moved nor the place it is going changes underneath it.
	release, lockErr := lockPaths(ctx, CallerName(ctx), defaultLockWait, sourceAbs, targetAbs)
	if lockErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(lockErr)
		return result, MoveOutput{}, nil
	}
	defer release()

	if _, err := os.Stat(sourceAbs); err != nil {
		result := &mcp.CallToolResult{}
		if os.IsNotExist(err) {
			result.SetError(fmt.Errorf("source not found: %s", input.SourcePath))
		} else {
			result.SetError(fmt.Errorf("failed to stat source: %v", err))
		}
		return result, MoveOutput{}, nil
	}

	caseOnly, endsErr := checkMoveEnds(sourceAbs, targetAbs, input)
	if endsErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(endsErr)
		return result, MoveOutput{}, nil
	}

	if caseOnly {
		// The same entry under a new spelling: renamed in place, since the
		// "existing target" is the source itself.
	} else if _, err := os.Stat(targetAbs); err == nil {
		if !input.Overwrite {
			result := &mcp.CallToolResult{}
			if info, infoErr := os.Stat(targetAbs); infoErr == nil && info.IsDir() {
				result.SetError(fmt.Errorf("target already exists: %s, a directory; pass overwrite true to replace it, or name the path inside it (%s/%s)",
					input.TargetPath, strings.TrimRight(filepath.ToSlash(input.TargetPath), "/"), filepath.Base(sourceAbs)))
			} else {
				result.SetError(fmt.Errorf("target already exists: %s; pass overwrite true to replace it", input.TargetPath))
			}
			return result, MoveOutput{}, nil
		}
		if err := os.RemoveAll(targetAbs); err != nil {
			result := &mcp.CallToolResult{}
			result.SetError(fmt.Errorf("failed to remove existing target: %v", err))
			return result, MoveOutput{}, nil
		}
	} else if !os.IsNotExist(err) {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("failed to stat target: %v", err))
		return result, MoveOutput{}, nil
	}

	if err := os.MkdirAll(filepath.Dir(targetAbs), 0755); err != nil {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("failed to create target parent directory: %v", err))
		return result, MoveOutput{}, nil
	}

	if err := os.Rename(sourceAbs, targetAbs); err != nil {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("failed to move path: %v", err))
		return result, MoveOutput{}, nil
	}

	movedBytes := int64(0)
	if info, statErr := os.Stat(targetAbs); statErr == nil && !info.IsDir() {
		movedBytes = info.Size()
	}
	note := otherWriter(ctx, wsRoot, input.SourcePath, input.TargetPath)
	recordMove(ctx, wsRoot, input.SourcePath, input.TargetPath, movedBytes)

	result := fmt.Sprintf("Moved %s to %s.", input.SourcePath, input.TargetPath)
	if note != "" {
		result += "\n" + note
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: result}},
	}, MoveOutput{Result: result}, nil
}

// EditInput represents an edit operation.
type EditInput struct {
	WorkspaceID         string      `json:"workspaceId"`
	Path                string      `json:"path" jsonschema:"File relative to the workspace root."`
	Edits               []EditBlock `json:"edits,omitempty" jsonschema:"Several edits, applied all or none. For one, pass oldText and newText at the top level instead."`
	OldText             string      `json:"oldText,omitempty" jsonschema:"Exact text to replace (one edit; see edits for several)."`
	NewText             string      `json:"newText,omitempty" jsonschema:"Replacement text; empty deletes the match."`
	OldTextBase64       string      `json:"oldTextBase64,omitempty" jsonschema:"oldText base64 encoded, to avoid JSON escaping."`
	NewTextBase64       string      `json:"newTextBase64,omitempty" jsonschema:"newText base64 encoded."`
	ReplaceAll          bool        `json:"replaceAll,omitempty" jsonschema:"Replace every occurrence."`
	ExpectedOccurrences int         `json:"expectedOccurrences,omitempty" jsonschema:"Fail unless exactly this many occurrences match."`
	DryRun              bool        `json:"dryRun,omitempty" jsonschema:"Show where each edit would land without writing."`
	ExpectedSha256      string      `json:"expectedSha256,omitempty" jsonschema:"sha256 from your last read, write or edit (or its 12-character prefix): a file changed since is refused, not overwritten."`
	ExpectedModifiedAt  string      `json:"expectedModifiedAt,omitempty" jsonschema:"Older precondition: modifiedAt from your last read (prefer expectedSha256)."`
}

// EditBlock represents a single find-and-replace operation.
type EditBlock struct {
	OldText             string `json:"oldText,omitempty" jsonschema:"Exact text to replace; it must match once unless replaceAll or expectedOccurrences. Line endings and trailing spaces are forgiven when nothing matches exactly."`
	NewText             string `json:"newText,omitempty" jsonschema:"Replacement text."`
	OldTextBase64       string `json:"oldTextBase64,omitempty" jsonschema:"oldText base64 encoded, to avoid JSON escaping."`
	NewTextBase64       string `json:"newTextBase64,omitempty" jsonschema:"newText base64 encoded."`
	ReplaceAll          bool   `json:"replaceAll,omitempty" jsonschema:"Replace every occurrence."`
	ExpectedOccurrences int    `json:"expectedOccurrences,omitempty" jsonschema:"Replace exactly this many occurrences, failing on any other count."`
}

// EditOutput represents the output for the edit tool.
type EditOutput struct {
	Status     string      `json:"status" jsonschema:"applied, dry_run, or failed."`
	Result     string      `json:"-"`
	Path       string      `json:"path" jsonschema:"Path that was edited, relative to the workspace root."`
	Applied    bool        `json:"applied,omitempty" jsonschema:"Whether the file on disk changed. False for a dry run and for every failure: edit is all or nothing, so a failed call never leaves part of the batch applied."`
	Edits      []EditMatch `json:"-"` // the text result already reports each edit
	Bytes      int64       `json:"bytes,omitempty" jsonschema:"Size on disk after the edit, or the size the file would have had for a dry run."`
	Sha256     string      `json:"sha256,omitempty" jsonschema:"SHA-256 of the file as now stored on disk. Pass it as expectedSha256 on your next edit of this file. Empty for a dry run or a failure."`
	ModifiedAt string      `json:"modifiedAt,omitempty" jsonschema:"Modification time after the edit, RFC 3339 in UTC. Empty for a dry run or a failure."`
}

// EditMatch reports what happened to one requested edit.
type EditMatch struct {
	Index       int    `json:"index" jsonschema:"1-based position of this edit in the edits array."`
	Status      string `json:"status" jsonschema:"matched, failed, or not_attempted."`
	How         string `json:"how,omitempty" jsonschema:"How it matched: exact match, or matched ignoring trailing whitespace."`
	Occurrences int    `json:"occurrences,omitempty" jsonschema:"How many occurrences of oldText this edit matched."`
	Lines       []int  `json:"lines,omitempty" jsonschema:"1-based line numbers where this edit matched."`
}

// EditFile performs find-and-replace edits on a file.
func EditFile(ctx context.Context, req *mcp.CallToolRequest, input EditInput, wsRoot string) (*mcp.CallToolResult, EditOutput, error) {
	blocks, blockErr := canonicalEdits(input)
	if blockErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(blockErr)
		return result, EditOutput{Status: "failed"}, nil
	}
	input.Edits = blocks
	displayPath := normalizeRelativePath(input.Path)
	absPath, pathErr := resolveEntryPath(wsRoot, input.Path)
	if pathErr == nil {
		// A symlink is edited through, not replaced by a plain file.
		absPath, pathErr = linkTarget(wsRoot, absPath)
	}
	if pathErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(pathErr)
		return result, EditOutput{Status: "failed", Result: pathErr.Error(), Path: displayPath}, nil
	}

	// An edit is a read, a rewrite and a write. Holding the path for all three
	// is what stops a second agent's edit from being computed against text that
	// no longer exists by the time it is written.
	release, lockErr := lockPath(ctx, absPath, CallerName(ctx), defaultLockWait)
	if lockErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(lockErr)
		return result, EditOutput{Status: "failed", Result: lockErr.Error(), Path: displayPath}, nil
	}
	defer release()

	// Checked before the file is even read, so that a file which moved under the
	// caller is reported as exactly that rather than as a text mismatch.
	want := precondition{Sha256: input.ExpectedSha256, ModifiedAt: input.ExpectedModifiedAt}
	if err := want.check(absPath, input.Path); err != nil {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, EditOutput{Status: "failed", Result: err.Error(), Path: displayPath}, nil
	}

	data, err := os.ReadFile(absPath)
	if err != nil {
		result := &mcp.CallToolResult{}
		if os.IsNotExist(err) {
			result.SetError(editTargetNotFound(input.Path))
		} else {
			result.SetError(fmt.Errorf("failed to read file: %v", err))
		}
		return result, EditOutput{}, nil
	}

	if len(input.Edits) == 0 {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("edits must not be empty"))
		return result, EditOutput{}, nil
	}

	original := string(data)

	// A file that mixes CRLF and LF is matched byte for byte, so that lines the
	// caller did not touch keep the ending they already had.
	mixed := hasMixedLineEndings(original)
	ending := detectLineEnding(original)

	content := original
	if !mixed {
		content = normalizeNewlines(original)
	}
	before := content

	attempts := make([]editAttempt, 0, len(input.Edits))
	notes := make([]string, 0, len(input.Edits))
	for i, edit := range input.Edits {
		if !mixed {
			// The file is edited as LF and converted back at the end, so text
			// that already carries CRLF would come out as CR CR LF.
			edit.OldText = normalizeNewlines(edit.OldText)
			edit.NewText = normalizeNewlines(edit.NewText)
		}
		updated, attempt, editErr := applyEdit(content, edit, i+1, input.Path, original, !mixed)
		attempts = append(attempts, attempt)
		if editErr != nil {
			// Every later edit is reported as untried, so the caller can tell
			// "this one is wrong" from "this one was never looked at".
			for j := i + 1; j < len(input.Edits); j++ {
				attempts = append(attempts, editAttempt{index: j + 1, status: matchStatusNotAttempted})
			}
			failure := renderEditFailure(len(input.Edits), attempts, editErr)
			result := &mcp.CallToolResult{}
			result.SetError(failure)
			return result, EditOutput{
				Status:  "failed",
				Result:  failure.Error(),
				Path:    displayPath,
				Applied: false,
				Edits:   editMatches(attempts),
			}, nil
		}
		content = updated
		notes = append(notes, attempt.note())
	}

	if content == before {
		message := fmt.Sprintf("no changes made to file: all %d edit(s) matched %s, but newText is identical to the text it replaced, so the file was left untouched",
			len(input.Edits), displayPath)
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("%s", message))
		return result, EditOutput{
			Status:  "failed",
			Result:  message,
			Path:    displayPath,
			Applied: false,
			Edits:   editMatches(attempts),
		}, nil
	}

	output := content
	if !mixed {
		output = restoreLineEndings(content, ending)
	}
	detail := strings.Join(notes, "\n")

	if input.DryRun {
		message := fmt.Sprintf("Dry run for %s: %d edit(s) would apply, %d bytes.\n%s",
			input.Path, len(input.Edits), len(output), detail)
		message += "\nNothing was written. Re-issue the same call without dryRun to apply it."
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: message},
			},
		}, EditOutput{
			Status:  "dry_run",
			Result:  message,
			Path:    displayPath,
			Applied: false,
			Edits:   editMatches(attempts),
			Bytes:   int64(len(output)),
		}, nil
	}

	written, err := writeFileAtomic(absPath, []byte(output))
	if err != nil {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, EditOutput{Status: "failed", Path: displayPath, Edits: editMatches(attempts)}, nil
	}

	note := otherWriter(ctx, wsRoot, input.Path)
	recordChange(ctx, ChangeEdit, wsRoot, input.Path, written, fmt.Sprintf("%d edit(s)", len(input.Edits)))
	state, _ := statFile(absPath)

	// Only the edits with something to say are itemised: a batch of thirty
	// plain exact matches needs one line, not thirty.
	var remarkable []string
	for _, attempt := range attempts {
		if attempt.remarkable() {
			remarkable = append(remarkable, attempt.note())
		}
	}
	message := fmt.Sprintf("Edited %s: %d edit(s), %d bytes. sha256 %s",
		input.Path, len(input.Edits), written, shortSha(state.Sha256))
	if len(remarkable) > 0 {
		message += "\n" + strings.Join(remarkable, "\n")
	}
	if note != "" {
		message += "\n" + note
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: message},
		},
	}, EditOutput{
		Status:     "applied",
		Result:     message,
		Path:       displayPath,
		Applied:    true,
		Edits:      editMatches(attempts),
		Bytes:      written,
		Sha256:     state.Sha256,
		ModifiedAt: state.ModifiedAt,
	}, nil
}

// editMatches exposes the per-edit outcomes in the tool's output schema.
func editMatches(attempts []editAttempt) []EditMatch {
	matches := make([]EditMatch, 0, len(attempts))
	for _, attempt := range attempts {
		matches = append(matches, EditMatch{
			Index:       attempt.index,
			Status:      attempt.status,
			How:         attempt.how,
			Occurrences: attempt.occurrences,
			Lines:       attempt.lines,
		})
	}
	return matches
}

// maxGrepContextLines caps how many lines of context one match may carry, so
// a wide context cannot turn a small search into a whole-file dump.
const maxGrepContextLines = 10

// contextLine is a line held back as possible leading context for a match that
// has not happened yet.
type contextLine struct {
	number int
	text   string
}

// GrepInput represents the input for the grep tool.
type GrepInput struct {
	WorkspaceID     string `json:"workspaceId"`
	Pattern         string `json:"pattern" jsonschema:"Search pattern, as a Go regular expression."`
	Path            string `json:"path,omitempty" jsonschema:"Folder to search in, relative to the workspace root."`
	Include         string `json:"include,omitempty" jsonschema:"Glob for the file names to search, e.g. *.go."`
	CaseInsensitive bool   `json:"caseInsensitive,omitempty" jsonschema:"Match without regard to case."`
	ContextLines    int    `json:"contextLines,omitempty" jsonschema:"Lines of context around each match, up to 10."`
	MaxMatches      int    `json:"maxMatches,omitempty" jsonschema:"Stop after this many matches: 100 by default, at most 500."`
}

// GrepOutput represents the output for the grep tool.
type GrepOutput struct {
	Result        string `json:"-"`
	Matches       int    `json:"matches" jsonschema:"Number of matching lines found."`
	FilesSearched int    `json:"filesSearched" jsonschema:"How many files were actually opened and scanned. Zero matches out of zero files searched says nothing about the pattern: the path, the include glob or the skip list excluded everything."`
	FilesMatched  int    `json:"filesMatched" jsonschema:"How many distinct files contained at least one match."`
	FilesSkipped  int    `json:"filesSkipped,omitempty" jsonschema:"How many files were skipped for being too large, binary, unreadable, or unscannable. Version control, dependency and build-cache directories are skipped without being counted here."`
	SearchRoot    string `json:"searchRoot" jsonschema:"The path the search actually walked, relative to the workspace root."`
	Complete      bool   `json:"complete" jsonschema:"Whether the walk finished without a cap, timeout, cancellation, missing root, or filesystem read error."`
	StopReason    string `json:"stopReason,omitempty" jsonschema:"Machine-readable reason the search is incomplete: max_matches, timeout, cancelled, missing_root, scan_errors, or walk_errors. Multiple reasons are comma separated."`
	Truncated     bool   `json:"truncated,omitempty" jsonschema:"Whether the search stopped early at maxMatches, on timeout, or on cancellation, meaning more matches may exist."`
	TimedOut      bool   `json:"timedOut,omitempty" jsonschema:"Whether the filesystem walk hit its 20-second time budget."`
	Cancelled     bool   `json:"cancelled,omitempty" jsonschema:"Whether the request context was cancelled before the walk finished."`
}

// physicalWalkRoot follows a symlink only when it is the explicitly requested
// search root. Nested symlinked directories remain untraversed, avoiding cycles,
// while a configured workspace root that is itself a symlink still works.
func physicalWalkRoot(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path
	}
	return resolved
}

// displayPathForWalk maps a path under a physical walk root back through the
// caller's lexical scope, so every result remains ready to pass to read.
func displayPathForWalk(searchRoot, walkRoot, entryPath string) (string, error) {
	rel, err := filepath.Rel(walkRoot, entryPath)
	if err != nil {
		return "", err
	}
	if rel == "." {
		return searchRoot, nil
	}
	rel = filepath.ToSlash(rel)
	if searchRoot == "." {
		return rel, nil
	}
	return strings.TrimSuffix(searchRoot, "/") + "/" + rel, nil
}

// GrepFiles searches file contents for a pattern.
func GrepFiles(ctx context.Context, req *mcp.CallToolRequest, input GrepInput, wsRoot string) (*mcp.CallToolResult, GrepOutput, error) {
	searchRoot := "."
	if input.Path != "" {
		searchRoot = normalizeRelativePath(input.Path)
	}
	searchPath, pathErr := resolveWorkspacePath(wsRoot, input.Path)
	if pathErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(pathErr)
		return result, GrepOutput{}, nil
	}

	pattern := input.Pattern
	if input.CaseInsensitive {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		result := &mcp.CallToolResult{}
		result.SetError(regexProblem(err))
		return result, GrepOutput{}, nil
	}
	if input.Include != "" {
		if _, err := filepath.Match(input.Include, "probe"); err != nil {
			result := &mcp.CallToolResult{}
			result.SetError(fmt.Errorf("invalid include glob %q: %v", input.Include, err))
			return result, GrepOutput{}, nil
		}
	}

	contextLines := input.ContextLines
	if contextLines < 0 {
		contextLines = 0
	}
	if contextLines > maxGrepContextLines {
		contextLines = maxGrepContextLines
	}
	matchCap := defaultSearchMatches
	if input.MaxMatches > 0 {
		matchCap = min(input.MaxMatches, maxSearchMatches)
	}

	var lines []string
	matches := 0
	skipped := 0
	filesSearched := 0
	filesWithMatches := 0
	scanErrors := 0
	walkErrors := 0
	capped := false
	timedOut := false
	cancelled := false
	start := time.Now()

	_, statErr := os.Stat(searchPath)
	rootMissing := os.IsNotExist(statErr)
	if statErr != nil && !rootMissing {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("failed to inspect search root %s: %v", searchRoot, statErr))
		return result, GrepOutput{}, nil
	}

	walkRoot := searchPath
	var protected protectedWalk
	if !rootMissing {
		walkRoot = physicalWalkRoot(searchPath)
		if protected, err = newProtectedWalk(walkRoot); err != nil {
			result := &mcp.CallToolResult{}
			result.SetError(err)
			return result, GrepOutput{}, nil
		}
	}

	// ripgrep searches a large tree in a fraction of the time a single
	// threaded walk takes, so it is asked first. It renders its answer exactly
	// the way the walk below does, and when it is missing, refuses the pattern,
	// or dies mid-stream it says it did not answer, leaving the native walk to
	// produce the result. Nothing about a result depends on it being installed.
	if !rootMissing {
		if fast, ok := ripgrepGrep(ctx, input, searchRoot, walkRoot, protected, contextLines, matchCap); ok {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: fast.Result}},
			}, fast, nil
		}
	}

	if !rootMissing {
		// One scan buffer serves every file. Allocating 64 KiB per file made
		// the buffers, not the search, the dominant cost on a large tree.
		scanBuf := make([]byte, 0, 64*1024)
		walkErr := filepath.WalkDir(walkRoot, func(path string, entry fs.DirEntry, visitErr error) error {
			if visitErr != nil {
				walkErrors++
				return nil
			}
			if ctx.Err() != nil {
				cancelled = true
				return filepath.SkipAll
			}
			if time.Since(start) > searchWalkTimeout {
				timedOut = true
				return filepath.SkipAll
			}
			if matches >= matchCap {
				capped = true
				return filepath.SkipAll
			}
			if protected.covers(path) {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.IsDir() {
				if skippedDirs[entry.Name()] || (path != walkRoot && workspace.IsCacheDir(path)) {
					return filepath.SkipDir
				}
				return nil
			}
			// A symlink is not followed, as ripgrep does not follow one: its
			// target can be anywhere, outside every root included.
			if entry.Type()&fs.ModeSymlink != 0 {
				return nil
			}
			if input.Include != "" {
				ok, _ := filepath.Match(input.Include, entry.Name())
				if !ok {
					return nil
				}
			}
			display, displayErr := displayPathForWalk(searchRoot, walkRoot, path)
			if displayErr != nil {
				walkErrors++
				return nil
			}
			info, infoErr := entry.Info()
			if infoErr != nil {
				skipped++
				walkErrors++
				return nil
			}
			if info.Size() > maxSearchFileBytes || looksBinaryPath(path) {
				skipped++
				return nil
			}

			file, openErr := os.Open(path)
			if openErr != nil {
				skipped++
				walkErrors++
				return nil
			}
			filesSearched++

			scanner := bufio.NewScanner(file)
			scanner.Buffer(scanBuf, maxSearchFileBytes+1)

			// before holds candidate leading context, trailing counts the context
			// lines still owed after a match, and lastPrinted avoids duplicates.
			var before []contextLine
			trailing := 0
			lastPrinted := 0
			lineNo := 0
			fileHadMatch := false

		scanLoop:
			for scanner.Scan() {
				lineNo++
				// Lines are matched as bytes and only copied into a string when
				// they are printed or kept as context, which is a small fraction
				// of the lines in a typical search.
				raw := scanner.Bytes()
				switch {
				case re.Match(raw):
					text := clipLineBytes(raw)
					if !fileHadMatch {
						fileHadMatch = true
						filesWithMatches++
					}
					for _, held := range before {
						if held.number <= lastPrinted {
							continue
						}
						if lastPrinted > 0 && held.number > lastPrinted+1 {
							lines = append(lines, "--")
						}
						lines = append(lines, fmt.Sprintf("%s-%d-%s", display, held.number, held.text))
						lastPrinted = held.number
					}
					before = before[:0]
					if contextLines > 0 && lastPrinted > 0 && lineNo > lastPrinted+1 {
						lines = append(lines, "--")
					}
					lines = append(lines, fmt.Sprintf("%s:%d:%s", display, lineNo, text))
					lastPrinted = lineNo
					trailing = contextLines
					matches++
					if matches >= matchCap {
						capped = true
						break scanLoop
					}
				case trailing > 0:
					lines = append(lines, fmt.Sprintf("%s-%d-%s", display, lineNo, clipLineBytes(raw)))
					lastPrinted = lineNo
					trailing--
				case contextLines > 0:
					if len(before) == contextLines {
						before = before[1:]
					}
					before = append(before, contextLine{number: lineNo, text: clipLineBytes(raw)})
				}
			}

			if scanErr := scanner.Err(); scanErr != nil {
				scanErrors++
				skipped++
			}
			if closeErr := file.Close(); closeErr != nil {
				scanErrors++
			}
			if capped {
				return filepath.SkipAll
			}
			return nil
		})
		if walkErr != nil {
			walkErrors++
		}
	}

	reasons := make([]string, 0, 4)
	if capped {
		reasons = append(reasons, "max_matches")
	}
	if timedOut {
		reasons = append(reasons, "timeout")
	}
	if cancelled {
		reasons = append(reasons, "cancelled")
	}
	if rootMissing {
		reasons = append(reasons, "missing_root")
	}
	if scanErrors > 0 {
		reasons = append(reasons, "scan_errors")
	}
	if walkErrors > 0 {
		reasons = append(reasons, "walk_errors")
	}
	stopReason := strings.Join(reasons, ",")
	complete := len(reasons) == 0
	truncated := capped || timedOut || cancelled

	output := strings.Join(lines, "\n")
	if matches == 0 {
		output = renderGrepMiss(input, searchRoot, rootMissing, filesSearched, skipped)
	} else {
		if capped {
			output += fmt.Sprintf("\n\n[truncated after %d matches]", matchCap)
		}
		if skipped > 0 {
			output += fmt.Sprintf("\n[skipped %d large, binary, or unreadable file(s)]", skipped)
		}
		output += fmt.Sprintf("\n[%d match(es) in %d file(s), %d file(s) searched under %s]",
			matches, filesWithMatches, filesSearched, searchRoot)
	}
	if timedOut {
		output += fmt.Sprintf("\n[search stopped after %s; results are incomplete]", searchWalkTimeout)
	}
	if cancelled {
		output += "\n[search cancelled; results are incomplete]"
	}
	if scanErrors+walkErrors > 0 {
		output += fmt.Sprintf("\n[search had %d filesystem read error(s); results are incomplete]", scanErrors+walkErrors)
	}
	output = truncateOutput(output)

	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: output}},
	}, GrepOutput{
		Result:        output,
		Matches:       matches,
		FilesSearched: filesSearched,
		FilesMatched:  filesWithMatches,
		FilesSkipped:  skipped,
		SearchRoot:    searchRoot,
		Complete:      complete,
		StopReason:    stopReason,
		Truncated:     truncated,
		TimedOut:      timedOut,
		Cancelled:     cancelled,
	}, nil
}

// renderGrepMiss explains a search that found nothing.
func renderGrepMiss(input GrepInput, searchRoot string, rootMissing bool, filesSearched, skipped int) string {
	var report strings.Builder
	fmt.Fprintf(&report, "No matches found for pattern: %s", input.Pattern)

	if rootMissing {
		fmt.Fprintf(&report, "\n  the search root %s does not exist, so no file was opened at all", searchRoot)
		report.WriteString("\n  check the path, or list its parent directory to see what is really there")
		return report.String()
	}

	fmt.Fprintf(&report, "\n  searched %d file(s) under %s", filesSearched, searchRoot)
	if input.Include != "" {
		fmt.Fprintf(&report, ", limited to names matching %s", input.Include)
	}
	if skipped > 0 {
		fmt.Fprintf(&report, "\n  skipped %d file(s) for being too large or binary", skipped)
	}

	if filesSearched == 0 {
		report.WriteString("\n  no file was searched, so this result says nothing about the pattern")
		if input.Include != "" {
			fmt.Fprintf(&report, ": the include glob %s matched no file name", input.Include)
		}
		report.WriteString("\n  note: .git, node_modules and build cache directories are always skipped")
		return report.String()
	}

	if !input.CaseInsensitive {
		report.WriteString("\n  tip: matching is case sensitive unless caseInsensitive is set")
	}
	report.WriteString("\n  tip: pattern is a Go regular expression, so . ( ) [ ] * + ? | need escaping to match literally")
	return report.String()
}

// GlobInput represents the input for the glob tool.
type GlobInput struct {
	WorkspaceID string `json:"workspaceId"`
	Pattern     string `json:"pattern" jsonschema:"File glob pattern."`
	Path        string `json:"path,omitempty" jsonschema:"Folder to search in, relative to the workspace root."`
	MaxResults  int    `json:"maxResults,omitempty" jsonschema:"Stop after this many files: 200 by default, at most 500."`
}

// GlobOutput represents the output for the glob tool.
type GlobOutput struct {
	Result     string   `json:"-"`
	Paths      []string `json:"-"` // the text result already lists them
	Matches    int      `json:"matches" jsonschema:"Number of paths returned."`
	SearchRoot string   `json:"searchRoot" jsonschema:"Path the search actually walked, relative to the workspace root."`
	Complete   bool     `json:"complete" jsonschema:"Whether the walk finished without a cap, timeout, cancellation, missing root, or filesystem error."`
	StopReason string   `json:"stopReason,omitempty" jsonschema:"Machine-readable reason the search is incomplete: max_results, timeout, cancelled, missing_root, or walk_errors. Multiple reasons are comma separated."`
	Truncated  bool     `json:"truncated,omitempty" jsonschema:"Whether the walk stopped early at maxResults, on timeout, or on cancellation."`
	TimedOut   bool     `json:"timedOut,omitempty" jsonschema:"Whether the filesystem walk hit its 20-second time budget."`
	Cancelled  bool     `json:"cancelled,omitempty" jsonschema:"Whether the request context was cancelled before the walk finished."`
}

// FindFiles finds files matching a glob pattern.
func FindFiles(ctx context.Context, req *mcp.CallToolRequest, input GlobInput, wsRoot string) (*mcp.CallToolResult, GlobOutput, error) {
	pattern := normalizeGlobPattern(input.Pattern)
	if pattern == "" {
		pattern = "**/*"
	}
	if _, err := compileGlob(pattern); err != nil {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("invalid glob pattern %q: %s", input.Pattern, globProblem(pattern, err)))
		return result, GlobOutput{}, nil
	}

	searchRoot := "."
	if input.Path != "" {
		searchRoot = normalizeRelativePath(input.Path)
	}
	searchPath, pathErr := resolveWorkspacePath(wsRoot, input.Path)
	if pathErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(pathErr)
		return result, GlobOutput{}, nil
	}
	resultCap := defaultGlobResults
	if input.MaxResults > 0 {
		resultCap = min(input.MaxResults, maxSearchMatches)
	}

	var matches []string
	capped := false
	timedOut := false
	cancelled := false
	walkErrors := 0
	start := time.Now()

	_, statErr := os.Stat(searchPath)
	rootMissing := os.IsNotExist(statErr)
	if statErr != nil && !rootMissing {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("failed to inspect search root %s: %v", searchRoot, statErr))
		return result, GlobOutput{}, nil
	}

	walkRoot := searchPath
	var protected protectedWalk
	if !rootMissing {
		walkRoot = physicalWalkRoot(searchPath)
		var protErr error
		if protected, protErr = newProtectedWalk(walkRoot); protErr != nil {
			result := &mcp.CallToolResult{}
			result.SetError(protErr)
			return result, GlobOutput{}, nil
		}
	}

	// fd enumerates a tree much faster than this walk does, so it is used as
	// the enumerator when it is installed. What a pattern means is still
	// decided by MatchGlob below, because two glob implementations disagreeing
	// about a corner case would be worse than a slow walk.
	if !rootMissing {
		if fast, ok := fdGlob(ctx, input, pattern, searchRoot, walkRoot, resultCap); ok {
			return &mcp.CallToolResult{
				Content: []mcp.Content{&mcp.TextContent{Text: fast.Result}},
			}, fast, nil
		}
	}

	if !rootMissing {
		walkErr := filepath.WalkDir(walkRoot, func(entryPath string, entry fs.DirEntry, visitErr error) error {
			if visitErr != nil {
				walkErrors++
				return nil
			}
			if ctx.Err() != nil {
				cancelled = true
				return filepath.SkipAll
			}
			if time.Since(start) > searchWalkTimeout {
				timedOut = true
				return filepath.SkipAll
			}
			if protected.covers(entryPath) {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.IsDir() {
				// Never skip the directory the caller explicitly scoped to.
				if entryPath != walkRoot && (skippedDirs[entry.Name()] || workspace.IsCacheDir(entryPath)) {
					return filepath.SkipDir
				}
				return nil
			}

			// The pattern is matched against the path relative to the search
			// scope; results stay relative to the workspace root.
			rel, relErr := filepath.Rel(walkRoot, entryPath)
			if relErr != nil || !MatchGlob(pattern, filepath.ToSlash(rel)) {
				if relErr != nil {
					walkErrors++
				}
				return nil
			}

			reported, reportErr := displayPathForWalk(searchRoot, walkRoot, entryPath)
			if reportErr != nil {
				walkErrors++
				return nil
			}
			matches = append(matches, reported)
			if len(matches) >= resultCap {
				capped = true
				return filepath.SkipAll
			}
			return nil
		})
		if walkErr != nil {
			walkErrors++
		}
	}

	reasons := make([]string, 0, 4)
	if capped {
		reasons = append(reasons, "max_results")
	}
	if timedOut {
		reasons = append(reasons, "timeout")
	}
	if cancelled {
		reasons = append(reasons, "cancelled")
	}
	if rootMissing {
		reasons = append(reasons, "missing_root")
	}
	if walkErrors > 0 {
		reasons = append(reasons, "walk_errors")
	}
	stopReason := strings.Join(reasons, ",")
	complete := len(reasons) == 0
	truncated := capped || timedOut || cancelled

	result := strings.Join(matches, "\n")
	if result == "" {
		if rootMissing {
			result = fmt.Sprintf("No files found matching %s: search root %s does not exist", input.Pattern, searchRoot)
		} else {
			result = fmt.Sprintf("No files found matching: %s (searched %s)", input.Pattern, searchRoot)
		}
	}
	if capped {
		result += fmt.Sprintf("\n\n[truncated after %d files]", resultCap)
	}
	if timedOut {
		result += fmt.Sprintf("\n[search stopped after %s; results are incomplete]", searchWalkTimeout)
	}
	if cancelled {
		result += "\n[search cancelled; results are incomplete]"
	}
	if walkErrors > 0 {
		result += fmt.Sprintf("\n[search had %d filesystem error(s); results are incomplete]", walkErrors)
	}
	result = truncateOutput(result)

	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: result}},
	}, GlobOutput{
		Result:     result,
		Paths:      matches,
		Matches:    len(matches),
		SearchRoot: searchRoot,
		Complete:   complete,
		StopReason: stopReason,
		Truncated:  truncated,
		TimedOut:   timedOut,
		Cancelled:  cancelled,
	}, nil
}

const (
	defaultLsLimit = 200
	maxLsLimit     = 500
)

// LsInput represents the input for the ls tool.
type LsInput struct {
	WorkspaceID string `json:"workspaceId"`
	Path        string `json:"path" jsonschema:"Directory relative to the workspace root (. for the root)."`
	Details     bool   `json:"details,omitempty" jsonschema:"Add each entry's modification time to the text."`
	Offset      int    `json:"offset,omitempty" jsonschema:"Entry to start at, from 0: pass nextOffset to continue."`
	Limit       int    `json:"limit,omitempty" jsonschema:"Entries to return: 200 by default, at most 500."`
}

// LsEntry is one directory entry described in full, so that a provenance or
// conflict check never has to fall back to the shell for a timestamp.
type LsEntry struct {
	Name       string `json:"name" jsonschema:"Entry name, with no path attached."`
	Path       string `json:"path" jsonschema:"Path relative to the workspace root, ready to pass to read or edit."`
	Type       string `json:"type" jsonschema:"file, dir, symlink or other."`
	Size       int64  `json:"size" jsonschema:"Size in bytes. Not meaningful for directories."`
	ModifiedAt string `json:"modifiedAt" jsonschema:"Modification time, RFC 3339 in UTC."`
}

// LsOutput represents the output for the ls tool.
type LsOutput struct {
	Result       string    `json:"-"`
	Path         string    `json:"path" jsonschema:"Directory that was listed, relative to the workspace root."`
	Entries      []LsEntry `json:"-"` // the text listing already carries them
	Offset       int       `json:"offset" jsonschema:"Zero-based offset used for this page."`
	Returned     int       `json:"returned" jsonschema:"Number of entries returned in this page."`
	TotalEntries int       `json:"totalEntries" jsonschema:"Total entries in the directory."`
	NextOffset   int       `json:"nextOffset" jsonschema:"Offset to pass on the next call. Zero when this was the final page."`
	Truncated    bool      `json:"truncated,omitempty" jsonschema:"Whether more entries remain after this page."`
	Files        int       `json:"files" jsonschema:"Total regular files in the directory, including pages not returned."`
	Directories  int       `json:"directories" jsonschema:"Total directories in the directory, including pages not returned."`
}

// ListDirectory lists one bounded page of a directory.
func ListDirectory(ctx context.Context, req *mcp.CallToolRequest, input LsInput, wsRoot string) (*mcp.CallToolResult, LsOutput, error) {
	absPath, pathErr := resolveWorkspacePath(wsRoot, input.Path)
	if pathErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(pathErr)
		return result, LsOutput{}, nil
	}

	entries, err := os.ReadDir(absPath)
	if err != nil {
		// Said in the agent's own path: "open /abs/path: no such file or
		// directory" named a path it never gave.
		shown := normalizeRelativePath(input.Path)
		result := &mcp.CallToolResult{}
		if info, statErr := os.Stat(absPath); statErr == nil && !info.IsDir() {
			result.SetError(fmt.Errorf("%s is a file; read shows it", shown))
		} else if os.IsNotExist(err) {
			result.SetError(fmt.Errorf("directory not found: %s", shown))
		} else {
			result.SetError(fmt.Errorf("failed to read directory: %v", err))
		}
		return result, LsOutput{}, nil
	}

	displayPath := normalizeRelativePath(input.Path)
	offset := input.Offset
	if offset < 0 {
		offset = 0
	}
	if offset > len(entries) {
		offset = len(entries)
	}
	limit := input.Limit
	if limit <= 0 {
		limit = defaultLsLimit
	}
	if limit > maxLsLimit {
		limit = maxLsLimit
	}
	end := offset + limit
	if end > len(entries) {
		end = len(entries)
	}

	out := LsOutput{
		Path:         displayPath,
		Offset:       offset,
		TotalEntries: len(entries),
	}
	for _, entry := range entries {
		switch describeDirEntry(entry) {
		case "dir":
			out.Directories++
		case "file":
			out.Files++
		}
	}

	var lines []string
	for _, entry := range entries[offset:end] {
		name := entry.Name()
		record := LsEntry{
			Name: name,
			Path: joinDisplayPath(displayPath, name),
			Type: describeDirEntry(entry),
		}

		info, infoErr := entry.Info()
		if infoErr != nil {
			out.Entries = append(out.Entries, record)
			lines = append(lines, name)
			continue
		}
		record.Size = info.Size()
		record.ModifiedAt = fingerprintTime(info.ModTime())
		out.Entries = append(out.Entries, record)

		// Compact by default: directories end in a slash, files carry their
		// size, and timestamps only appear when asked for.
		line := name
		if entry.IsDir() {
			line += "/"
		} else {
			line += "  " + formatSize(record.Size)
		}
		if input.Details {
			line += "  " + record.ModifiedAt
		}
		lines = append(lines, line)
	}

	out.Returned = len(out.Entries)
	out.Truncated = end < len(entries)
	if out.Truncated {
		out.NextOffset = end
	}

	result := strings.Join(lines, "\n")
	switch {
	case len(entries) == 0:
		result = fmt.Sprintf("Empty directory: %s has no entries", displayPath)
	case out.Returned == 0:
		result = fmt.Sprintf("No entries at offset %d: %s has %d entries", input.Offset, displayPath, len(entries))
	case out.Truncated:
		result += fmt.Sprintf("\n[entries %d-%d of %d; %d file(s), %d director(ies) total; continue with offset %d]",
			offset+1, end, len(entries), out.Files, out.Directories, out.NextOffset)
	default:
		result += fmt.Sprintf("\n[entries %d-%d of %d; %d file(s), %d director(ies) total; end of directory]",
			offset+1, end, len(entries), out.Files, out.Directories)
	}
	out.Result = truncateOutput(result)

	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: out.Result}},
	}, out, nil
}

// describeDirEntry names an entry's kind for the structured listing.
func describeDirEntry(entry os.DirEntry) string {
	switch {
	case entry.IsDir():
		return "dir"
	case entry.Type()&os.ModeSymlink != 0:
		return "symlink"
	case entry.Type().IsRegular():
		return "file"
	default:
		return "other"
	}
}

// joinDisplayPath builds the workspace relative path of a directory entry.
func joinDisplayPath(dir, name string) string {
	if dir == "" || dir == "." {
		return name
	}
	return dir + "/" + name
}

// BashInput represents the input for the bash tool.
type BashInput struct {
	WorkspaceID      string `json:"workspaceId"`
	Command          string `json:"command" jsonschema:"Shell command to run."`
	WorkingDirectory string `json:"workingDirectory,omitempty" jsonschema:"Folder to run in, relative to the workspace root."`
	Timeout          int    `json:"timeout,omitempty" jsonschema:"Seconds before a foreground command is killed (default 30); over 120 runs in background."`
	MaxOutputBytes   int    `json:"maxOutputBytes,omitempty" jsonschema:"Foreground output kept: 32768 by default, at most 131072; the middle is cut."`
	Background       bool   `json:"background,omitempty" jsonschema:"Return a jobId at once and keep running (servers, long builds); follow it with job_status."`
	Slot             string `json:"slot,omitempty" jsonschema:"heavy, light or quiet (alone): queue, then run."`
	Item             string `json:"item,omitempty" jsonschema:"With slot: its TODO item; the lead's merge check: merge (goes first)."`
}

// BashOutput represents the output for the bash tool.
type BashOutput struct {
	Result          string `json:"-"`
	OutputBytes     int64  `json:"outputBytes,omitempty" jsonschema:"Total bytes the foreground command printed before any output was omitted. Zero for a background job."`
	OutputLimit     int    `json:"outputLimit,omitempty" jsonschema:"Foreground command-output budget applied to this call. Zero for a background job."`
	OmittedBytes    int64  `json:"omittedBytes,omitempty" jsonschema:"Middle command-output bytes omitted from the foreground result. The result still contains the beginning and end."`
	OutputTruncated bool   `json:"outputTruncated,omitempty" jsonschema:"Whether the foreground result omitted command output because it exceeded outputLimit."`
	JobID           string `json:"jobId,omitempty" jsonschema:"Identifier of the background job, set only when the command was started in the background."`
	Status          string `json:"status,omitempty" jsonschema:"State of the background job right after it started."`
}

// RunBash executes a shell command in the shell reported by currentShell:
// the configured one when it is installed, otherwise the best one detected on
// this machine.
func RunBash(ctx context.Context, req *mcp.CallToolRequest, input BashInput, wsRoot string) (*mcp.CallToolResult, BashOutput, error) {
	cwd, pathErr := resolveWorkspacePath(wsRoot, input.WorkingDirectory)
	if pathErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(pathErr)
		return result, BashOutput{}, nil
	}
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("working directory is not an existing directory: %s", input.WorkingDirectory))
		return result, BashOutput{}, nil
	}

	sel := currentShell()
	if sel.err != nil {
		result := &mcp.CallToolResult{}
		result.SetError(sel.err)
		return result, BashOutput{}, nil
	}

	// A command that asks for more time than a foreground call can survive is
	// started as a background job instead. The client abandons a request that
	// long, and an abandoned request loses every line the command printed,
	// which is the worst of both outcomes.
	if strings.TrimSpace(input.Slot) != "" {
		class, err := slots.ParseClass(input.Slot)
		if err != nil {
			result := &mcp.CallToolResult{}
			result.SetError(err)
			return result, BashOutput{}, nil
		}
		return startSlotBash(ctx, agentFrom(ctx).ID, cwd, sel, input, class)
	}
	if input.Background || input.Timeout > maxSyncCommandTimeout {
		return startBackgroundBash(agentFrom(ctx).ID, cwd, sel, input)
	}

	timeout := normalizeTimeout(input.Timeout)
	outputLimit := normalizeCommandOutputLimit(input.MaxOutputBytes)
	res := runCommand(ctx, cwd, sel.shell.Path, shellArgs(sel.shell, input.Command), timeout, outputLimit)

	if res.timedOut {
		report := timeoutReport(res.output, timeout)
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: report},
			},
			IsError: true,
		}, bashOutput(report, res.outputBytes, outputLimit, res.omittedBytes, res.outputTruncated), nil
	}

	if res.startFailed {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("command failed to start: %v", res.err))
		return result, BashOutput{}, nil
	}

	report := res.output
	if strings.TrimSpace(report) == "" {
		report = "(no output)"
	}
	switch {
	case res.exitCode > 0:
		report += fmt.Sprintf("\n[exit code: %d]", res.exitCode)
	case res.exitCode < 0 && res.err != nil:
		report += fmt.Sprintf("\n[terminated: %v]", res.err)
	}
	report = truncateOutput(report)

	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: report},
		},
	}, bashOutput(report, res.outputBytes, outputLimit, res.omittedBytes, res.outputTruncated), nil
}

// bashOutput is the structured half of a foreground answer. The sizes only
// say something when output was cut; otherwise the text is all of it, and
// repeating its size and the budget on every call costs tokens for nothing.
func bashOutput(report string, printed int64, limit int, omitted int64, cut bool) BashOutput {
	out := BashOutput{Result: report}
	if cut || omitted > 0 {
		out.OutputBytes, out.OutputLimit, out.OmittedBytes, out.OutputTruncated = printed, limit, omitted, true
	}
	return out
}

// startBackgroundBash hands a command to the job registry and returns at once,
// so the caller keeps a jobId even when the command outlives the request that
// started it. The job is the caller's: only its replies tell when it ends.
func startBackgroundBash(owner, cwd string, sel shellSelection, input BashInput) (*mcp.CallToolResult, BashOutput, error) {
	timeout := normalizeJobTimeout(input.Timeout)

	j, err := backgroundJobs.start(owner, cwd, sel.shell.Path, sel.shell.Path,
		shellArgs(sel.shell, input.Command), input.Command, timeout)
	if err != nil {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("command failed to start: %v", err))
		return result, BashOutput{}, nil
	}

	// The caller just sent the command, so echoing it back only costs tokens.
	report := fmt.Sprintf("Started %s (timeout %ds). Next: job_status {\"jobId\":%q,\"wait\":%d}; stop with job_kill.",
		j.id, timeout, j.id, maxJobWaitSeconds)

	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: report},
		},
	}, BashOutput{Result: report, JobID: j.id, Status: JobRunning}, nil
}

// --- helpers ---

func formatSize(size int64) string {
	const unit = 1024
	if size < unit {
		return fmt.Sprintf("%d B", size)
	}
	div, exp := int64(unit), 0
	for n := size / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(size)/float64(div), "KMGT"[exp])
}

func truncateOutput(s string) string {
	if len(s) <= maxToolOutputBytes {
		return s
	}
	return s[:maxToolOutputBytes] + fmt.Sprintf("\n\n[output truncated after %d bytes]", maxToolOutputBytes)
}

func looksBinaryPath(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".exe", ".dll", ".so", ".dylib", ".bin", ".obj", ".o", ".a",
		".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".pdf",
		".zip", ".tar", ".gz", ".7z", ".rar",
		".db", ".sqlite", ".sqlite3", ".wasm":
		return true
	default:
		return false
	}
}

// canonicalEdits turns whatever shape the caller used into the one shape the
// edit engine understands: a list of blocks with plain text. It accepts the
// edits array, or a single edit at the top level, and decodes base64 forms.
// Being lenient here removes the JSON-escaping burden from the caller without
// touching how edits are matched.
func canonicalEdits(input EditInput) ([]EditBlock, error) {
	topLevel := input.OldText != "" || input.OldTextBase64 != "" || input.NewText != "" || input.NewTextBase64 != ""
	if topLevel && len(input.Edits) > 0 {
		return nil, fmt.Errorf("pass either edits or a top-level oldText/newText, not both")
	}
	blocks := input.Edits
	if topLevel {
		blocks = []EditBlock{{
			OldText: input.OldText, NewText: input.NewText,
			OldTextBase64: input.OldTextBase64, NewTextBase64: input.NewTextBase64,
			ReplaceAll: input.ReplaceAll, ExpectedOccurrences: input.ExpectedOccurrences,
		}}
	}
	if len(blocks) == 0 {
		return nil, fmt.Errorf("nothing to edit: pass edits, or oldText and newText for a single edit")
	}
	out := make([]EditBlock, len(blocks))
	for i, b := range blocks {
		if b.OldTextBase64 != "" {
			if b.OldText != "" {
				return nil, fmt.Errorf("edit %d: pass either oldText or oldTextBase64, not both", i+1)
			}
			raw, err := decodeBase64Lenient(b.OldTextBase64)
			if err != nil {
				return nil, fmt.Errorf("edit %d: oldTextBase64 is not valid base64: %v", i+1, err)
			}
			b.OldText = string(raw)
		}
		if b.NewTextBase64 != "" {
			if b.NewText != "" {
				return nil, fmt.Errorf("edit %d: pass either newText or newTextBase64, not both", i+1)
			}
			raw, err := decodeBase64Lenient(b.NewTextBase64)
			if err != nil {
				return nil, fmt.Errorf("edit %d: newTextBase64 is not valid base64: %v", i+1, err)
			}
			b.NewText = string(raw)
		}
		// An empty oldText is left for the edit engine, which reports it per edit.
		b.OldTextBase64, b.NewTextBase64 = "", ""
		out[i] = b
	}
	return out, nil
}
