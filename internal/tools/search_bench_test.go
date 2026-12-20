package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// benchTree builds a source-like tree: 40 directories of 50 files, each file a
// few hundred lines, with one rare needle in a small fraction of them.
func benchTree(b *testing.B) string {
	b.Helper()
	root := b.TempDir()
	var line strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&line, "func handler%d(ctx context.Context) error { return nil }\n", i)
	}
	body := line.String()
	for d := 0; d < 40; d++ {
		dir := filepath.Join(root, fmt.Sprintf("pkg%02d", d))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		for f := 0; f < 50; f++ {
			content := body
			if f%25 == 0 {
				content += "// rareNeedleToken\n"
			}
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("file%02d.go", f)), []byte(content), 0o644); err != nil {
				b.Fatal(err)
			}
		}
	}
	return root
}

func BenchmarkGrepNative(b *testing.B) {
	b.Setenv("MCP_CODER_ENGINES", "off")
	root := benchTree(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, out, err := GrepFiles(context.Background(), nil, GrepInput{Pattern: "rareNeedleToken"}, root)
		if err != nil || out.Matches == 0 {
			b.Fatalf("matches=%d err=%v", out.Matches, err)
		}
	}
}

func BenchmarkGlobNative(b *testing.B) {
	b.Setenv("MCP_CODER_ENGINES", "off")
	root := benchTree(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, out, err := FindFiles(context.Background(), nil, GlobInput{Pattern: "**/file07.go"}, root)
		if err != nil || out.Matches == 0 {
			b.Fatalf("matches=%d err=%v", out.Matches, err)
		}
	}
}
