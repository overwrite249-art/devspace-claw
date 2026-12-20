package tools

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	defaultDownloadChunk = 4 << 20
	maxDownloadChunk     = 8 << 20
)

// DownloadInput asks for one byte range of a file.
type DownloadInput struct {
	WorkspaceID string `json:"workspaceId"`
	Path        string `json:"path" jsonschema:"File relative to the workspace root."`
	Offset      int64  `json:"offset,omitempty" jsonschema:"First byte to return (default 0); pass nextOffset to continue."`
	Length      int    `json:"length,omitempty" jsonschema:"Bytes to return: 4 MiB by default, at most 8 MiB."`
}

// DownloadOutput carries the bytes in structured output only; the text result
// is a one-line summary, so a large chunk never lands in an agent's context.
type DownloadOutput struct {
	Result      string `json:"-"`
	Path        string `json:"path" jsonschema:"Path that was read, relative to the workspace root."`
	Size        int64  `json:"size" jsonschema:"File size in bytes when this chunk was read."`
	ModifiedAt  string `json:"modifiedAt" jsonschema:"Modification time, RFC 3339 in UTC. If it changes between chunks the file changed: start again."`
	Offset      int64  `json:"offset" jsonschema:"First byte of this chunk."`
	Length      int    `json:"length" jsonschema:"Bytes in this chunk."`
	DataBase64  string `json:"dataBase64" jsonschema:"The chunk, standard base64."`
	ChunkSha256 string `json:"chunkSha256" jsonschema:"SHA-256 of this chunk's bytes."`
	EOF         bool   `json:"eof" jsonschema:"True when this chunk reaches the end of the file."`
	NextOffset  int64  `json:"nextOffset,omitempty" jsonschema:"Offset for the next call; absent at the end of the file."`
	Sha256      string `json:"sha256,omitempty" jsonschema:"SHA-256 of the whole file, returned with the final chunk."`
}

func normalizeDownloadLength(n int) int {
	if n <= 0 {
		return defaultDownloadChunk
	}
	if n > maxDownloadChunk {
		return maxDownloadChunk
	}
	return n
}

// Download returns one byte range of a file, binary-safe, for copying files off
// this machine much faster than paging base64 through a shell.
func Download(ctx context.Context, req *mcp.CallToolRequest, input DownloadInput, wsRoot string) (*mcp.CallToolResult, DownloadOutput, error) {
	fail := func(err error) (*mcp.CallToolResult, DownloadOutput, error) {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, DownloadOutput{}, nil
	}
	absPath, err := resolveEntryPath(wsRoot, input.Path)
	if err != nil {
		return fail(err)
	}
	if input.Offset < 0 {
		return fail(fmt.Errorf("offset must be 0 or more, got %d", input.Offset))
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return fail(fmt.Errorf("cannot read %s: %w", input.Path, err))
	}
	if info.IsDir() {
		return fail(fmt.Errorf("%s is a directory; download copies one file (tar it with bash first)", input.Path))
	}
	size := info.Size()
	if input.Offset > size {
		return fail(fmt.Errorf("offset %d is past the end of %s (%d bytes)", input.Offset, input.Path, size))
	}

	file, err := os.Open(absPath)
	if err != nil {
		return fail(fmt.Errorf("cannot open %s: %w", input.Path, err))
	}
	defer func() { _ = file.Close() }()

	want := normalizeDownloadLength(input.Length)
	if rest := size - input.Offset; int64(want) > rest {
		want = int(rest)
	}
	buf := make([]byte, want)
	n, err := file.ReadAt(buf, input.Offset)
	if err != nil && err != io.EOF {
		return fail(fmt.Errorf("reading %s at offset %d: %w", input.Path, input.Offset, err))
	}
	buf = buf[:n]

	end := input.Offset + int64(n)
	out := DownloadOutput{
		Path:        normalizeRelativePath(input.Path),
		Size:        size,
		ModifiedAt:  fingerprintTime(info.ModTime()),
		Offset:      input.Offset,
		Length:      n,
		DataBase64:  base64.StdEncoding.EncodeToString(buf),
		ChunkSha256: hashBytes(buf),
		EOF:         end >= size,
	}
	summary := fmt.Sprintf("Read bytes %d-%d of %s (%d bytes), chunk sha256 %s", input.Offset, end, input.Path, size, shortSha(out.ChunkSha256))
	if out.EOF {
		sum, hashErr := hashFile(absPath)
		if hashErr != nil {
			return fail(fmt.Errorf("hashing %s: %w", input.Path, hashErr))
		}
		out.Sha256 = sum
		summary += fmt.Sprintf("; end of file, file sha256 %s", shortSha(sum))
	} else {
		out.NextOffset = end
		summary += fmt.Sprintf("; continue with offset %d", end)
	}
	summary += ". The bytes are in structured output dataBase64."
	out.Result = summary
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: summary}}}, out, nil
}
