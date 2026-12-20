package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// protectedLayout is a root that holds the server's own folders, as when the
// server sits inside a project or a root is a parent of its install: a config
// folder with a custom name, a state folder and a credentials file.
func protectedLayout(t *testing.T) (root, configDir, stateDir, credentials string) {
	t.Helper()
	root = t.TempDir()
	configDir = filepath.Join(root, "settings")
	stateDir = filepath.Join(root, "server-state")
	credentials = filepath.Join(root, "tunnel-creds.json")
	for _, dir := range []string{configDir, stateDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{filepath.Join(configDir, "config.json"), credentials, filepath.Join(root, "main.go")} {
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(SetProtected([]Protected{
		{Path: configDir, What: "configuration folder"},
		{Path: stateDir, What: "state folder"},
		{Path: credentials, What: "tunnel credentials"},
	}))
	return root, configDir, stateDir, credentials
}

// TestResolvePathRefusesTheServersOwnFiles pins D#1233: a root that holds the
// config or state folder let the file tools read the token and the tunnel
// credentials, and write config.json, which the server reloads (wider roots).
func TestResolvePathRefusesTheServersOwnFiles(t *testing.T) {
	root, configDir, _, _ := protectedLayout(t)
	if err := os.Symlink(configDir, filepath.Join(root, "innocent")); err != nil {
		t.Logf("no symlinks here: %v", err)
	}

	tests := []struct {
		name string
		path string
		what string
	}{
		{name: "config.json", path: "settings/config.json", what: "configuration folder"},
		{name: "the config folder", path: "settings", what: "configuration folder"},
		{name: "a new file in it", path: "settings/extra.json", what: "configuration folder"},
		{name: "the state folder", path: "server-state/chat/chat.jsonl", what: "state folder"},
		{name: "the credentials", path: "tunnel-creds.json", what: "tunnel credentials"},
		{name: "an absolute path", path: filepath.Join(configDir, "config.json"), what: "configuration folder"},
		{name: "a climb back in", path: "src/../settings/config.json", what: "configuration folder"},
	}
	if _, err := os.Lstat(filepath.Join(root, "innocent")); err == nil {
		tests = append(tests, struct {
			name string
			path string
			what string
		}{name: "through a symlink", path: "innocent/config.json", what: "configuration folder"})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolvePath(tt.path, root, []string{root})
			if err == nil {
				t.Fatalf("ResolvePath(%q) = %s, want it refused", tt.path, got)
			}
			if !strings.Contains(err.Error(), tt.what) {
				t.Errorf("error %q should say it is the server's %s", err, tt.what)
			}
		})
	}

	for _, ok := range []string{"main.go", ".", "settings-notes.md", "server-statement.txt"} {
		if _, err := ResolvePath(ok, root, []string{root}); err != nil {
			t.Errorf("ResolvePath(%q) refused an ordinary path: %v", ok, err)
		}
	}
}

func TestOpenWorkspaceRefusesTheServersOwnFolders(t *testing.T) {
	root, configDir, stateDir, _ := protectedLayout(t)
	registry := newTestRegistry(root)
	for _, dir := range []string{configDir, stateDir} {
		if ctx, err := registry.OpenWorkspace(dir); err == nil {
			t.Errorf("OpenWorkspace(%s) opened %s, want it refused", dir, ctx.Workspace.Root)
		}
	}
	if _, err := registry.OpenWorkspace(root); err != nil {
		t.Errorf("the root that holds them still opens: %v", err)
	}
}

func TestWalkWorkspaceSkipsTheServersOwnFiles(t *testing.T) {
	root, _, _, _ := protectedLayout(t)
	var seen []string
	_ = WalkWorkspace(root, func(path string, _ os.FileInfo) error {
		rel, _ := filepath.Rel(root, path)
		seen = append(seen, filepath.ToSlash(rel))
		return nil
	})
	if strings.Join(seen, ",") != "main.go" {
		t.Errorf("WalkWorkspace visited %v, want only main.go", seen)
	}
}

func TestSetProtectedRestores(t *testing.T) {
	root, _, _, _ := protectedLayout(t)
	restore := SetProtected(nil)
	if _, err := ResolvePath("settings/config.json", root, []string{root}); err != nil {
		t.Errorf("with nothing protected the path is refused: %v", err)
	}
	restore()
	if _, err := ResolvePath("settings/config.json", root, []string{root}); err == nil {
		t.Error("restore did not bring the protection back")
	}
}

func TestIsProtectedAndProtectedUnder(t *testing.T) {
	root, configDir, _, _ := protectedLayout(t)
	if !IsProtected(filepath.Join(configDir, "config.json")) || IsProtected(filepath.Join(root, "main.go")) {
		t.Error("IsProtected does not tell the config file from main.go")
	}
	got := strings.Join(ProtectedUnder(root), ",")
	if got != "settings,server-state,tunnel-creds.json" {
		t.Errorf("ProtectedUnder(root) = %s", got)
	}
	if got := ProtectedUnder(configDir); len(got) != 1 || got[0] != "." {
		t.Errorf("ProtectedUnder(the config folder) = %v, want [.]", got)
	}
	if got := ProtectedUnder(t.TempDir()); len(got) != 0 {
		t.Errorf("ProtectedUnder(an unrelated folder) = %v", got)
	}
}
