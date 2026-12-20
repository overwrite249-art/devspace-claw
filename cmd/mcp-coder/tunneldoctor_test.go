package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mcp_coder/internal/config"
)

// doctorConfig is a config that looks exactly like a working setup, so each test
// below can break one link and check that the doctor blames that link.
func doctorConfig(t *testing.T) *config.Config {
	t.Helper()

	dir := useTunnelConfig(t)
	credentials := filepath.Join(dir, "cloudflared-webcoder.json")
	if err := os.WriteFile(credentials, []byte(`{"TunnelSecret":"kept"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := storedConfig(t)
	cfg.Tunnel.Provider = config.TunnelCloudflared
	cfg.Tunnel.Cloudflared = testTunnelID
	cfg.Tunnel.Credentials = "cloudflared-webcoder.json"
	cfg.PublicBaseURL = "https://mcp.example.com"
	return cfg
}

func findCheck(results []checkResult, name string) (checkResult, bool) {
	for _, result := range results {
		if result.name == name {
			return result, true
		}
	}
	return checkResult{}, false
}

func TestDoctorPassesWhenEveryLinkIsSound(t *testing.T) {
	cfg := doctorConfig(t)
	calls := []string{}
	deps := doctorDeps{
		exe: "cloudflared",
		run: scriptedCloudflared(t, map[string][]scriptedAnswer{
			"list": {{output: `[{"id":"` + testTunnelID + `","name":"webcoder"}]`}},
			"info": {{output: `{"id":"` + testTunnelID + `","connections":[{"id":"one"}]}`}},
		}, &calls),
		cname: func(string) (string, error) { return testTunnelID + ".cfargotunnel.com.", nil },
		probe: func(string, string) (int, error) { return 200, nil },
	}

	for _, result := range diagnoseTunnel(cfg, "mcp.example.com", deps) {
		if result.state == checkFail {
			t.Errorf("check %q failed on a healthy tunnel: %s", result.name, result.detail)
		}
	}
}

// The failure this command was written for: everything is running, and the
// hostname still points at a tunnel that was deleted. The only visible symptom
// is an HTTP 530, which says nothing about DNS.
func TestDoctorBlamesTheStaleRecordRatherThanTheServer(t *testing.T) {
	cfg := doctorConfig(t)
	calls := []string{}
	deps := doctorDeps{
		exe: "cloudflared",
		run: scriptedCloudflared(t, map[string][]scriptedAnswer{
			"list": {{output: `[{"id":"` + testTunnelID + `","name":"webcoder"}]`}},
			"info": {{output: `{"id":"` + testTunnelID + `","connections":[{"id":"one"}]}`}},
		}, &calls),
		cname: func(string) (string, error) {
			return "2d9f97fe-8e4b-45a2-bb14-4d7060a118c8.cfargotunnel.com.", nil
		},
		probe: func(string, string) (int, error) { return 530, nil },
	}

	results := diagnoseTunnel(cfg, "mcp.example.com", deps)

	dns, ok := findCheck(results, "dns")
	if !ok {
		t.Fatal("the dns check never ran")
	}
	if dns.state != checkFail {
		t.Fatalf("the dns check came out %v against a record naming another tunnel", dns.state)
	}
	if !strings.Contains(dns.fix, "--overwrite-dns") {
		t.Errorf("the fix is %q, want the command that repairs the record", dns.fix)
	}

	// The connector is up, so nothing may suggest starting the server.
	if connector, _ := findCheck(results, "connector"); connector.state == checkFail {
		t.Error("a live connector was reported as missing")
	}
}

func TestDoctorSaysWhenNothingIsRunningTheTunnel(t *testing.T) {
	cfg := doctorConfig(t)
	calls := []string{}
	deps := doctorDeps{
		exe: "cloudflared",
		run: scriptedCloudflared(t, map[string][]scriptedAnswer{
			"list": {{output: `[{"id":"` + testTunnelID + `","name":"webcoder"}]`}},
			"info": {{output: `{"id":"` + testTunnelID + `","connections":[]}`}},
		}, &calls),
		cname: func(string) (string, error) { return testTunnelID + ".cfargotunnel.com", nil },
		probe: func(string, string) (int, error) { return 530, nil },
	}

	results := diagnoseTunnel(cfg, "mcp.example.com", deps)

	connector, ok := findCheck(results, "connector")
	if !ok {
		t.Fatal("the connector check never ran")
	}
	if connector.state != checkFail {
		t.Fatal("a tunnel with nothing behind it was reported as healthy")
	}
	if !strings.Contains(connector.fix, "serve") {
		t.Errorf("the fix is %q, want it to say to start the server", connector.fix)
	}
	// The record is correct here, so the doctor must not blame DNS as well.
	if dns, _ := findCheck(results, "dns"); dns.state == checkFail {
		t.Errorf("a correct record was blamed for a missing connector: %s", dns.detail)
	}
}

// A 401 means the request reached the server and was turned away by its own
// auth, which proves the tunnel works. Reporting that as a fault would send
// someone off rebuilding a tunnel that is fine.
func TestDoctorTreatsAnUnauthorisedAnswerAsProofTheTunnelWorks(t *testing.T) {
	cfg := doctorConfig(t)
	calls := []string{}
	deps := doctorDeps{
		exe: "cloudflared",
		run: scriptedCloudflared(t, map[string][]scriptedAnswer{
			"list": {{output: `[{"id":"` + testTunnelID + `","name":"webcoder"}]`}},
			"info": {{output: `{"id":"` + testTunnelID + `","connections":[{"id":"one"}]}`}},
		}, &calls),
		cname: func(string) (string, error) { return testTunnelID + ".cfargotunnel.com", nil },
		probe: func(string, string) (int, error) { return 401, nil },
	}

	public, ok := findCheck(diagnoseTunnel(cfg, "mcp.example.com", deps), "public url")
	if !ok {
		t.Fatal("the public url check never ran")
	}
	if public.state == checkFail {
		t.Errorf("a 401 from the server itself was reported as a broken tunnel: %s", public.detail)
	}
}

func TestDoctorReportsAConfigThatWasNeverSetUp(t *testing.T) {
	useTunnelConfig(t)
	cfg := storedConfig(t)

	results := diagnoseTunnel(cfg, "", doctorDeps{})

	for _, name := range []string{"config", "hostname", "tunnel id", "credentials"} {
		result, ok := findCheck(results, name)
		if !ok {
			t.Fatalf("the %q check never ran", name)
		}
		if result.state != checkFail {
			t.Errorf("the %q check passed on a config with no tunnel", name)
		}
		if result.fix == "" {
			t.Errorf("the %q check failed without saying what to do about it", name)
		}
	}
}

func TestHostnameFromBaseURLIgnoresTheLoopbackDefault(t *testing.T) {
	for _, raw := range []string{"", "http://127.0.0.1:7676", "http://localhost:7676"} {
		if host := hostnameFromBaseURL(raw); host != "" {
			t.Errorf("hostnameFromBaseURL(%q) is %q, want nothing", raw, host)
		}
	}
	if host := hostnameFromBaseURL("https://mcp.example.com"); host != "mcp.example.com" {
		t.Errorf("hostnameFromBaseURL is %q, want mcp.example.com", host)
	}
}

// cloudflared has spelled this key both ways across versions, and a healthy
// tunnel reported as dead on a version bump is worse than no check at all.
func TestConnectorCountAcceptsEitherSpelling(t *testing.T) {
	if got := connectorCount(`{"connections":[{"id":"a"},{"id":"b"}]}`); got != 2 {
		t.Errorf("connectorCount is %d, want 2", got)
	}
	if got := connectorCount(`{"conns":[{"id":"a"}]}`); got != 1 {
		t.Errorf("connectorCount is %d, want 1", got)
	}
	if got := connectorCount("cloudflared said something else entirely"); got != 0 {
		t.Errorf("connectorCount is %d, want 0", got)
	}
}

// The reconcile is allowed to fail, and when it does the run must stop rather
// than report success over a record nobody has confirmed.
func TestSetupStopsWhenTheExistingRecordCannotBeReconciled(t *testing.T) {
	dir := useTunnelConfig(t)
	if err := os.WriteFile(filepath.Join(dir, "cloudflared-webcoder.json"), []byte(`{"TunnelSecret":"kept"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	calls := []string{}
	run := scriptedCloudflared(t, map[string][]scriptedAnswer{
		"list": {{output: `[{"id":"` + testTunnelID + `","name":"webcoder"}]`}},
		"route": {
			{
				output: "failed to add route: code: 1003, reason: An A, AAAA, or CNAME record with that host already exists.",
				err:    errors.New("exit status 1"),
			},
			{
				output: "failed to add route: code: 1004, reason: zone not found",
				err:    errors.New("exit status 1"),
			},
		},
	}, &calls)

	// The record names another tunnel, so setup tries to rewrite it.
	fakeDNS(t, map[string]string{"mcp.example.com": "0e1a2b3c-0000-4000-8000-000000000000.cfargotunnel.com."})
	cfg := storedConfig(t)
	cfg.Tunnel.Cloudflared = testTunnelID
	var out bytes.Buffer
	err := setupTunnel(cfg, "mcp.example.com", "", false, run, &out)
	if err == nil {
		t.Fatal("a record that could not be reconciled was reported as success")
	}
	if !strings.Contains(err.Error(), "zone not found") {
		t.Errorf("error was %q, want cloudflared's own reason", err)
	}
	if cfg.PublicBaseURL == "https://mcp.example.com" {
		t.Error("the config was pointed at a hostname whose record was never confirmed")
	}
}

// cloudflared writes credentials read-only and leaves them behind when a tunnel
// is deleted, so recreating the tunnel used to fail on a file cloudflared itself
// had written.
func TestSetupReplacesReadOnlyCredentialsLeftByADeletedTunnel(t *testing.T) {
	dir := useTunnelConfig(t)
	stale := filepath.Join(dir, "cloudflared-mcp-example-com.json")
	if err := os.WriteFile(stale, []byte(`{"TunnelSecret":"stale"}`), 0o444); err != nil {
		t.Fatal(err)
	}

	calls := []string{}
	run := scriptedCloudflared(t, map[string][]scriptedAnswer{
		"list":   {{output: "[]"}},
		"create": {{output: "Created tunnel mcp-example-com with id " + testTunnelID}},
		"route":  {{output: "Added CNAME mcp.example.com which will route to this tunnel"}},
	}, &calls)

	cfg := storedConfig(t)
	var out bytes.Buffer
	if err := setupTunnel(cfg, "mcp.example.com", "", false, run, &out); err != nil {
		t.Fatalf("setupTunnel: %v", err)
	}

	content, err := os.ReadFile(stale)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(content), "stale") {
		t.Errorf("the credentials file still holds %q, want the new tunnel's own credentials", content)
	}
}

// The folder cloudflared is told to write into is the one thing it will not
// create, and its failure deletes the tunnel it just made.
func TestSetupCreatesTheConfigFolderBeforeCloudflaredWritesIntoIt(t *testing.T) {
	dir := useTunnelConfig(t)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}

	calls := []string{}
	run := scriptedCloudflared(t, map[string][]scriptedAnswer{
		"list":   {{output: "[]"}},
		"create": {{output: "Created tunnel mcp-example-com with id " + testTunnelID}},
		"route":  {{output: "Added CNAME mcp.example.com which will route to this tunnel"}},
	}, &calls)

	cfg := storedConfig(t)
	var out bytes.Buffer
	if err := setupTunnel(cfg, "mcp.example.com", "", false, run, &out); err != nil {
		t.Fatalf("setupTunnel: %v", err)
	}

	if !credentialsPresent(filepath.Join(dir, "cloudflared-mcp-example-com.json")) {
		t.Error("the credentials file was not written into a folder that did not exist yet")
	}
}
