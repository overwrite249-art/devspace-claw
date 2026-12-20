package main

import (
	"strings"
	"testing"
)

// What a command was asked for goes to stdout alone, notes and errors to
// stderr: $(mcp-coder config token new) got the token, then "ok Saved …" and
// "* Restart …"; $(mcp-coder config path) got " (not created yet)" after the
// path; and an unknown subcommand's error and usage came on stdout (T1).
func TestValuesAloneOnStdoutNotesOnStderr(t *testing.T) {
	useTempConfig(t)
	run := func(command func(out, errOut *strings.Builder) int) (int, string, string) {
		var out, errOut strings.Builder
		code := command(&out, &errOut)
		return code, out.String(), errOut.String()
	}

	code, out, errOut := run(func(o, e *strings.Builder) int { return runConfig([]string{"path"}, strings.NewReader(""), o, e) })
	if code != 0 || strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "config.json\n") || !strings.Contains(errOut, "Not created yet") {
		t.Errorf("config path: %d %q %q", code, out, errOut)
	}
	code, out, errOut = run(func(o, e *strings.Builder) int {
		return runConfig([]string{"token", "new"}, strings.NewReader(""), o, e)
	})
	if token := strings.TrimSuffix(out, "\n"); code != 0 || len(token) != 2*generatedTokenBytes || strings.Contains(token, "\n") || !strings.Contains(errOut, "Saved") {
		t.Errorf("config token new: %d %q %q", code, out, errOut)
	}
	code, out, errOut = run(func(o, e *strings.Builder) int { return runConfig([]string{"token"}, strings.NewReader(""), o, e) })
	if code != 0 || len(strings.TrimSuffix(out, "\n")) != 2*generatedTokenBytes || errOut != "" {
		t.Errorf("config token: %d %q %q", code, out, errOut)
	}
	for _, c := range []struct {
		name    string
		command func(o, e *strings.Builder) int
	}{
		{"config frob", func(o, e *strings.Builder) int { return runConfig([]string{"frob"}, strings.NewReader(""), o, e) }},
		{"config get nope", func(o, e *strings.Builder) int {
			return runConfig([]string{"get", "nope"}, strings.NewReader(""), o, e)
		}},
		{"config set port abc", func(o, e *strings.Builder) int {
			return runConfig([]string{"set", "port", "abc"}, strings.NewReader(""), o, e)
		}},
		{"roots frob", func(o, e *strings.Builder) int { return runRoots([]string{"frob"}, o, e) }},
		{"roots remove", func(o, e *strings.Builder) int { return runRoots([]string{"remove", "/not/there"}, o, e) }},
		{"tunnel frob", func(o, e *strings.Builder) int { return runTunnel([]string{"frob"}, o, e) }},
		{"tunnel", func(o, e *strings.Builder) int { return runTunnel(nil, o, e) }},
	} {
		code, out, errOut := run(c.command)
		if code == 0 || out != "" || errOut == "" {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", c.name, code, out, errOut)
		}
	}
}
