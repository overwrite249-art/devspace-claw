package workspace

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SkillsDir is the folder in a workspace root that holds project skills.
const SkillsDir = ".skills"

// skillHeadBytes is how much of a skill file is read to find its description.
// Skills can be long; only the front matter or first paragraph matters here.
const skillHeadBytes = 8 << 10

// maxSkillEntries bounds how many entries of the folder are looked at, so a
// folder full of files cannot make opening a workspace slow.
const maxSkillEntries = 500

// Skill is one entry of the .skills folder.
type Skill struct {
	// Name is the folder name of a skill (.skills/<name>/SKILL.md) or the file
	// name of a flat skill (.skills/<name>.md), so that Path is always derivable.
	Name string
	// Description is the one-line summary, empty when the file has none.
	Description string
	// Path is relative to the workspace root, with forward slashes.
	Path string
}

// ListSkills returns the skills in root/.skills sorted by name. A skill is a
// folder holding SKILL.md or a Markdown file directly in the folder. A missing
// folder, or one that cannot be read, yields no skills.
func ListSkills(root string) []Skill {
	dir := filepath.Join(root, SkillsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	if len(entries) > maxSkillEntries {
		entries = entries[:maxSkillEntries]
	}

	var skills []Skill
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		switch {
		case entry.IsDir():
			file := filepath.Join(dir, name, "SKILL.md")
			if info, err := os.Stat(file); err != nil || info.IsDir() {
				continue
			}
			skills = append(skills, Skill{
				Name:        name,
				Description: skillDescription(file),
				Path:        SkillsDir + "/" + name + "/SKILL.md",
			})
		case strings.EqualFold(filepath.Ext(name), ".md"):
			skills = append(skills, Skill{
				Name:        name,
				Description: skillDescription(filepath.Join(dir, name)),
				Path:        SkillsDir + "/" + name,
			})
		}
	}
	sort.Slice(skills, func(i, j int) bool { return skills[i].Name < skills[j].Name })
	return skills
}

// skillDescription reads the description of a skill file: the description key
// of YAML front matter when there is one, otherwise the first line of text that
// is not a heading.
func skillDescription(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()
	head, err := io.ReadAll(io.LimitReader(file, skillHeadBytes))
	if err != nil {
		return ""
	}
	head = bytes.TrimPrefix(head, []byte("\xef\xbb\xbf"))

	scanner := bufio.NewScanner(bytes.NewReader(head))
	scanner.Buffer(make([]byte, 0, 64<<10), 64<<10)
	var lines []string
	for scanner.Scan() {
		lines = append(lines, strings.TrimRight(scanner.Text(), "\r"))
	}

	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		if text := frontMatterDescription(lines[1:]); text != "" {
			return text
		}
		// Front matter without a description: fall through to the body.
		for i := 1; i < len(lines); i++ {
			if strings.TrimSpace(lines[i]) == "---" {
				lines = lines[i+1:]
				break
			}
		}
	}
	return firstTextLine(lines)
}

// frontMatterDescription finds description: in the lines after an opening ---.
// It understands plain and quoted values and folded (>) or literal (|) blocks.
func frontMatterDescription(lines []string) string {
	for i, line := range lines {
		if strings.TrimSpace(line) == "---" {
			return ""
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok || key != "description" {
			continue
		}
		value = strings.TrimSpace(value)
		if value == "" || strings.HasPrefix(value, ">") || strings.HasPrefix(value, "|") {
			var parts []string
			for _, next := range lines[i+1:] {
				if strings.TrimSpace(next) == "" {
					if len(parts) == 0 {
						continue
					}
					break
				}
				if next[0] != ' ' && next[0] != '\t' {
					break
				}
				parts = append(parts, strings.TrimSpace(next))
			}
			return strings.Join(parts, " ")
		}
		return unquote(value)
	}
	return ""
}

func unquote(value string) string {
	if len(value) >= 2 {
		first, last := value[0], value[len(value)-1]
		if (first == '"' || first == '\'') && first == last {
			return value[1 : len(value)-1]
		}
	}
	return value
}

func firstTextLine(lines []string) string {
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || trimmed == "---" {
			continue
		}
		return trimmed
	}
	return ""
}
