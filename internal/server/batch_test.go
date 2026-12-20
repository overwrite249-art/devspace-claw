package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp_coder/internal/chat"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func resultText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
			b.WriteString("\n")
		}
	}
	return b.String()
}

func callBatch(t *testing.T, session *mcp.ClientSession, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "batch", Arguments: args})
	if err != nil {
		t.Fatalf("batch: %v", err)
	}
	return res
}

type step = map[string]any

func TestBatchRunsCallsInOrderWithDefaultWorkspace(t *testing.T) {
	session, id, root := weightSession(t)

	res := callBatch(t, session, map[string]any{
		"workspaceId": id,
		"calls": []step{
			{"tool": "write", "arguments": step{"path": "a.txt", "content": "one\ntwo\n"}},
			{"tool": "write", "arguments": step{"path": "b.txt", "content": "alpha\n"}},
			{"tool": "edit", "arguments": step{"path": "a.txt", "oldText": "two", "newText": "three"}},
			{"tool": "read", "arguments": step{"paths": []string{"a.txt", "b.txt"}}},
		},
	})
	text := resultText(res)
	if res.IsError {
		t.Fatalf("batch failed: %s", text)
	}
	for _, want := range []string{"=== 1/4 write ===", "=== 3/4 edit ===", "=== 4/4 read ===", "three", "alpha"} {
		if !strings.Contains(text, want) {
			t.Errorf("batch text lacks %q:\n%s", want, text)
		}
	}
	if got, _ := os.ReadFile(filepath.Join(root, "a.txt")); string(got) != "one\nthree\n" {
		t.Errorf("a.txt = %q", got)
	}
	if _, structured := sizes(res); structured > 60 {
		t.Errorf("structured summary is %d bytes", structured)
	}
}

func TestBatchStopsAtFirstFailureUnlessTold(t *testing.T) {
	session, id, root := weightSession(t)
	calls := []step{
		{"tool": "read", "arguments": step{"path": "missing.txt"}},
		{"tool": "write", "arguments": step{"path": "after.txt", "content": "x"}},
	}

	res := callBatch(t, session, map[string]any{"workspaceId": id, "calls": calls})
	if !res.IsError || !strings.Contains(resultText(res), "not run") {
		t.Fatalf("expected an error with the second call not run:\n%s", resultText(res))
	}
	if _, err := os.Stat(filepath.Join(root, "after.txt")); err == nil {
		t.Error("the call after the failure ran")
	}

	res = callBatch(t, session, map[string]any{"workspaceId": id, "calls": calls, "continueOnError": true})
	if !res.IsError {
		t.Error("a batch with a failed call must be an error result")
	}
	if _, err := os.Stat(filepath.Join(root, "after.txt")); err != nil {
		t.Errorf("continueOnError did not run the second call: %v", err)
	}
}

func TestBatchRefusesNestingUnknownToolsAndBadShapes(t *testing.T) {
	session, id, _ := weightSession(t)
	for name, args := range map[string]map[string]any{
		"nested":  {"workspaceId": id, "calls": []step{{"tool": "batch", "arguments": step{"calls": []step{}}}}},
		"unknown": {"workspaceId": id, "calls": []step{{"tool": "nope"}}},
		"empty":   {"workspaceId": id, "calls": []step{}},
		"noargs":  {"workspaceId": id},
	} {
		res := callBatch(t, session, args)
		if !res.IsError {
			t.Errorf("%s: expected an error, got %s", name, resultText(res))
		}
	}

	tooMany := make([]step, maxBatchCalls+1)
	for i := range tooMany {
		tooMany[i] = step{"tool": "ls", "arguments": step{"path": "."}}
	}
	if res := callBatch(t, session, map[string]any{"workspaceId": id, "calls": tooMany}); !res.IsError {
		t.Error("more than the maximum number of calls was accepted")
	}
}

func TestBatchRepairsArgumentsInsideAndOutside(t *testing.T) {
	session, id, _ := weightSession(t)

	// calls as a JSON string, limit as a string, and workspace_id spelled the
	// other way: each is fixed exactly as it would be for a call on its own.
	res := callBatch(t, session, map[string]any{
		"workspaceId": id,
		"calls": `[{"tool":"read","arguments":{"path":"src/file001.go","limit":"1"}},` +
			`{"tool":"read","arguments":{"workspace_id":"` + id + `","path":"src/file002.go","limit":"1"}}]`,
	})
	if res.IsError {
		t.Fatalf("batch failed: %s", resultText(res))
	}
	if text := resultText(res); !strings.Contains(text, "package src") || strings.Count(text, "=== ") < 2 {
		t.Errorf("unexpected batch text:\n%s", text)
	}
}

