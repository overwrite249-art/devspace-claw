package config

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestSaveRootsKeepsTheOtherSettings(t *testing.T) {
	dir := t.TempDir()
	cfg := mustLoadStored(t, dir)
	cfg.Port = 8123
	cfg.AuthToken = "secret"
	cfg.AllowedRoots = []string{"/a"}
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}
	if err := SaveRoots(dir, []string{"/a", "/b"}); err != nil {
		t.Fatal(err)
	}
	again := mustLoadStored(t, dir)
	if again.Port != 8123 || again.AuthToken != "secret" || strings.Join(again.AllowedRoots, ",") != "/a,/b" {
		t.Errorf("after SaveRoots: port %d, token %q, roots %v", again.Port, again.AuthToken, again.AllowedRoots)
	}
	roots, err := StoredRoots(dir)
	if err != nil || strings.Join(roots, ",") != "/a,/b" {
		t.Errorf("StoredRoots = %v, %v", roots, err)
	}
	info, err := os.Stat(FilePath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("config file mode %v lets others read the token", mode)
	}
	if roots, err := StoredRoots(t.TempDir()); err != nil || roots != nil {
		t.Errorf("a missing file gives %v, %v", roots, err)
	}
}

func TestNormalizeResultMode(t *testing.T) {
	for in, want := range map[ResultMode]ResultMode{
		"": ResultsMerged, "merged": ResultsMerged, " Split ": ResultsSplit, "TEXT": ResultsText, "both": ResultsMerged,
	} {
		if got := NormalizeResultMode(in); got != want {
			t.Errorf("NormalizeResultMode(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestSaveRootsLeavesAFileThatDoesNotParseAlone pins D#1225: a config.json
// with a typo used to read as the defaults, and saving the roots then wrote
// those defaults over it, losing the token and the tunnel settings for good.
func TestSaveRootsLeavesAFileThatDoesNotParseAlone(t *testing.T) {
	dir := t.TempDir()
	broken := []byte("{\"authToken\": \"secret\", \"port\": 8123,,}\n")
	if err := os.WriteFile(FilePath(dir), broken, 0o600); err != nil {
		t.Fatal(err)
	}

	err := SaveRoots(dir, []string{"/a"})
	if err == nil || !strings.Contains(err.Error(), FilePath(dir)) {
		t.Errorf("SaveRoots over a file that does not parse = %v, want an error naming the file", err)
	}
	if got, _ := os.ReadFile(FilePath(dir)); !bytes.Equal(got, broken) {
		t.Errorf("SaveRoots rewrote the file:\n%s", got)
	}
}
