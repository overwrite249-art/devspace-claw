package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"mcp_coder/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestWithTextPutsTheTextFirst(t *testing.T) {
	cases := []struct {
		raw, want string
	}{
		{`{"a":1,"b":"x"}`, `{"text":"hi \"q\"","a":1,"b":"x"}`},
		{`{}`, `{"text":"hi \"q\""}`},
		{` { "a" : 1 } `, `{"text":"hi \"q\"","a" : 1 }`},
		{`{"text":"own"}`, `{"text":"own"}`},
		{`[1,2]`, `{"text":"hi \"q\"","data":[1,2]}`},
	}
	for _, c := range cases {
		got := string(withText(json.RawMessage(c.raw), `hi "q"`))
		if got != c.want {
			t.Errorf("withText(%s) = %s, want %s", c.raw, got, c.want)
		}
		if !json.Valid([]byte(got)) {
			t.Errorf("withText(%s) is not JSON: %s", c.raw, got)
		}
	}
}

func TestShapeResultByMode(t *testing.T) {
	fresh := func() *mcp.CallToolResult {
		return &mcp.CallToolResult{
			Content:           []mcp.Content{&mcp.TextContent{Text: "notice"}, &mcp.TextContent{Text: "Wrote a.txt"}},
			StructuredContent: map[string]any{"sha256": "abc"},
		}
	}

	merged := fresh()
	shapeResult(merged, config.ResultsMerged)
	raw, _ := json.Marshal(merged.StructuredContent)
	if string(raw) != `{"text":"notice\nWrote a.txt","sha256":"abc"}` {
		t.Errorf("merged structured = %s", raw)
	}
	if contentText(merged) != "notice\nWrote a.txt" {
		t.Errorf("merged keeps the content: %q", contentText(merged))
	}

	split := fresh()
	shapeResult(split, config.ResultsSplit)
	if raw, _ := json.Marshal(split.StructuredContent); string(raw) != `{"sha256":"abc"}` {
		t.Errorf("split structured = %s", raw)
	}

	text := fresh()
	shapeResult(text, config.ResultsText)
	if text.StructuredContent != nil {
		t.Errorf("text mode kept structured content: %v", text.StructuredContent)
	}
	if got := contentText(text); !strings.HasSuffix(got, `[meta] {"sha256":"abc"}`) {
		t.Errorf("text mode lacks the meta line: %q", got)
	}

	failed := &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "no"}}}
	shapeResult(failed, config.ResultsMerged)
	if failed.StructuredContent != nil {
		t.Errorf("an error grew structured content: %v", failed.StructuredContent)
	}
}

// structuredText is the text a client that reads only structured content sees.
func structuredText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	raw, _ := json.Marshal(res.StructuredContent)
	var out struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &out)
	return out.Text
}

// A client that shows only structured content sees the whole answer, chat
// notices included; one that asks for split gets the metadata alone.
func TestResultsReachStructuredOnlyClients(t *testing.T) {
	srv, session := chatServer(t)
	postUser(t, srv, "look at the logs")

	res := callTool(t, session, "list_roots", nil, nil)
	got := structuredText(t, res)
	if !strings.Contains(got, "look at the logs") || !strings.Contains(got, "open_workspace") {
		t.Errorf("structured text lacks the notice or the answer:\n%s", got)
	}

	split := callTool(t, session, "list_roots", nil, mcp.Meta{resultsMetaKey: "split"})
	if got := structuredText(t, split); got != "" {
		t.Errorf("split mode put the text in structured content: %q", got)
	}

	text := callTool(t, session, "list_roots", nil, mcp.Meta{resultsMetaKey: "text"})
	if text.StructuredContent != nil {
		t.Errorf("text mode sent structured content")
	}
	if !strings.Contains(contentText(text), "[meta] ") {
		t.Errorf("text mode lacks the meta line:\n%s", contentText(text))
	}
}

func TestBatchStepsKeepTheirMetadataOutsideSplit(t *testing.T) {
	srv, session := chatServer(t)
	root := srv.cfg.AllowedRoots[0]
	opened := callTool(t, session, "open_workspace", map[string]any{"path": root}, nil)
	raw, _ := json.Marshal(opened.StructuredContent)
	var ws struct {
		WorkspaceID string `json:"workspaceId"`
	}
	_ = json.Unmarshal(raw, &ws)

	res := callTool(t, session, "batch", map[string]any{
		"workspaceId": ws.WorkspaceID,
		"calls": []map[string]any{
			{"tool": "write", "arguments": map[string]any{"path": "a.txt", "content": "x\n"}},
		},
	}, nil)
	if got := structuredText(t, res); !strings.Contains(got, `[meta] {"`) || !strings.Contains(got, "sha256") {
		t.Errorf("the write step's metadata is missing:\n%s", got)
	}
}

func TestAnEndedJobIsAnnouncedOnTheNextReply(t *testing.T) {
	srv, session := chatServer(t)
	opened := callTool(t, session, "open_workspace", map[string]any{"path": srv.cfg.AllowedRoots[0]}, nil)
	raw, _ := json.Marshal(opened.StructuredContent)
	var ws struct {
		WorkspaceID string `json:"workspaceId"`
	}
	_ = json.Unmarshal(raw, &ws)

	started := callTool(t, session, "bash", map[string]any{"workspaceId": ws.WorkspaceID, "command": "echo built", "background": true}, nil)
	raw, _ = json.Marshal(started.StructuredContent)
	var job struct {
		JobID string `json:"jobId"`
	}
	_ = json.Unmarshal(raw, &job)
	if job.JobID == "" {
		t.Fatalf("no job: %s", raw)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		text := contentText(callTool(t, session, "list_roots", nil, nil))
		if strings.Contains(text, "[Background job "+job.JobID+" exited 0") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the job's end was never announced:\n%s", text)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if strings.Contains(contentText(callTool(t, session, "list_roots", nil, nil)), job.JobID) {
		t.Error("the job's end was announced twice")
	}
}