func TestFailedCallsCarryNoStructuredNoise(t *testing.T) {
	session, id, _ := weightSession(t)
	for _, call := range []struct {
		tool string
		args map[string]any
	}{
		{"read", map[string]any{"workspaceId": id, "path": "missing.txt"}},
		{"edit", map[string]any{"workspaceId": id, "path": "missing.txt", "oldText": "a", "newText": "b"}},
		{"write", map[string]any{"workspaceId": id, "path": "", "content": "x"}},
	} {
		res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: call.tool, Arguments: call.args})
		if err != nil {
			t.Fatalf("%s: %v", call.tool, err)
		}
		if !res.IsError {
			t.Fatalf("%s: expected an error", call.tool)
		}
		if res.StructuredContent != nil {
			t.Errorf("%s: a failed call carries structured content %v", call.tool, res.StructuredContent)
		}
	}
}

func TestCallCardAndBatchAreAdvertised(t *testing.T) {
	session, _, _ := weightSession(t)
	ctx := context.Background()

	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	for _, tool := range list.Tools {
		registered[tool.Name] = true
	}
	if !registered["batch"] {
		t.Error("batch is not in tools/list")
	}

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "server_status", Arguments: map[string]any{"help": true}})
	if err != nil || res.IsError {
		t.Fatalf("server_status help: %v %v", err, res)
	}
	card := resultText(res)
	if !strings.Contains(card, "CALL SHAPE") || !strings.Contains(card, "batch {") {
		t.Errorf("call card is missing its main parts:\n%s", card)
	}
	if len(card) > 4096 {
		t.Errorf("call card is %d bytes, want at most 4 KiB", len(card))
	}
	// Every tool the card names must exist, so it cannot drift from the server.
	for _, name := range []string{"read", "write", "edit", "grep", "glob", "ls", "bash", "move", "remove", "mkdir",
		"recent_changes", "job_status", "job_kill", "list_roots", "open_workspace"} {
		if !registered[name] {
			t.Errorf("call card names %q, which is not a registered tool", name)
		}
		if !strings.Contains(card, name) {
			t.Errorf("call card does not mention %q", name)
		}
	}
}

// A step's pictures reach the batch's answer, within one reply's bounds, and
// what does not fit is named: a batch kept its steps' text only, so chat
// image in a batch said "The images of #N" and showed none.
func TestABatchCarriesItsStepsPictures(t *testing.T) {
	srv, session := chatServer(t)
	store := srv.chat.store
	shown := func(w int) int64 {
		t.Helper()
		var names []string
		for i := 0; i < 3; i++ {
			img, err := store.SaveImage(testPNG(t, w+i, 2))
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, img.Name)
		}
		m, err := store.PostImages(chat.FromUser, "look", "web", "", "", names)
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	first, second := shown(3), shown(9)
	callTool(t, session, "chat", map[string]any{"ack": second}, nil)
	res := callTool(t, session, "batch", map[string]any{"calls": []map[string]any{
		{"tool": "chat", "arguments": map[string]any{"image": first}},
		{"tool": "chat", "arguments": map[string]any{"image": second}},
	}}, nil)
	images := 0
	for _, block := range res.Content {
		if _, ok := block.(*mcp.ImageContent); ok {
			images++
		}
	}
	if images != maxReplyImages {
		t.Errorf("the batch carried %d pictures, want %d", images, maxReplyImages)
	}
	if text := resultText(res); !strings.Contains(text, "[2 more image(s) than a batch carries: call chat alone]") {
		t.Errorf("what did not fit is not named:\n%s", text)
	}
}

// The pictures a batch's steps carry and those of the messages riding on its
// reply share one reply's bounds: together they reached twice those.
func TestABatchAndItsMessagesShareOneReplysPictures(t *testing.T) {
	srv, session := chatServer(t)
	store := srv.chat.store
	shown := func(n, w int) int64 {
		t.Helper()
		var names []string
		for i := 0; i < n; i++ {
			img, err := store.SaveImage(testPNG(t, w+i, 2))
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, img.Name)
		}
		m, err := store.PostImages(chat.FromUser, "look", "web", "", "", names)
		if err != nil {
			t.Fatal(err)
		}
		return m.ID
	}
	first := shown(3, 3)
	callTool(t, session, "chat", map[string]any{"ack": first}, nil)
	callTool(t, session, "chat", map[string]any{"ack": first}, nil)
	second := shown(2, 9)
	res := callTool(t, session, "batch", map[string]any{"calls": []map[string]any{
		{"tool": "chat", "arguments": map[string]any{"image": first}},
	}}, nil)
	images := 0
	for _, block := range res.Content {
		if _, ok := block.(*mcp.ImageContent); ok {
			images++
		}
	}
	if images > maxReplyImages {
		t.Errorf("one reply carried %d pictures, the bound is %d", images, maxReplyImages)
	}
	if want := fmt.Sprintf("chat {\"image\": %d}", second); !strings.Contains(resultText(res), want) {
		t.Errorf("the pictures left out are not named (%s):\n%s", want, resultText(res))
	}
}
