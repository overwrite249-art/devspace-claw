package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDownloadReassemblesBinaryFile(t *testing.T) {
	root := t.TempDir()
	data := make([]byte, 10000)
	for i := range data {
		data[i] = byte(i * 7) // includes NUL, CR and LF bytes
	}
	if err := os.WriteFile(filepath.Join(root, "blob.bin"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		length int
		calls  int
	}{
		{name: "one chunk by default", length: 0, calls: 1},
		{name: "exact multiple", length: 2500, calls: 4},
		{name: "ragged last chunk", length: 3000, calls: 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []byte
			var offset int64
			calls := 0
			for {
				res, out, err := Download(context.Background(), nil, DownloadInput{Path: "blob.bin", Offset: offset, Length: tt.length}, root)
				if err != nil || (res != nil && res.IsError) {
					t.Fatalf("download failed: %v %s", err, resultError(res))
				}
				chunk, decErr := base64.StdEncoding.DecodeString(out.DataBase64)
				if decErr != nil {
					t.Fatal(decErr)
				}
				if hashBytes(chunk) != out.ChunkSha256 || len(chunk) != out.Length {
					t.Fatalf("chunk at %d does not match its own metadata", offset)
				}
				got = append(got, chunk...)
				calls++
				if out.EOF {
					if out.Sha256 != hashBytes(data) {
						t.Fatalf("final sha256 %s, want the file's", out.Sha256)
					}
					break
				}
				if out.Sha256 != "" {
					t.Fatalf("whole-file sha256 should come only with the final chunk")
				}
				offset = out.NextOffset
			}
			if !bytes.Equal(got, data) {
				t.Fatalf("reassembled %d bytes, want %d identical bytes", len(got), len(data))
			}
			if calls != tt.calls {
				t.Fatalf("took %d calls, want %d", calls, tt.calls)
			}
		})
	}
}

func TestDownloadRejectsBadRequests(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		input DownloadInput
		want  string
	}{
		{name: "missing file", input: DownloadInput{Path: "nope.bin"}, want: "cannot read"},
		{name: "directory", input: DownloadInput{Path: "dir"}, want: "directory"},
		{name: "negative offset", input: DownloadInput{Path: "a.txt", Offset: -1}, want: "offset must be"},
		{name: "offset past end", input: DownloadInput{Path: "a.txt", Offset: 4}, want: "past the end"},
		{name: "outside the root", input: DownloadInput{Path: "../x"}, want: "outside"},
		{name: "empty path", input: DownloadInput{Path: ""}, want: "required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, _, err := Download(context.Background(), nil, tt.input, root)
			if err != nil {
				t.Fatal(err)
			}
			if res == nil || !res.IsError || !strings.Contains(resultError(res), tt.want) {
				t.Fatalf("want an error containing %q, got %s", tt.want, resultError(res))
			}
		})
	}
}

func TestDownloadEmptyFileAndLengthCap(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "empty"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, out, _ := Download(context.Background(), nil, DownloadInput{Path: "empty"}, root)
	if !out.EOF || out.Length != 0 || out.Sha256 != hashBytes(nil) {
		t.Fatalf("empty file: %+v", out)
	}
	if got := normalizeDownloadLength(1 << 30); got != maxDownloadChunk {
		t.Fatalf("cap: got %d", got)
	}
	if got := normalizeDownloadLength(0); got != defaultDownloadChunk {
		t.Fatalf("default: got %d", got)
	}
}
