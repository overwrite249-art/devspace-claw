package server

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// call runs one tool and returns its text, whether it reported an error, and
// how long it took.
func call(t *testing.T, s *mcp.ClientSession, tool string, args map[string]any) (string, bool, time.Duration) {
	t.Helper()
	start := time.Now()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return "protocol error: " + err.Error(), true, time.Since(start)
	}
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String(), res.IsError, time.Since(start)
}

func TestPathsThatMustBeRefused(t *testing.T) {
	s, id, _ := weightSession(t)
	refused := []string{
		"../x", "a/../../b", "..\\..\\Windows\\win.ini", "//server/share/x", "", "a\x00b", ".",
	}
	if runtime.GOOS == "windows" {
		refused = append(refused, "C:\\Windows\\win.ini", "\\\\server\\share\\x",
			"con", "nul.txt", "aux.log", "file.txt:ads", "trail. ", "bad|name", "q?.txt")
	}
	for _, p := range refused {
		if text, isErr, _ := call(t, s, "write", map[string]any{"workspaceId": id, "path": p, "content": "x\n"}); !isErr {
			t.Errorf("write to %q was allowed: %.120s", p, text)
		}
	}
	for _, p := range []string{"./a//b.txt", "src/../src/file001.go", "café/日本語.txt", strings.Repeat("d/", 60) + "f.txt"} {
		if text, isErr, _ := call(t, s, "write", map[string]any{"workspaceId": id, "path": p, "content": "x\n"}); isErr {
			t.Errorf("write to %q failed: %.200s", p, text)
		}
	}
}

func TestLargeFileStaysFast(t *testing.T) {
	s, id, _ := weightSession(t)

	var b strings.Builder
	for i := 0; i < 200000; i++ {
		fmt.Fprintf(&b, "line %d some filler text to make it longer\n", i)
	}
	big := b.String()
	args := func(extra map[string]any) map[string]any {
		m := map[string]any{"workspaceId": id, "path": "big.txt"}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}

	steps := []struct {
		name   string
		tool   string
		args   map[string]any
		wantIn string
	}{
		{"write", "write", args(map[string]any{"content": big}), "Wrote big.txt"},
		{"edit", "edit", args(map[string]any{"oldText": "line 199999 ", "newText": "LINE 199999 "}), "Edited big.txt"},
		{"read tail", "read", args(map[string]any{"offset": 200000, "limit": 1}), "LINE 199999"},
		{"read whole is refused", "read", args(nil), "too large"},
	}
	for _, step := range steps {
		text, _, took := call(t, s, step.tool, step.args)
		if !strings.Contains(text, step.wantIn) {
			t.Errorf("%s: want %q in %.200q", step.name, step.wantIn, text)
		}
		if took > 30*time.Second {
			t.Errorf("%s took %v", step.name, took)
		}
	}
}

func TestConcurrentEditsLoseNothing(t *testing.T) {
	s, id, _ := weightSession(t)
	const n = 40

	var seed strings.Builder
	for i := 0; i < n; i++ {
		fmt.Fprintf(&seed, "slot%02d\n", i)
	}
	if text, isErr, _ := call(t, s, "write", map[string]any{"workspaceId": id, "path": "c.txt", "content": seed.String()}); isErr {
		t.Fatal(text)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	var failures []string
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			text, isErr, _ := call(t, s, "edit", map[string]any{
				"workspaceId": id, "path": "c.txt",
				"oldText": fmt.Sprintf("slot%02d\n", i), "newText": fmt.Sprintf("done%02d\n", i),
			})
			if isErr {
				mu.Lock()
				failures = append(failures, fmt.Sprintf("%d: %.150s", i, text))
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()

	text, _, _ := call(t, s, "read", map[string]any{"workspaceId": id, "path": "c.txt"})
	if len(failures) > 0 || strings.Contains(text, "slot") || strings.Count(text, "done") != n {
		t.Fatalf("lost updates: %d failures, %d slots left, %d done lines\n%s",
			len(failures), strings.Count(text, "slot"), strings.Count(text, "done"), strings.Join(failures[:min(3, len(failures))], "\n"))
	}
}
