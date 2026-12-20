package main

import (
	"strings"
	"testing"
)

func TestTheProviderDefaultsToCloudflared(t *testing.T) {
	useTempConfig(t)
	var out strings.Builder

	if code := runConfig([]string{"get", "tunnel.provider"}, strings.NewReader(""), &out, &out); code != 0 {
		t.Fatalf("get exited with %d: %s", code, out.String())
	}
	if got := strings.TrimSpace(out.String()); got != "cloudflared" {
		t.Errorf("the provider reads as %q, want cloudflared", got)
	}
}

func TestSetRejectsAnUnknownProvider(t *testing.T) {
	useTempConfig(t)
	var out strings.Builder

	for _, provider := range []string{"tailscale", "ngrok", "pinggy"} {
		if code := runConfig([]string{"set", "tunnel.provider", provider}, strings.NewReader(""), &out, &out); code == 0 {
			t.Fatalf("%s was accepted as a provider", provider)
		}
	}
	if !strings.Contains(out.String(), "cloudflared") {
		t.Errorf("the refusal does not list the providers: %s", out.String())
	}
}

func TestTheRemovedTunnelSettingsAreGone(t *testing.T) {
	useTempConfig(t)

	for _, key := range []string{"tunnel.domain", "tunnel.authtoken"} {
		var out strings.Builder
		if code := runConfig([]string{"get", key}, strings.NewReader(""), &out, &out); code == 0 {
			t.Errorf("%s is still a setting: %s", key, out.String())
		}
	}
}
