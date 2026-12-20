package main

import (
	"io"
	"regexp"
	"strings"
	"testing"
)

// The small words: a token is made at the prompt instead of pasted there,
// where it shows as it is typed (T9); a setting with no value reads
// "(not set)" wherever it is listed, not "(none)", "(not set)" or nothing; an
// unknown subcommand is named like the others and points at its help; and a
// fix the tunnel doctor gives for several checks is said once (T15).
func TestTheSmallWordsAreSaidOneWay(t *testing.T) {
	dir := useTempConfig(t)
	t.Setenv("MCP_CODER_PORT", closedPort(t))
	var out strings.Builder
	runConfig([]string{"set", "tunnel.provider", "off"}, strings.NewReader(""), &out, &out)
	out.Reset()
	// The roots a first run asks for, then authToken (8): new.
	input := strings.Join([]string{t.TempDir(), "8", "new", "s"}, "\n") + "\n"
	if code := runConfig(nil, strings.NewReader(input), &out, &out); code != 0 {
		t.Fatalf("wizard: %d\n%s", code, out.String())
	}
	saved := readStoredConfig(t, dir)
	if len(saved.AuthToken) != 2*generatedTokenBytes || strings.Contains(out.String(), saved.AuthToken) || !strings.Contains(out.String(), "new makes one") {
		t.Errorf("token %q from the prompt:\n%s", saved.AuthToken, out.String())
	}
	if menu := out.String(); !regexp.MustCompile(`tunnel\.cloudflared\s+\(not set\)`).MatchString(menu) {
		t.Errorf("the menu leaves an unset value blank:\n%s", menu)
	}

	useTempConfig(t)
	out.Reset()
	runConfig([]string{"show"}, strings.NewReader(""), &out, &out)
	if show := out.String(); strings.Contains(show, "(none)") || !regexp.MustCompile(`authToken\s+\(not set\)`).MatchString(show) || !regexp.MustCompile(`roots\s+\(not set\)`).MatchString(show) {
		t.Errorf("config show:\n%s", show)
	}

	for _, c := range []struct {
		name string
		run  func(o, e io.Writer) int
		want []string
	}{
		{"roots frob", func(o, e io.Writer) int { return runRoots([]string{"frob"}, o, e) }, []string{"Unknown roots command: frob", "$ mcp-coder roots help"}},
		{"chat frob", func(o, e io.Writer) int { return runChat([]string{"frob"}, strings.NewReader(""), o, e) }, []string{"Unknown chat command: frob", "$ mcp-coder chat help"}},
	} {
		var b strings.Builder
		c.run(&b, &b)
		for _, w := range c.want {
			if !strings.Contains(b.String(), w) {
				t.Errorf("%s: no %q in %q", c.name, w, b.String())
			}
		}
	}

	out.Reset()
	fix := "run: mcp-coder tunnel setup <hostname>"
	reportDoctor([]checkResult{
		{name: "config", state: checkFail, detail: "no named tunnel is set up", fix: fix},
		{name: "tunnel id", state: checkFail, detail: "the config names no tunnel", fix: fix},
		{name: "credentials", state: checkFail, detail: "the config names no credentials file", fix: fix},
	}, &out)
	if n := strings.Count(out.String(), "mcp-coder tunnel setup <hostname>"); n != 1 {
		t.Errorf("the same fix said %d times:\n%s", n, out.String())
	}
}
