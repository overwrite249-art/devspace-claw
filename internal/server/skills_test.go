package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp_coder/internal/config"
	"mcp_coder/internal/workspace"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func writeSkill(t *testing.T, root, name, description string) {
	t.Helper()
	dir := filepath.Join(root, ".skills", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf("---\nname: %s\ndescription: %s\n---\nBody\n", name, description)
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDescribeSkillsListsTheFolder(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, root, "beta", "Second")
	writeSkill(t, root, "alpha", "First")

	text := describeSkills(root, true)
	for _, want := range []string{"Skills (2;", "SKILL.md", ": alpha, beta"} {
		if !strings.Contains(text, want) {
			t.Fatalf("skills text lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "First") || strings.Contains(text, "\n") {
		t.Fatalf("skills should be one line of names:\n%s", text)
	}
	if strings.Index(text, "alpha") > strings.Index(text, "beta") {
		t.Fatalf("skills are not sorted:\n%s", text)
	}
}

func TestDescribeSkillsIsSilentWhenOffOrMissing(t *testing.T) {
	root := t.TempDir()
	if got := describeSkills(root, true); got != "" {
		t.Fatalf("no folder should give no text, got %q", got)
	}
	writeSkill(t, root, "alpha", "First")
	if got := describeSkills(root, false); got != "" {
		t.Fatalf("disabled feature should give no text, got %q", got)
	}
}

func TestDescribeSkillsIsCapped(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < maxListedSkills+5; i++ {
		writeSkill(t, root, fmt.Sprintf("skill-%03d", i), strings.Repeat("word ", 80))
	}

	text := describeSkills(root, true)
	if !strings.Contains(text, "and 5 more") {
		t.Fatalf("expected an overflow note:\n%s", text[len(text)-200:])
	}
	if strings.Contains(text, "skill-100") || !strings.Contains(text, "skill-099") {
		t.Fatalf("the cap is not applied at %d names", maxListedSkills)
	}
	if strings.Contains(text, "word") {
		t.Fatal("descriptions leaked into the names line")
	}
}

// open opens root through a real in-memory MCP session and returns the text of
// the open_workspace result and its structured JSON.
func openWorkspaceText(t *testing.T, root string, skillsEnabled bool) (string, string) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{root}
	cfg.SkillsEnabled = skillsEnabled
	// The split shape, where the structured half is metadata only.
	cfg.Results = config.ResultsSplit
	srv := &Server{cfg: cfg, registry: workspace.NewRegistry(cfg)}

	ctx := context.Background()
	clientT, serverT := mcp.NewInMemoryTransports()
	ss, err := srv.createMcpServer().Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "open_workspace", Arguments: map[string]any{"path": root}})
	if err != nil || res.IsError {
		t.Fatalf("open_workspace: %v %+v", err, res)
	}
	var text string
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text += tc.Text
		}
	}
	raw, _ := json.Marshal(res.StructuredContent)
	return text, string(raw)
}

func TestOpenWorkspaceListsSkillsInTextOnly(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, root, "alpha", "First skill")

	text, structured := openWorkspaceText(t, root, true)
	if !strings.Contains(text, "Skills (1;") || !strings.HasSuffix(text, ": alpha") {
		t.Fatalf("open_workspace text lacks the skill:\n%s", text)
	}
	if strings.Contains(structured, "First skill") {
		t.Fatalf("skills must not be duplicated in structured output: %s", structured)
	}

	text, _ = openWorkspaceText(t, root, false)
	if strings.Contains(text, "alpha") {
		t.Fatalf("skills listed although the setting is off:\n%s", text)
	}
}

// The model has to read the project's instructions, so they go in the text,
// once, and the structured half keeps only their paths.
func TestOpenWorkspaceShowsAgentsFileInTextOnly(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("Always run make check.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	text, structured := openWorkspaceText(t, root, false)
	if !strings.Contains(text, "--- AGENTS.md ---\nAlways run make check.") {
		t.Fatalf("open_workspace text lacks the instructions:\n%s", text)
	}
	if strings.Contains(structured, "Always run") || !strings.Contains(structured, "AGENTS.md") {
		t.Fatalf("structured output should name the file without its content: %s", structured)
	}
	if strings.Contains(structured, "instruction") {
		t.Fatalf("the reuse instruction is repeated in structured output: %s", structured)
	}
}
