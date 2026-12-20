package tools

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"mcp_coder/internal/shells"
)

// TestCommandsDoNotSeeTheServersSecrets: a command inherited the server's
// whole environment, so with MCP_CODER_AUTH_TOKEN set every bash call (and
// every build script it ran) could read the token (TODO #65).
func TestCommandsDoNotSeeTheServersSecrets(t *testing.T) {
	t.Setenv("MCP_CODER_AUTH_TOKEN", "tok-4e1f-secret")
	t.Setenv("TUNNEL_TOKEN", "tun-77aa-secret")
	t.Setenv("MCP_CODER_TEST_PLAIN", "plain-value-9")
	sel := currentShell()
	if sel.err != nil {
		t.Skip(sel.err)
	}
	show := map[shells.Kind]string{
		shells.KindPowerShell: "echo \"[$env:MCP_CODER_AUTH_TOKEN][$env:TUNNEL_TOKEN][$env:MCP_CODER_TEST_PLAIN]\"",
		shells.KindCmd:        "echo [%MCP_CODER_AUTH_TOKEN%][%TUNNEL_TOKEN%][%MCP_CODER_TEST_PLAIN%]",
	}[sel.shell.Kind]
	if show == "" {
		show = `echo "[$MCP_CODER_AUTH_TOKEN][$TUNNEL_TOKEN][$MCP_CODER_TEST_PLAIN]"`
	}
	check := func(how, out string) {
		t.Helper()
		if strings.Contains(out, "secret") {
			t.Errorf("%s: a command saw a secret: %q", how, out)
		}
		if !strings.Contains(out, "plain-value-9") {
			t.Errorf("%s: a command lost an ordinary variable: %q", how, out)
		}
	}
	_, out, err := RunBash(context.Background(), nil, BashInput{Command: show}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	check("foreground", out.Result)

	j := startJobAs(t, "Builder", show)
	<-j.done
	lines, _, _, _ := j.sink.snapshot(1, 100)
	check("background", strings.Join(lines, "\n"))
}

// An engine the server runs (rg, ast-grep, a version probe) gets none of
// its secrets either, as commands do (TODO #65, #201).
func TestEnginesDoNotSeeTheServersSecrets(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git to stand in for an engine")
	}
	t.Setenv("MCP_CODER_AUTH_TOKEN", "tok-4e1f-secret")
	t.Setenv("MCP_CODER_TEST_PLAIN", "plain-value-9")
	leak := []string{"-c", `alias.leak=!echo "[$MCP_CODER_AUTH_TOKEN][$MCP_CODER_TEST_PLAIN]"`, "leak"}
	res := runCapture(context.Background(), t.TempDir(), "git", leak, 30*time.Second, 1<<16)
	if res.err != nil || res.exitCode != 0 {
		t.Skipf("git runs no shell alias here: %v %s", res.err, res.stderr)
	}
	var streamed []string
	streamLines(context.Background(), t.TempDir(), "git", leak, 30*time.Second, func(line string) bool { streamed = append(streamed, line); return true })
	for how, out := range map[string]string{"captured": res.stdout, "streamed": strings.Join(streamed, "\n")} {
		if strings.Contains(out, "secret") || !strings.Contains(out, "plain-value-9") {
			t.Errorf("%s: an engine saw %q", how, out)
		}
	}
}

func TestChildEnvDropsOnlyTheSecrets(t *testing.T) {
	env := childEnv([]string{"PATH=/bin", "MCP_CODER_AUTH_TOKEN=x", "mcp_coder_auth_token=y", "TUNNEL_TOKEN=z", "MCP_CODER_TUNNEL_CREDENTIALS=c.json", "MCP_CODER_SHELL=bash", "=C:=C:\\x"})
	got := strings.Join(env, " ")
	want := "PATH=/bin MCP_CODER_SHELL=bash =C:=C:\\x"
	if runtimeIsCaseless {
		if got != want {
			t.Errorf("childEnv kept %q, want %q", got, want)
		}
	} else if got != "PATH=/bin mcp_coder_auth_token=y MCP_CODER_SHELL=bash =C:=C:\\x" {
		t.Errorf("childEnv kept %q", got)
	}
}
