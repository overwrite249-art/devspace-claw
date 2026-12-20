package main

import (
	"strings"
	"testing"
)

// A saved setting says when it takes effect: a running server reloads the
// roots and the results shape within seconds, and needs a restart for the
// rest. config set port 8000 said only "Saved" (T10).
func TestASavedSettingSaysWhenItApplies(t *testing.T) {
	useTempConfig(t)
	var out strings.Builder
	if code := runConfig([]string{"set", "port", "7777"}, strings.NewReader(""), &out, &out); code != 0 || !strings.Contains(out.String(), "restart a running one") {
		t.Errorf("set port: %d\n%s", code, out.String())
	}
	out.Reset()
	if code := runConfig([]string{"set", "roots", t.TempDir()}, strings.NewReader(""), &out, &out); code != 0 || !strings.Contains(out.String(), "within a few seconds") || strings.Contains(out.String(), "restart") {
		t.Errorf("set roots: %d\n%s", code, out.String())
	}
	out.Reset()
	if code := runConfig([]string{"unset", "log.level"}, strings.NewReader(""), &out, &out); code != 0 || !strings.Contains(out.String(), "restart a running one") {
		t.Errorf("unset log.level: %d\n%s", code, out.String())
	}

	// The wizard says the same for what it saved.
	for _, c := range []struct {
		input []string
		want  string
	}{
		{[]string{"3", "7778", "s"}, "restart a running one"},
		{[]string{"11", "split", "s"}, "within a few seconds"},
	} {
		useTempConfig(t)
		// The tunnel off beforehand, so the save asks for no token.
		if code := runConfig([]string{"set", "tunnel.provider", "off"}, strings.NewReader(""), &out, &out); code != 0 {
			t.Fatal(out.String())
		}
		out.Reset()
		input := strings.Join(append([]string{t.TempDir()}, c.input...), "\n") + "\n"
		if code := runConfig(nil, strings.NewReader(input), &out, &out); code != 0 {
			t.Fatalf("wizard: %d\n%s", code, out.String())
		}
		if got := out.String()[strings.LastIndex(out.String(), "Saved"):]; !strings.Contains(got, c.want) {
			t.Errorf("wizard %v: want %q after Saved:\n%s", c.input, c.want, got)
		}
	}
}

// serve takes no options: mcp-coder serve --port 8000 ran on 7676 and said
// nothing of the --port (T11).
func TestServeRefusesWhatItDoesNotTake(t *testing.T) {
	var out strings.Builder
	if !serveArgs(nil, &out) || out.Len() != 0 {
		t.Errorf("serve with nothing: %q", out.String())
	}
	if serveArgs([]string{"--port", "8000"}, &out) || !strings.Contains(out.String(), "mcp-coder config set port 8000") || !strings.Contains(out.String(), "PORT=8000") {
		t.Errorf("serve --port 8000:\n%s", out.String())
	}
	out.Reset()
	if serveArgs([]string{"now"}, &out) || !strings.Contains(out.String(), "serve takes no options") {
		t.Errorf("serve now:\n%s", out.String())
	}
}
