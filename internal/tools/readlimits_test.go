package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readText(t *testing.T, root string, in ReadInput) (string, ReadOutput) {
	t.Helper()
	res, out, err := ReadFile(context.Background(), nil, in, root)
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("read failed: %+v", res.Content)
	}
	return out.Result, out
}

func TestReadSurvivesAnEnormousLine(t *testing.T) {
	root := t.TempDir()
	big := strings.Repeat("x", 1<<20+512<<10)
	body := "first\n" + big + "\nlast line\n"
	if err := os.WriteFile(filepath.Join(root, "one.txt"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	text, out := readText(t, root, ReadInput{Path: "one.txt"})
	if out.TotalLines != 3 {
		t.Fatalf("totalLines = %d, want 3", out.TotalLines)
	}
	if !strings.Contains(text, "first") || !strings.Contains(text, "last line") {
		t.Fatalf("surrounding lines missing: %.200s", text)
	}
	if len(text) > 2*maxReadLineBytes {
		t.Fatalf("an over-long line leaked %d bytes into the result", len(text))
	}
	if !strings.Contains(text, "[+") || !strings.Contains(text, "cut short") {
		t.Fatalf("clipping is not announced: %.300s", text[:300])
	}

	// Metadata used to fail on the same file.
	_, meta := readText(t, root, ReadInput{Path: "one.txt", MetadataOnly: true})
	if meta.TotalLines != 3 || meta.Sha256 == "" {
		t.Fatalf("metadata = %+v", meta)
	}
}

func TestReadLineReaderMatchesScannerSemantics(t *testing.T) {
	cases := map[string]int{
		"":               0,
		"a":              1,
		"a\n":            1,
		"a\n\n":          2,
		"a\r\nb\r\n":     2,
		"\n":             1,
		"no newline end": 1,
	}
	root := t.TempDir()
	for content, want := range cases {
		p := filepath.Join(root, "f.txt")
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		file := readOneFile(p, "f.txt", 1, 0, false, 1000)
		if file.Error != "" || file.TotalLines != want {
			t.Errorf("%q: totalLines=%d error=%q, want %d", content, file.TotalLines, file.Error, want)
		}
		if strings.Contains(file.Content, "\r") {
			t.Errorf("%q: carriage return leaked into content %q", content, file.Content)
		}
	}
}

func TestReadDoesNotDumpBinary(t *testing.T) {
	root := t.TempDir()
	data := make([]byte, 300<<10)
	for i := range data {
		data[i] = byte(i * 7)
	}
	if err := os.WriteFile(filepath.Join(root, "blob.dat"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	text, out := readText(t, root, ReadInput{Path: "blob.dat"})
	if !out.Binary || out.Sha256 == "" || out.Bytes != int64(len(data)) {
		t.Fatalf("binary file not reported: %+v", out)
	}
	if len(text) > 400 || !strings.Contains(text, "binary") {
		t.Fatalf("binary read returned %d bytes: %.200q", len(text), text)
	}

	batchText, batch := readText(t, root, ReadInput{Paths: []string{"blob.dat"}})
	if len(batch.Files) != 1 || !batch.Files[0].Binary || len(batchText) > 400 {
		t.Fatalf("batch binary read: %d bytes, %+v", len(batchText), batch.Files)
	}
}

func TestClipLineKeepsCharactersWhole(t *testing.T) {
	line := strings.Repeat("é", 500) // two bytes each, so the cut can land mid-character
	for _, got := range []string{clipLine(line), clipLineBytes([]byte(line))} {
		before, _, found := strings.Cut(got, " …[+")
		if !found {
			t.Fatalf("no marker in %.60q", got)
		}
		if strings.ContainsRune(before, '\uFFFD') || len(before) > maxMatchLineBytes {
			t.Fatalf("bad cut: %d bytes", len(before))
		}
	}
	if got := clipLine("short"); got != "short" {
		t.Fatalf("short line changed: %q", got)
	}
}

func TestGrepClipsHugeMatchedLines(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "min.js"), []byte(strings.Repeat("needle ", 200000)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, engines := range []string{"off", ""} {
		t.Setenv("MCP_CODER_ENGINES", engines)
		ResetEngines()
		res, out, err := GrepFiles(context.Background(), nil, GrepInput{Pattern: "needle"}, root)
		if err != nil || res.IsError {
			t.Fatalf("grep: %v %+v", err, res)
		}
		if out.Matches != 1 || len(out.Result) > 2000 {
			t.Fatalf("engines=%q: matches=%d, result %d bytes", engines, out.Matches, len(out.Result))
		}
	}
}

func TestShaPrefixIsAcceptedAsPrecondition(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "a.txt")
	if err := os.WriteFile(p, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	state, err := statFile(p)
	if err != nil {
		t.Fatal(err)
	}
	shown := shortSha(state.Sha256) // what the text results print
	for _, want := range []string{state.Sha256, shown, state.Sha256[:8], strings.ToUpper(shown)} {
		if err := (precondition{Sha256: want}).check(p, "a.txt"); err != nil {
			t.Errorf("%q rejected: %v", want, err)
		}
	}
	for _, want := range []string{"deadbeefdeadbeef", state.Sha256[:4], "0" + state.Sha256[1:]} {
		if err := (precondition{Sha256: want}).check(p, "a.txt"); err == nil {
			t.Errorf("%q accepted", want)
		}
	}
}
