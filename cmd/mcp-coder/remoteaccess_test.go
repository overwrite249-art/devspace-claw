package main

import (
	"strings"
	"testing"

	"mcp_coder/internal/config"
)

// A tunnel puts the server on the internet, and with no token that is a
// remote shell for anyone who finds its URL: doctor said "Ready to serve" for
// exactly that (T8). Since 523ba17 no tunnel opens without a token, so doctor
// says the asked-for tunnel won't come up, not that anyone could get in
// (Hermes F1, TODO #62).
func TestDoctorWarnsAboutAnOpenTunnel(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AllowedRoots = []string{t.TempDir()}
	cfg.Tunnel.Provider = config.TunnelCloudflared
	var out strings.Builder
	if problems := doctorReport(cfg, &out); problems == 0 {
		t.Errorf("an open tunnel is no problem to doctor:\n%s", out.String())
	}
	if got := out.String(); !strings.Contains(got, "no token") || !strings.Contains(got, "mcp-coder config token new") || strings.Contains(got, "Ready to serve") {
		t.Errorf("doctor on an open tunnel:\n%s", got)
	}
	if got := out.String(); !strings.Contains(got, "serve opens no tunnel") || strings.Contains(got, "anyone with the URL could run commands here") {
		t.Errorf("doctor talks as if the tunnel opened without a token:\n%s", got)
	}

	cfg.AuthToken = strings.Repeat("a", 32)
	out.Reset()
	if problems := doctorReport(cfg, &out); strings.Contains(out.String(), "no token") || problems != 0 && strings.Contains(out.String(), "Ready to serve") {
		t.Errorf("doctor with a token:\n%s", out.String())
	}

	cfg.Tunnel.Provider, cfg.AuthToken = config.TunnelOff, ""
	out.Reset()
	doctorReport(cfg, &out)
	if !strings.Contains(out.String(), "only this machine") {
		t.Errorf("doctor with the tunnel off:\n%s", out.String())
	}
}

// The wizard saves a tunnel without a token only when told to: at save it
// offers to make one, saying that serve opens no tunnel until then (it said
// anyone with the URL could run commands here, as if one opened: TODO #62).
func TestWizardOffersATokenWhenTheTunnelIsOn(t *testing.T) {
	for _, answer := range []string{"y", "n"} {
		dir := useTempConfig(t)
		// The roots a first run asks for, then the tunnel on (5), then save.
		input := strings.Join([]string{t.TempDir(), "5", "cloudflared", "s", answer}, "\n") + "\n"
		var out strings.Builder
		if code := runConfig(nil, strings.NewReader(input), &out, &out); code != 0 {
			t.Fatalf("the prompt exited with %d:\n%s", code, out.String())
		}
		saved, printed := readStoredConfig(t, dir), out.String()
		if !strings.Contains(printed, "no token is set") {
			t.Errorf("%s: no warning:\n%s", answer, printed)
		}
		if !strings.Contains(printed, "serve opens no tunnel") || strings.Contains(printed, "anyone with the URL could run commands here") {
			t.Errorf("%s: the warning talks as if the tunnel opened without a token:\n%s", answer, printed)
		}
		if answer == "y" && (len(saved.AuthToken) != 2*generatedTokenBytes || strings.Contains(printed, saved.AuthToken)) {
			t.Errorf("yes: token %q, and it must not be printed here:\n%s", saved.AuthToken, printed)
		}
		if answer == "n" && (saved.AuthToken != "" || !strings.Contains(printed, "mcp-coder config token new") || !strings.Contains(printed, "stays on this machine")) {
			t.Errorf("no: token %q:\n%s", saved.AuthToken, printed)
		}
	}
}

// The token advice works on every system: openssl is not on Windows, and the
// command that makes one is this program's own.
func TestTokenAdviceNeedsNoOpenSSL(t *testing.T) {
	s, ok := findSetting("authToken")
	if !ok {
		t.Fatal("no authToken setting")
	}
	err := s.parse(config.DefaultConfig(), "short")
	if err == nil {
		t.Fatal("a short token was taken")
	}
	if text := s.help + " " + err.Error(); strings.Contains(text, "openssl") || !strings.Contains(s.help, "mcp-coder config token new") || !strings.Contains(err.Error(), "mcp-coder config token new") {
		t.Errorf("help %q, error %q", s.help, err)
	}
}
