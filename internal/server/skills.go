package server

import (
	"fmt"
	"strings"

	"mcp_coder/internal/workspace"
)

const (
	// maxListedSkills keeps the open_workspace text short: it is read by the
	// model on every open.
	maxListedSkills = 100
)

// describeSkills renders the .skills folder of a workspace root as one line
// for the open_workspace text. It returns "" when the feature is off or the
// folder holds no skills, so a project without one sees no change.
//
// Names only: a folder can hold dozens of skills, a name says enough to pick
// one, and its SKILL.md says the rest. Descriptions cost about 100 bytes each
// on every open.
func describeSkills(root string, enabled bool) string {
	if !enabled {
		return ""
	}
	skills := workspace.ListSkills(root)
	if len(skills) == 0 {
		return ""
	}

	names := make([]string, 0, min(len(skills), maxListedSkills))
	for i, skill := range skills {
		if i == maxListedSkills {
			break
		}
		names = append(names, skill.Name)
	}
	text := fmt.Sprintf("Skills (%d; before working in an area one covers, read %s/<name>/SKILL.md, or %s/<name> for a single .md file): %s",
		len(skills), workspace.SkillsDir, workspace.SkillsDir, strings.Join(names, ", "))
	if len(skills) > maxListedSkills {
		text += fmt.Sprintf(" ... and %d more; list %s/ to see them.", len(skills)-maxListedSkills, workspace.SkillsDir)
	}
	return text
}
