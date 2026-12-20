package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp_coder/internal/chat"
	"mcp_coder/internal/slots"
)

// calmMachine is the machine every test's slots see: plenty of memory and
// disk, an idle CPU. The real one's state (C: under 30 GB, low memory) posted
// into the tests' chats and moved their message ids (TODO #952).
type calmMachine struct{}

func (calmMachine) Sample() (slots.Sample, error) {
	disk := slots.Disk{Name: "C:", Free: 200 * slots.GB, Total: 256 * slots.GB}
	return slots.Sample{At: time.Now(), Free: 12 * slots.GB, Total: 16 * slots.GB, Commit: 40, CPU: 10,
		SystemDisk: disk, Disks: []slots.Disk{disk}}, nil
}

// sandboxVars are the folders the server reads on its own when nothing names
// them. Unset, a test that calls Start (start_test.go, startupscreen_test.go)
// imported the hints in ~/.mcp-coder/hints/pending, moving a developer's real
// notes to consumed, and read the real state and config folders.
var sandboxVars = map[string]string{
	"MCP_CODER_HINT_DIR":   "hints",
	"MCP_CODER_STATE_DIR":  "state",
	"MCP_CODER_CONFIG_DIR": "config",
}

// TestMain points every folder the server would find by itself at a throwaway
// one, so no test in this package reads or moves anything of the machine's.
// A test that needs its own sets it again with t.Setenv.
//
// A process started by a test (the tunnel tests re-run this binary as a fake
// cloudflared) inherits the parent's sandbox and uses it: one of its own was
// never removed, since such a helper exits or is killed.
func TestMain(m *testing.M) {
	if os.Getenv("GO_TUNNEL_HELPER") != "" || inheritedSandbox() {
		os.Exit(m.Run())
	}
	sandbox, err := os.MkdirTemp("", sandboxPrefix)
	if err != nil {
		fmt.Fprintln(os.Stderr, "no temp folder for the test sandbox:", err)
		os.Exit(1)
	}
	for name, sub := range sandboxVars {
		if err := os.Setenv(name, filepath.Join(sandbox, sub)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	code := m.Run()
	_ = os.RemoveAll(sandbox)
	os.Exit(code)
}

func TestNoTestReachesTheMachinesOwnFolders(t *testing.T) {
	for name := range sandboxVars {
		if dir := os.Getenv(name); !strings.Contains(dir, sandboxPrefix) {
			t.Errorf("%s = %q, want the test sandbox", name, dir)
		}
	}
	if dir := chat.LegacyHintDir(); !strings.Contains(dir, sandboxPrefix) {
		t.Errorf("Start would import hints from %q, want the test sandbox", dir)
	}
}

// sandboxPrefix names the folders TestMain makes.
const sandboxPrefix = "mcp-coder-server-test-"

// inheritedSandbox reports whether every sandbox variable already points into
// a sandbox, as in a process a test started. A helper (GO_TUNNEL_HELPER) is
// let through whatever it inherited: a test may have pointed a variable at a
// t.TempDir of its own.
func inheritedSandbox() bool {
	for name := range sandboxVars {
		if !strings.Contains(os.Getenv(name), sandboxPrefix) {
			return false
		}
	}
	return true
}
