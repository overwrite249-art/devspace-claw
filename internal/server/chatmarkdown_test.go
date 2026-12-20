package server

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// rendered is what md() made of one input, and how long it took.
type rendered struct {
	HTML string  `json:"html"`
	MS   float64 `json:"ms"`
}

// renderMarkdown runs the chat page's Markdown renderer (the block of chat.js
// between "// ---- Markdown" and "// ---- Small helpers", which touches no
// page state) under Node, and returns md() of each input. An exception comes
// back as "THROW: " and its message. Without Node the test is skipped: the
// renderer only runs in a browser otherwise.
func renderMarkdown(t *testing.T, inputs ...string) []string {
	t.Helper()
	var html []string
	for _, r := range runMarkdown(t, inputs) {
		html = append(html, r.HTML)
	}
	return html
}

func runMarkdown(t *testing.T, inputs []string) []rendered {
	t.Helper()
	var results []rendered
	runChatJS(t, "// ---- Markdown", "// ---- Small helpers", "", `
process.stdout.write(JSON.stringify(input.map((s) => {
  const start = performance.now();
  let html;
  try { html = md(s); } catch (e) { html = "THROW: " + e.message; }
  return { html, ms: performance.now() - start };
})));
`, inputs, &results)
	if len(results) != len(inputs) {
		t.Fatalf("node answered %d results for %d inputs", len(results), len(inputs))
	}
	return results
}

// runChatJS runs the block of chat.js from the line holding the marker from
// up to the one holding to, a block that touches no page when it is defined,
// under Node: prelude before it, tail after it. tail reads the JSON of input
// as input and writes its answer to stdout, which fills output. Without Node
// the test is skipped: the page's script only runs in a browser otherwise.
func runChatJS(t *testing.T, from, to, prelude, tail string, input, output any) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed, so the page's script cannot run here")
	}
	data, err := chatUI.ReadFile("chatui/chat.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(data)
	start := strings.Index(src, from)
	end := strings.Index(src[max(start, 0):], to) + max(start, 0)
	if start < 0 || end <= start {
		t.Fatalf("chat.js has no block from %q to %q", from, to)
	}
	script := prelude + "\n" + src[start:end] + "\nconst input = JSON.parse(require(\"fs\").readFileSync(0, \"utf8\"));\n" + tail
	in, _ := json.Marshal(input)
	cmd := exec.Command(node, "-e", script)
	cmd.Stdin = bytes.NewReader(in)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("node: %v", err)
	}
	if err := json.Unmarshal(out, output); err != nil {
		t.Fatalf("node answered %q (%v)", out, err)
	}
}

// A message can hold any text, a NUL included: the renderer used NULs around
// a number to hold code spans aside, so a message that brought its own
// "\x000\x00" made it throw, and the page, failing on every retry, said
// "server unreachable" until the chat was cleared.
func TestChatMarkdownTakesAnyText(t *testing.T) {
	inputs := []string{"a \x000\x00 b", "`x` and \x001\x00", "\x00", "plain \x00 nul", "`a\x00b`"}
	for i, html := range renderMarkdown(t, inputs...) {
		if strings.HasPrefix(html, "THROW") || strings.Contains(html, "undefined") || strings.Contains(html, "\x00") {
			t.Errorf("md(%q) = %q", inputs[i], html)
		}
	}
	data, err := chatUI.ReadFile("chatui/chat.js")
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	if !strings.Contains(script, "try { bubble.innerHTML = md(m.text); } catch (e) { bubble.textContent = m.text; }") {
		t.Error("a message the renderer cannot take is not shown as plain text instead")
	}
	if !strings.Contains(script, `setConn(false, "page error, retrying…")`) {
		t.Error("a failure to show an answer is reported as the server being unreachable")
	}
}

// Links come out whole: the emphasis rules ran over the <a> the link rules had
// just written, so an underscore in a URL became <em> inside its href, and a
// lone underscore after a link closed an <em> opened in target="_blank".
func TestChatMarkdownKeepsLinksWhole(t *testing.T) {
	cases := []struct{ in, has, hasNot string }{
		{"see https://example.com/_static_/app.js", `href="https://example.com/_static_/app.js"`, "<em>"},
		{"[docs](https://x.y) then foo _ bar", `target="_blank" rel`, "<em>"},
		{"https://a.b/*x*/y and **bold**", `href="https://a.b/*x*/y"`, "<em>"},
		{"_a_ and *b* and ~~c~~", "<em>a</em> and <em>b</em> and <del>c</del>", "href"},
		{"[**bold** `code`](https://x.y)", `<a href="https://x.y" target="_blank" rel="noopener noreferrer"><strong>bold</strong> <code>code</code></a>`, "\x00"},
	}
	inputs := make([]string, len(cases))
	for i, c := range cases {
		inputs[i] = c.in
	}
	for i, html := range renderMarkdown(t, inputs...) {
		c := cases[i]
		if !strings.Contains(html, c.has) || strings.Contains(html, c.hasNot) || strings.Count(html, "_blank") > strings.Count(html, "<a ") {
			t.Errorf("md(%q) = %q, want %q and no %q", c.in, html, c.has, c.hasNot)
		}
	}
}

// No message is too much for the renderer: a quote nested 30,000 deep (60 KB,
// under the 64 KB a message may hold) overflowed the stack, one md() call per
// level, and a line of 64,000 "[" took seconds, the link rule trying every
// start again to the end of the line. Either froze or broke the page on every
// render of that message.
func TestChatMarkdownTakesAnySize(t *testing.T) {
	inputs := []string{
		strings.Repeat("> ", 30000) + "x",
		strings.Repeat("[", 64000),
		strings.Repeat("[a](", 16000),
		strings.Repeat("_", 64000),
		strings.Repeat("**", 32000),
		"a|b\n-|-\n" + strings.Repeat("x|y\n", 16000),
		strings.Repeat("- a\n", 16000),
	}
	for i, r := range runMarkdown(t, inputs) {
		// A second is far above what a linear pass takes on a busy machine
		// (a 16,000-row table: about 100 ms, 300 under the race tests) and
		// below what the quadratic link rule took (1.6 to 2.8 s).
		if strings.HasPrefix(r.HTML, "THROW") || r.MS > 1000 {
			t.Errorf("md(%.12q… %d bytes) took %.0f ms: %.80q", inputs[i], len(inputs[i]), r.MS, r.HTML)
		}
	}
	quoted := renderMarkdown(t, "> > a\n> b", strings.Repeat("> ", 12)+"deep")
	if quoted[0] != "<blockquote><blockquote><p>a</p></blockquote><p>b</p></blockquote>" {
		t.Errorf("a quote in a quote: %q", quoted[0])
	}
	if !strings.Contains(quoted[1], "deep") || strings.Count(quoted[1], "<blockquote>") > 8 {
		t.Errorf("a quote 12 deep: %q", quoted[1])
	}
}
