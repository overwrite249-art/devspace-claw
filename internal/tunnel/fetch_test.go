package tunnel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func isolatePath(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
}

// refusingFetcher fails the test if the code tries to download anything.
func refusingFetcher(t *testing.T) Fetcher {
	t.Helper()
	return func(string) (io.ReadCloser, error) {
		t.Error("a download was attempted when an agent was already present")
		return nil, errors.New("must not download")
	}
}

func fetcherFor(data []byte) Fetcher {
	return func(string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(data)), nil
	}
}

func tarGzArchive(t *testing.T, entries map[string]string) []byte {
	t.Helper()

	var buffer bytes.Buffer
	gzipWriter := gzip.NewWriter(&buffer)
	tarWriter := tar.NewWriter(gzipWriter)
	for name, content := range entries {
		header := &tar.Header{
			Name:     name,
			Mode:     0o755,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}
		if err := tarWriter.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if _, err := tarWriter.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func names(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	return got
}

// TestSearchDirsForStaysBesideTheExecutable pins D#1221: a connector is looked
// for only beside the server (and in its tools/ folder), never in a parent
// folder or the working directory. Those are often a project an agent can
// write to, and a cloudflared planted there would run on the next tunnel start.
func TestSearchDirsForStaysBesideTheExecutable(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "project", "build")
	exe := filepath.Join(bin, "mcp-coder")

	got := searchDirsFor(exe)
	want := []string{filepath.Join(bin, "tools"), bin}
	if !slices.Equal(got, want) {
		t.Fatalf("searchDirsFor(%q) = %q, want %q", exe, got, want)
	}
	if got := searchDirsFor(""); len(got) != 0 {
		t.Fatalf("with no executable searchDirsFor = %q, want nothing", got)
	}
}

// TestFindCloudflaredIgnoresTheWorkingDirectory plants a connector where the
// old search looked (the working directory and its tools/ folder) and checks it
// is never chosen.
func TestFindCloudflaredIgnoresTheWorkingDirectory(t *testing.T) {
	isolatePath(t)
	wd := t.TempDir()
	for _, dir := range []string{wd, filepath.Join(wd, "tools")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, name := range cloudflaredNames() {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("planted"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Chdir(wd)

	if got := FindCloudflared(); got != "" {
		t.Fatalf("FindCloudflared() = %q, want nothing: a connector in the working directory must not be run", got)
	}
}
