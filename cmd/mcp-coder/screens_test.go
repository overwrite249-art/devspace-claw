package main

import (
	"io"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"mcp_coder/internal/config"
)

// Every screen of the command line fits 80 columns, says "Usage" one way,
// and puts what to type where it stands out: help rows ran to 96 columns,
// usage came in four styles (one misaligned), and the next step was the
// faintest line on the screen ("Run 'mcp-coder help' for usage.", dim) (T2,
// T4, T6). The roots list lines up (T5).
func TestScreensFitAndSpeakOneWay(t *testing.T) {
	dir := useTempConfig(t)
	t.Setenv("MCP_CODER_PORT", closedPort(t))
	one, two := t.TempDir(), t.TempDir()
	var sink strings.Builder
	runRoots([]string{"add", one}, &sink, &sink)
	runRoots([]string{"add", two}, &sink, &sink)

	screens := map[string]string{"help": captureStdout(t, printHelp)}
	capture := func(name string, f func(out, errOut io.Writer)) {
		var b strings.Builder
		f(&b, &b)
		screens[name] = b.String()
	}
	in := strings.NewReader("")
	capture("config help", func(o, e io.Writer) { runConfig([]string{"help"}, in, o, e) })
	capture("config frob", func(o, e io.Writer) { runConfig([]string{"frob"}, in, o, e) })
	capture("config get nope", func(o, e io.Writer) { runConfig([]string{"get", "nope"}, in, o, e) })
	capture("config show", func(o, e io.Writer) { runConfig([]string{"show"}, in, o, e) })
	capture("tunnel help", func(o, e io.Writer) { runTunnel([]string{"help"}, o, e) })
	capture("roots", func(o, e io.Writer) { runRoots(nil, o, e) })
	capture("roots help", func(o, e io.Writer) { runRoots([]string{"help"}, o, e) })
	capture("chat help", func(o, e io.Writer) { runChat([]string{"help"}, in, o, e) })
	capture("tunnel doctor report", func(o, e io.Writer) {
		reportDoctor([]checkResult{{name: "config", state: checkFail, detail: "no named tunnel is set up, so the server would open a quick tunnel with a random URL", fix: "run: mcp-coder tunnel setup mcp.example.com"}}, o)
	})
	capture("not configured", func(o, e io.Writer) { reportNotConfiguredTo(e) })

	// A line may run long for a path it shows: the test's folders, and the
	// default state folder beside the test binary (deep under Windows'
	// temp). Paths are shown with / or \, so they are compared in the slash
	// form.
	state := config.DefaultConfig().StateDir
	showsPath := func(line string) bool {
		for _, p := range []string{dir, one, two, state} {
			if strings.Contains(filepath.ToSlash(line), filepath.ToSlash(p)) {
				return true
			}
		}
		return false
	}
	for name, text := range screens {
		for _, line := range strings.Split(text, "\n") {
			if utf8.RuneCountInString(line) > 80 && !showsPath(line) {
				t.Errorf("%s: %d columns: %q", name, utf8.RuneCountInString(line), line)
			}
		}
		for _, old := range []string{"Usage:", "Run '", "run: "} {
			if strings.Contains(text, old) {
				t.Errorf("%s still says %q:\n%s", name, old, text)
			}
		}
	}
	if !strings.Contains(screens["tunnel doctor report"], "$ mcp-coder tunnel setup mcp.example.com") {
		t.Errorf("the doctor's fix is not a command to type:\n%s", screens["tunnel doctor report"])
	}
	for _, usage := range []string{"config help", "tunnel help", "roots help", "chat help"} {
		if !strings.Contains(screens[usage], "\nUsage\n") {
			t.Errorf("%s has no Usage heading:\n%s", usage, screens[usage])
		}
	}
	// Each roots row starts its path in the same column.
	var cols []int
	for _, line := range strings.Split(filepath.ToSlash(screens["roots"]), "\n") {
		for _, root := range []string{filepath.ToSlash(one), filepath.ToSlash(two)} {
			if i := strings.Index(line, root); i >= 0 && strings.HasSuffix(line, root) {
				cols = append(cols, i)
			}
		}
	}
	if len(cols) != 2 || cols[0] != cols[1] {
		t.Errorf("the roots do not line up (%v):\n%s", cols, screens["roots"])
	}
	// The help says what the commands take.
	for _, want := range []string{"tunnel doctor [hostname]", "tunnel setup [--overwrite-dns] <hostname> [name]", "config get <key>", "config unset <key>", "chat clear", "MCP_CODER_CONFIG_DIR", "MCP_CODER_STATE_DIR"} {
		if !strings.Contains(screens["help"], want) {
			t.Errorf("help lacks %q:\n%s", want, screens["help"])
		}
	}
}
