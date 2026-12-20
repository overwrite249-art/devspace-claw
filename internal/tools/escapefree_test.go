package tools

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// nasty is text that is miserable to JSON-escape by hand.
const nasty = "path := \"C:\\\\Users\\\\x\"\nre := `\\d+\\s*\"quoted\"`\ttab\r\nend\n"

func TestWriteContentBase64IsStoredVerbatim(t *testing.T) {
	root := t.TempDir()
	enc := base64.StdEncoding.EncodeToString([]byte(nasty))

	runWrite(t, root, WriteInput{Path: "dir/a.txt", ContentBase64: enc})

	got, err := os.ReadFile(filepath.Join(root, "dir", "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != nasty {
		t.Fatalf("content changed on the way to disk:\n got %q\nwant %q", got, nasty)
	}
}

func TestWriteBase64AcceptsUnpaddedURLSafeAndWrappedInput(t *testing.T) {
	data := []byte{0xfb, 0xff, 0xfe, 'h', 'i', '\n'}
	for name, enc := range map[string]string{
		"std":     base64.StdEncoding.EncodeToString(data),
		"raw":     base64.RawStdEncoding.EncodeToString(data),
		"url":     base64.URLEncoding.EncodeToString(data),
		"rawurl":  base64.RawURLEncoding.EncodeToString(data),
		"wrapped": base64.StdEncoding.EncodeToString(data)[:4] + "\n " + base64.StdEncoding.EncodeToString(data)[4:],
	} {
		got, err := decodeBase64Lenient(enc)
		if err != nil || string(got) != string(data) {
			t.Errorf("%s: got %v, %v", name, got, err)
		}
	}
}

func TestWriteRejectsBothContentForms(t *testing.T) {
	root := t.TempDir()
	result, _, _ := WriteFile(context.Background(), nil, WriteInput{Path: "a", Content: "x", ContentBase64: "eA=="}, root)
	if result == nil || !result.IsError || !strings.Contains(resultError(result), "not both") {
		t.Fatalf("expected a not-both error, got %+v", result)
	}
	if _, err := os.Stat(filepath.Join(root, "a")); err == nil {
		t.Fatal("a refused write must not create the file")
	}
}

func TestWriteRejectsInvalidBase64(t *testing.T) {
	result, _, _ := WriteFile(context.Background(), nil, WriteInput{Path: "a", ContentBase64: "!!!"}, t.TempDir())
	if result == nil || !result.IsError || !strings.Contains(resultError(result), "base64") {
		t.Fatalf("expected a base64 error, got %+v", result)
	}
}

func TestEditTopLevelSingleEdit(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runEdit(t, root, EditInput{Path: "f.txt", OldText: "two", NewText: "2"})
	got, _ := os.ReadFile(filepath.Join(root, "f.txt"))
	if string(got) != "one\n2\nthree\n" {
		t.Fatalf("unexpected content %q", got)
	}
}

func TestEditBase64Blocks(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("a "+nasty+" b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := base64.StdEncoding.EncodeToString([]byte(nasty))
	nw := base64.StdEncoding.EncodeToString([]byte("X\n"))
	runEdit(t, root, EditInput{Path: "f.txt", Edits: []EditBlock{{OldTextBase64: old, NewTextBase64: nw}}})
	got, _ := os.ReadFile(filepath.Join(root, "f.txt"))
	if string(got) != "a X\n b\n" {
		t.Fatalf("unexpected content %q", got)
	}
}

func TestCanonicalEditsRejectsAmbiguousAndEmptyInput(t *testing.T) {
	cases := map[string]EditInput{
		"both shapes": {OldText: "a", Edits: []EditBlock{{OldText: "b"}}},
		"nothing":     {},
		"two olds":    {Edits: []EditBlock{{OldText: "a", OldTextBase64: "YQ=="}}},
		"bad base64":  {Edits: []EditBlock{{OldTextBase64: "***"}}},
	}
	for name, in := range cases {
		if _, err := canonicalEdits(in); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
