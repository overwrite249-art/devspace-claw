package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mcp_coder/internal/chat"
	"mcp_coder/internal/config"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// rootsServer is a chat server whose config lives in a temp folder.
func rootsServer(t *testing.T) (*Server, string) {
	t.Helper()
	srv, _ := chatServer(t)
	srv.cfg.ConfigDir = t.TempDir()
	if err := config.SaveRoots(srv.cfg.ConfigDir, srv.registry.Roots()); err != nil {
		t.Fatal(err)
	}
	return srv, srv.registry.Roots()[0]
}

func slashes(roots []string) string {
	out := make([]string, len(roots))
	for i, r := range roots {
		out[i] = filepath.ToSlash(r)
	}
	return strings.Join(out, ",")
}

func TestChangeRootsKeepsTheConfigFileInStep(t *testing.T) {
	srv, first := rootsServer(t)
	second := filepath.ToSlash(t.TempDir())

	kept, err := srv.changeRoots(second, "")
	if err != nil || slashes(kept) != slashes([]string{first, second}) {
		t.Fatalf("add: %v %v", kept, err)
	}
	stored, _ := config.StoredRoots(srv.cfg.ConfigDir)
	if slashes(stored) != slashes(kept) {
		t.Errorf("config file holds %v, the server %v", stored, kept)
	}
	if _, err := srv.changeRoots("", "/not/a/root"); err == nil {
		t.Error("removing a root that is not there succeeded")
	}
	if kept, err := srv.changeRoots("", first); err != nil || slashes(kept) != second {
		t.Fatalf("remove: %v %v", kept, err)
	}
	if _, err := srv.changeRoots("", second); err == nil {
		t.Error("the last root was removed")
	}
	if _, err := srv.changeRoots(filepath.Join(second, "missing"), ""); err == nil {
		t.Error("a missing folder became a root")
	}
}

