package tools

import "testing"

// TestEditKeepsNewTextCRLFFromDoubling: a CRLF file is edited as LF and
// converted back, so a newText that already carries CRLF must not come out as
// CR CR LF. An LF file keeps LF whatever newText used.
func TestEditKeepsNewTextCRLFFromDoubling(t *testing.T) {
	tests := []struct {
		name    string
		content string
		oldText string
		newText string
		want    string
	}{
		{"CRLF file, CRLF newText", "a\r\nb\r\n", "a\n", "x\r\ny\r\n", "x\r\ny\r\nb\r\n"},
		{"CRLF file, CRLF oldText and newText", "a\r\nb\r\n", "a\r\nb", "x\r\ny", "x\r\ny\r\n"},
		{"CRLF file, LF newText", "a\r\nb\r\n", "a\n", "x\ny\n", "x\r\ny\r\nb\r\n"},
		{"LF file, CRLF newText", "a\nb\n", "a\n", "x\r\ny\r\n", "x\ny\nb\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, path := writeFixture(t, "f.txt", tt.content)
			runEdit(t, root, EditInput{Path: "f.txt", Edits: []EditBlock{{OldText: tt.oldText, NewText: tt.newText}}})
			if got := readFixture(t, path); got != tt.want {
				t.Errorf("file holds %q, want %q", got, tt.want)
			}
		})
	}
}

// TestEditKeepsLoneCarriageReturns: a lone CR is not a line ending, so an edit
// elsewhere in the file must leave it as it is, in an LF and a CRLF file.
func TestEditKeepsLoneCarriageReturns(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"LF file", "a\rb\nc\n", "a\rb\nd\n"},
		{"CRLF file", "a\rb\r\nc\r\n", "a\rb\r\nd\r\n"},
		{"CRLF file, CR before CRLF", "a\r\r\nc\r\n", "a\r\r\nd\r\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, path := writeFixture(t, "f.txt", tt.content)
			runEdit(t, root, EditInput{Path: "f.txt", Edits: []EditBlock{{OldText: "c", NewText: "d"}}})
			if got := readFixture(t, path); got != tt.want {
				t.Errorf("file holds %q, want %q", got, tt.want)
			}
		})
	}
}

// TestWriteKeepsLoneCarriageReturnsInACRLFFile: converting content to a CRLF
// file's endings must not turn a lone CR into a line break.
func TestWriteKeepsLoneCarriageReturnsInACRLFFile(t *testing.T) {
	root, path := writeFixture(t, "f.txt", "one\r\ntwo\r\n")
	runWrite(t, root, WriteInput{Path: "f.txt", Content: "x\ry\nz\n"})
	if got := readFixture(t, path); got != "x\ry\r\nz\r\n" {
		t.Errorf("file holds %q, want the lone CR kept", got)
	}
}
