package workspace

import (
	"os"
	"path/filepath"
	"testing"
)

func writeSkillFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestListSkillsWithoutFolder(t *testing.T) {
	if got := ListSkills(t.TempDir()); len(got) != 0 {
		t.Fatalf("expected no skills, got %+v", got)
	}
}

func TestListSkillsReadsFrontMatter(t *testing.T) {
	root := t.TempDir()
	// CRLF, quotes and extra keys, as real skill packs ship.
	writeSkillFile(t, root, ".skills/go-cli/SKILL.md",
		"---\r\nname: go-cli\r\ndescription: \"Build Go CLI tools.\"\r\nlicense: MIT\r\n---\r\n# Title\r\nBody\r\n")
	writeSkillFile(t, root, ".skills/folded/SKILL.md",
		"---\nname: folded\ndescription: >\n  first part\n  second part\nother: x\n---\nBody\n")
	writeSkillFile(t, root, ".skills/plain/SKILL.md", "---\ndescription: 'Single quoted'\n---\n")

	got := ListSkills(root)
	want := []Skill{
		{Name: "folded", Description: "first part second part", Path: ".skills/folded/SKILL.md"},
		{Name: "go-cli", Description: "Build Go CLI tools.", Path: ".skills/go-cli/SKILL.md"},
		{Name: "plain", Description: "Single quoted", Path: ".skills/plain/SKILL.md"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("skill %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestListSkillsFallsBackToFirstTextLine(t *testing.T) {
	root := t.TempDir()
	writeSkillFile(t, root, ".skills/notes.md", "# Notes\n\nHow we name branches.\nMore.\n")
	writeSkillFile(t, root, ".skills/nofront/SKILL.md", "# Heading\nUse this for X.\n")
	writeSkillFile(t, root, ".skills/emptyfront/SKILL.md", "---\nname: emptyfront\n---\nBody line.\n")

	by := map[string]Skill{}
	for _, skill := range ListSkills(root) {
		by[skill.Name] = skill
	}
	if by["notes.md"].Description != "How we name branches." || by["notes.md"].Path != ".skills/notes.md" {
		t.Fatalf("flat file: %+v", by["notes.md"])
	}
	if by["nofront"].Description != "Use this for X." {
		t.Fatalf("no front matter: %+v", by["nofront"])
	}
	if by["emptyfront"].Description != "Body line." {
		t.Fatalf("front matter without description: %+v", by["emptyfront"])
	}
}

func TestListSkillsIgnoresNonSkills(t *testing.T) {
	root := t.TempDir()
	writeSkillFile(t, root, ".skills/real/SKILL.md", "---\ndescription: ok\n---\n")
	writeSkillFile(t, root, ".skills/no-skill-file/readme.txt", "x")
	writeSkillFile(t, root, ".skills/data.json", "{}")
	writeSkillFile(t, root, ".skills/.hidden/SKILL.md", "---\ndescription: hidden\n---\n")

	got := ListSkills(root)
	if len(got) != 1 || got[0].Name != "real" {
		t.Fatalf("expected only the real skill, got %+v", got)
	}
}