func TestEditedConfigFileReloadsTheRoots(t *testing.T) {
	t.Setenv("MCP_CODER_ALLOWED_ROOTS", "")
	old := configWatchEvery
	configWatchEvery = 20 * time.Millisecond
	t.Cleanup(func() { configWatchEvery = old })

	srv, _ := rootsServer(t)
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	srv.watchConfig(stop)

	// Written at once: the baseline was taken before watchConfig returned, so
	// no sleep is needed for the watcher to have seen the old file.
	fresh := filepath.ToSlash(t.TempDir())
	if err := config.SaveRoots(srv.cfg.ConfigDir, []string{fresh}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for slashes(srv.registry.Roots()) != fresh && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := slashes(srv.registry.Roots()); got != fresh {
		t.Fatalf("roots after the edit = %s, want %s", got, fresh)
	}
}

// Roots set by the environment outrank the config file at the start, and an
// edit of the file later does not take their place either.
func TestRootsFromTheEnvironmentOutlastAnEditedConfigFile(t *testing.T) {
	srv, first := rootsServer(t)
	t.Setenv("MCP_CODER_ALLOWED_ROOTS", first)
	if err := config.SaveRoots(srv.cfg.ConfigDir, []string{filepath.ToSlash(t.TempDir())}); err != nil {
		t.Fatal(err)
	}
	srv.reloadRoots()
	if got := slashes(srv.registry.Roots()); got != slashes([]string{first}) {
		t.Errorf("roots after the edit = %s, want the environment's %s", got, first)
	}
}

// With MCP_CODER_ALLOWED_ROOTS set, a root added on the page or in the
// terminal joins the running roots, and config.json gets the same change to its
// own list: the environment's roots belong to this run, and saved they would
// outlive the variable. They used to be written into the file.
func TestChangeRootsUnderTheEnvironmentKeepsItsRootsOutOfTheFile(t *testing.T) {
	srv, envRoot := rootsServer(t)
	fileRoot := filepath.ToSlash(t.TempDir())
	if err := config.SaveRoots(srv.cfg.ConfigDir, []string{fileRoot}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCP_CODER_ALLOWED_ROOTS", envRoot)
	added := filepath.ToSlash(t.TempDir())

	kept, err := srv.changeRoots(added, "")
	if err != nil || slashes(kept) != slashes([]string{envRoot, added}) {
		t.Fatalf("add: running roots %v, %v", kept, err)
	}
	stored, _ := config.StoredRoots(srv.cfg.ConfigDir)
	if slashes(stored) != slashes([]string{fileRoot, added}) {
		t.Errorf("after the add config.json holds %v, want its own %s and %s", stored, fileRoot, added)
	}

	// Taking out the environment's root changes this run, not the file.
	if kept, err := srv.changeRoots("", envRoot); err != nil || slashes(kept) != added {
		t.Fatalf("remove: running roots %v, %v", kept, err)
	}
	stored, _ = config.StoredRoots(srv.cfg.ConfigDir)
	if slashes(stored) != slashes([]string{fileRoot, added}) {
		t.Errorf("after the remove config.json holds %v, want %s and %s still", stored, fileRoot, added)
	}
}

func TestEditedConfigFileReloadsTheResultsShape(t *testing.T) {
	t.Setenv("MCP_CODER_RESULTS", "")
	srv, _ := rootsServer(t)
	if srv.resultMode(nil) != config.ResultsMerged {
		t.Fatalf("start mode = %s", srv.resultMode(nil))
	}
	cfg, err := config.LoadStored(srv.cfg.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Results = config.ResultsSplit
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	srv.reloadResults()
	if srv.resultMode(nil) != config.ResultsSplit {
		t.Errorf("after the edit mode = %s, want split", srv.resultMode(nil))
	}
	if got := srv.resultMode(mcp.Meta{resultsMetaKey: "text"}); got != config.ResultsText {
		t.Errorf("a call's own choice = %s, want text", got)
	}
}

func TestChatPageTodoAndRootsAPI(t *testing.T) {
	srv, first := rootsServer(t)
	handler := srv.routes(http.NewServeMux())
	good := map[string]string{"Origin": "http://127.0.0.1:7676", "X-Chat": "1", "Content-Type": "application/json"}
	do := func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr, r.Host = "127.0.0.1:50000", "127.0.0.1:7676"
		if method == http.MethodPost {
			for k, v := range good {
				r.Header.Set(k, v)
			}
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	if w := do("POST", "/chat/api/todo", `{"op":"add","text":"Check the tunnel"}`); w.Code != http.StatusOK {
		t.Fatalf("add: %d %s", w.Code, w.Body.String())
	}
	if w := do("POST", "/chat/api/todo", `{"op":"set","id":1,"status":"finished"}`); w.Code != http.StatusOK {
		t.Fatalf("set: %d %s", w.Code, w.Body.String())
	}
	// The page sets and clears a side item (TODO #153).
	if w := do("POST", "/chat/api/todo", `{"op":"set","id":1,"side":true}`); w.Code != http.StatusOK || !srv.chat.store.Todos()[0].Side {
		t.Fatalf("set side: %d %s", w.Code, w.Body.String())
	}
	if w := do("POST", "/chat/api/todo", `{"op":"set","id":1,"side":false}`); w.Code != http.StatusOK || srv.chat.store.Todos()[0].Side {
		t.Fatalf("clear side: %d %s", w.Code, w.Body.String())
	}
	if w := do("POST", "/chat/api/send", `{"text":"Port the client\nwith its tests","asTodo":true}`); w.Code != http.StatusOK {
		t.Fatalf("send as TODO: %d %s", w.Code, w.Body.String())
	}
	if w := do("POST", "/chat/api/todo", `{"op":"del","id":7}`); w.Code != http.StatusBadRequest {
		t.Errorf("deleting a missing item: %d", w.Code)
	}
	items := srv.chat.store.Todos()
	if len(items) != 2 || items[0].Status != chat.StatusDone || items[1].Text != "Port the client" || items[1].Note != "with its tests" {
		t.Fatalf("items = %+v", items)
	}

	var poll chatPollAnswer
	if err := json.Unmarshal(do("GET", "/chat/api/poll?init=1", "").Body.Bytes(), &poll); err != nil {
		t.Fatal(err)
	}
	if len(poll.Todos) != 2 || len(poll.Roots) != 1 || filepath.ToSlash(poll.Roots[0].Path) != filepath.ToSlash(first) {
		t.Fatalf("poll todos %+v roots %+v", poll.Todos, poll.Roots)
	}

	// The server keeps a root as the system writes it (C:\x on Windows),
	// however it was given: compare the slash forms.
	second := filepath.ToSlash(t.TempDir())
	hasRoot := func(body []byte) bool {
		var answer struct {
			Roots []struct {
				Path string `json:"path"`
			} `json:"roots"`
		}
		_ = json.Unmarshal(body, &answer)
		for _, r := range answer.Roots {
			if filepath.ToSlash(r.Path) == second {
				return true
			}
		}
		return false
	}
	if w := do("POST", "/chat/api/roots", `{"add":"`+second+`"}`); w.Code != http.StatusOK || !hasRoot(w.Body.Bytes()) {
		t.Fatalf("add root: %d %s", w.Code, w.Body.String())
	}
	if w := do("POST", "/chat/api/roots", `{"remove":"/nope"}`); w.Code != http.StatusBadRequest {
		t.Errorf("removing an unknown root: %d", w.Code)
	}
	if w := do("GET", "/chat/api/roots", ""); !hasRoot(w.Body.Bytes()) {
		t.Errorf("roots: %s", w.Body.String())
	}
}

func TestChatTerminalTodoAndRoots(t *testing.T) {
	srv, _ := rootsServer(t)
	term := &chatTerminal{hub: srv.chat, out: &strings.Builder{}, url: "u", server: srv}
	extra := filepath.ToSlash(t.TempDir())
	cases := []struct{ input, want string }{
		{"/todo add Write the docs", "added TODO #1"},
		{"/todo work 1", "TODO #1 is in work"},
		{"/todo", "#1 in work: Write the docs (user)"},
		{"/todo done #1", "is finished"},
		{"/todo del 1", "deleted TODO #1"},
		{"/todo frobnicate", "Use /todo"},
		{"/roots add " + extra, extra},
		{"/roots remove /nope", "Not changed"},
		{"/roots", "Allowed roots:"},
	}
	for _, c := range cases {
		// Roots are shown as the system writes them (C:\x on Windows).
		if got := term.handle(c.input); !strings.Contains(filepath.ToSlash(got), c.want) {
			t.Errorf("handle(%q) = %q, want it to contain %q", c.input, got, c.want)
		}
	}
}

// TestAConfigFileThatDoesNotParseKeepsTheRunningSettings: a typo saved into
// config.json used to read as the defaults, so the results shape fell back to
// merged; now the running shape and roots stay until the file parses again.
func TestAConfigFileThatDoesNotParseKeepsTheRunningSettings(t *testing.T) {
	t.Setenv("MCP_CODER_RESULTS", "")
	srv, _ := rootsServer(t)
	cfg, err := config.LoadStored(srv.cfg.ConfigDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Results = config.ResultsSplit
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	srv.reloadResults()
	roots := slashes(srv.registry.Roots())

	if err := os.WriteFile(config.FilePath(srv.cfg.ConfigDir), []byte("{\"results\": \"split\",,}"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.reloadResults()
	srv.reloadRoots()
	if got := srv.resultMode(nil); got != config.ResultsSplit {
		t.Errorf("after a broken edit the mode = %s, want split kept", got)
	}
	if got := slashes(srv.registry.Roots()); got != roots {
		t.Errorf("after a broken edit the roots = %s, want %s kept", got, roots)
	}
}

// TestEditedConfigFileReloadsBesideAMissingRoot pins D#1255 for the watcher:
// a hand edit that added a root was refused while another listed root was
// missing, with only a log line.
func TestEditedConfigFileReloadsBesideAMissingRoot(t *testing.T) {
	t.Setenv("MCP_CODER_ALLOWED_ROOTS", "")
	srv, first := rootsServer(t)
	gone := filepath.ToSlash(filepath.Join(t.TempDir(), "unplugged"))
	srv.cfg.AllowedRoots = append(srv.cfg.AllowedRoots, gone) // there at the start, gone since
	fresh := filepath.ToSlash(t.TempDir())
	if err := config.SaveRoots(srv.cfg.ConfigDir, []string{first, gone, fresh}); err != nil {
		t.Fatal(err)
	}
	srv.reloadRoots()
	if got, want := slashes(srv.registry.Roots()), slashes([]string{first, gone, fresh}); got != want {
		t.Errorf("roots after the edit = %s, want %s", got, want)
	}
}
