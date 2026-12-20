package workspace

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/google/uuid"
	"mcp_coder/internal/config"
)

// Workspace represents an open workspace session.
type Workspace struct {
	ID   string `json:"id"`
	Root string `json:"root"`

	// Notice carries a one-off message about automatic recovery. It is set on
	// the copy handed back to a caller and never on the cached workspace.
	Notice string `json:"notice,omitempty"`

	// Fallback marks a copy that is the default root only because the caller
	// had no workspace of its own: "default", "latest" with nothing opened, a
	// stale id recovered there. A read may go on; a tool that changes files or
	// runs commands refuses it (the default root may be any folder, a backup
	// drive for one). Never set on the cached workspace.
	Fallback bool `json:"-"`
}

// WorkspaceContext holds a workspace along with discovered agents files.
type WorkspaceContext struct {
	Workspace            *Workspace        `json:"workspace"`
	AgentsFiles          []AgentsFile      `json:"agentsFiles"`
	AvailableAgentsFiles []AgentsFileEntry `json:"availableAgentsFiles"`
	// AvailableAgentsCut says why AvailableAgentsFiles may be incomplete.
	AvailableAgentsCut string `json:"availableAgentsCut,omitempty"`
	// Git is the repository state at the moment the workspace was opened, so a
	// caller knows about uncommitted work before it starts editing over it.
	Git GitState `json:"git"`
}

// AgentsFile represents a loaded AGENTS.md/CLAUDE.md file.
type AgentsFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	// Note says what was left out: a cut, or why the file was not read.
	Note string `json:"note,omitempty"`
}

// AgentsFileEntry represents a discovered but unloaded agents file.
type AgentsFileEntry struct {
	Path string `json:"path"`
}

// workspaceNamespace seeds the name-based workspace identifiers. Changing it
// would orphan every identifier clients have saved.
var workspaceNamespace = uuid.MustParse("6f1d3c52-8a4e-4f0b-9c7d-2e5a1b9f0c31")

// workspaceID derives the identifier from the root itself, so it survives a
// server restart: a client that saved it lands back on the same project
// instead of whichever workspace happened to be used last.
func workspaceID(root string) string {
	key := filepath.Clean(root)
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	return "ws_" + uuid.NewSHA1(workspaceNamespace, []byte(key)).String()
}

// Registry keeps the open workspaces in memory. Identifiers are derived from
// the root (see workspaceID), and each one opened is also noted on disk beside
// the chat log (knownFile), so after a restart an identifier reopens its own
// folder, a configured root or not. An identifier never seen is moved to the
// latest or default root with a notice, unless it names an agent: several
// agents share the server, and the latest folder may be another agent's (see
// GetWorkspace).
type Registry struct {
	cfg        *config.Config
	workspaces map[string]*Workspace
	// known maps every identifier ever opened to its root, oldest first in
	// knownOrder; kept in knownFile when there is a state folder. Guarded by mu.
	known      map[string]string
	knownOrder []string
	// latest is, per caller, the id of the workspace it opened or used last:
	// keyed by the agent's tag (SplitAgentTag), "" for callers without one.
	// One id for the whole server sent an anonymous caller's "latest", and the
	// recovery of its stale ids, into another agent's folder. Guarded by mu.
	latest map[string]string
	mu     sync.RWMutex
	// rootsMu guards cfg.AllowedRoots, which the chat page, the CLI and an
	// edited config file replace while the server runs (SetRoots).
	rootsMu sync.RWMutex
	// dropped names the workspaces SetRoots closed, so a later call with one
	// of their ids learns why it no longer works. Guarded by mu.
	dropped map[string]bool
}

// knownFile is where the opened identifiers are kept, in the state folder.
const knownFile = "workspaces.json"

// maxKnown bounds the identifiers kept; the oldest go first.
const maxKnown = 500

// knownEntry is one line of knownFile.
type knownEntry struct {
	ID   string `json:"id"`
	Root string `json:"root"`
}

// NewRegistry creates a new workspace registry and reads the identifiers an
// earlier run opened.
func NewRegistry(cfg *config.Config) *Registry {
	r := &Registry{
		cfg:        cfg,
		workspaces: make(map[string]*Workspace),
		known:      make(map[string]string),
		latest:     make(map[string]string),
	}
	if path := r.knownPath(); path != "" {
		if data, err := os.ReadFile(path); err == nil {
			var entries []knownEntry
			if json.Unmarshal(data, &entries) == nil {
				for _, e := range entries {
					r.rememberLocked(e.ID, e.Root)
				}
			}
		}
	}
	return r
}

func (r *Registry) knownPath() string {
	if r.cfg == nil || strings.TrimSpace(r.cfg.StateDir) == "" {
		return ""
	}
	return filepath.Join(r.cfg.StateDir, knownFile)
}

// rememberLocked notes an identifier's root and reports whether that was
// news. The caller holds mu (or owns the registry still being built).
func (r *Registry) rememberLocked(id, root string) bool {
	if id == "" || root == "" || r.known[id] == root {
		return false
	}
	if _, ok := r.known[id]; !ok {
		r.knownOrder = append(r.knownOrder, id)
	}
	r.known[id] = root
	for len(r.knownOrder) > maxKnown {
		delete(r.known, r.knownOrder[0])
		r.knownOrder = r.knownOrder[1:]
	}
	return true
}

// saveKnownLocked writes knownFile whole, through a temporary file so a crash
// leaves the old one. The caller holds mu.
func (r *Registry) saveKnownLocked() {
	path := r.knownPath()
	if path == "" {
		return
	}
	entries := make([]knownEntry, 0, len(r.knownOrder))
	for _, id := range r.knownOrder {
		entries = append(entries, knownEntry{ID: id, Root: r.known[id]})
	}
	data, err := json.Marshal(entries)
	if err != nil || os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	tmp := path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) != nil || os.Rename(tmp, path) != nil {
		_ = os.Remove(tmp)
	}
}

// OpenWorkspace opens a local directory as a workspace for a caller without
// an agent tag.
func (r *Registry) OpenWorkspace(rootPath string) (*WorkspaceContext, error) {
	return r.OpenWorkspaceFor(rootPath, "")
}

// OpenWorkspaceFor opens a local directory as a workspace for the agent with
// tag ("" for none); it becomes that caller's "latest".
func (r *Registry) OpenWorkspaceFor(rootPath, tag string) (*WorkspaceContext, error) {
	if strings.TrimSpace(rootPath) == "" || strings.EqualFold(strings.TrimSpace(rootPath), "default") {
		rootPath = r.defaultRoot()
	}

	return r.openRoot(rootPath, tag, true)
}

// forgetLatestLocked drops id as anyone's latest. The caller holds mu.
func (r *Registry) forgetLatestLocked(id string) {
	for tag, latest := range r.latest {
		if latest == id {
			delete(r.latest, tag)
		}
	}
}

// Roots is the configured roots as they stand: unlike AllowedRoots, it does
// not stand in the working directory for an empty list.
func (r *Registry) Roots() []string {
	return r.roots()
}

// roots is a copy of the allowed roots as they stand.
func (r *Registry) roots() []string {
	r.rootsMu.RLock()
	defer r.rootsMu.RUnlock()
	return append([]string(nil), r.cfg.AllowedRoots...)
}

// SetRoots replaces the allowed roots (see CleanRoots for which may be missing) and returns
// them as kept: absolute, with forward slashes, without duplicates. An open
// workspace under a root that is gone stops working at once.
func (r *Registry) SetRoots(roots []string) ([]string, error) {
	clean, err := CleanRoots(roots, r.roots())
	if err != nil {
		return nil, err
	}
	r.rootsMu.Lock()
	r.cfg.AllowedRoots = clean
	r.rootsMu.Unlock()

	r.mu.Lock()
	for id, ws := range r.workspaces {
		if !insideAny(ws.Root, clean) {
			delete(r.workspaces, id)
			if r.dropped == nil {
				r.dropped = map[string]bool{}
			}
			r.dropped[id] = true
			r.forgetLatestLocked(id)
		}
	}
	r.mu.Unlock()
	return append([]string(nil), clean...), nil
}

// CleanRoots checks roots for SetRoots and returns them absolute, with
// forward slashes and without duplicates. A root being added must be an
// existing folder. One already in current may be missing for now (an
// unplugged drive, a clone being recloned): it stays, so that one missing
// root does not block every other change. At least one root must exist, or
// no workspace could be opened.
func CleanRoots(roots, current []string) ([]string, error) {
	had := map[string]bool{}
	for _, root := range current {
		if abs, err := filepath.Abs(strings.TrimSpace(root)); err == nil {
			had[pathKey(abs)] = true
		}
	}
	var clean []string
	seen := map[string]bool{}
	existing := 0
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", root, err)
		}
		key := pathKey(abs)
		if seen[key] {
			continue
		}
		info, err := os.Stat(abs)
		switch {
		case err == nil && info.IsDir():
			existing++
		case had[key]:
			// Kept as it was; see above.
		case os.IsNotExist(err):
			return nil, fmt.Errorf("cannot find %s", abs)
		case err != nil:
			return nil, fmt.Errorf("cannot read %s: %w", abs, err)
		default:
			return nil, fmt.Errorf("%s is a file, not a folder", abs)
		}
		seen[key] = true
		clean = append(clean, filepath.ToSlash(filepath.Clean(abs)))
	}
	if len(clean) == 0 {
		return nil, fmt.Errorf("keep at least one root: with none, no workspace can be opened")
	}
	if existing == 0 {
		return nil, fmt.Errorf("none of %s exists, so no workspace could be opened; keep or add a root that does", strings.Join(clean, ", "))
	}
	return clean, nil
}

// insideAny reports whether path is one of roots or under one.
func insideAny(path string, roots []string) bool {
	for _, root := range roots {
		if IsPathInsideRoot(path, root) {
			return true
		}
	}
	return false
}

// openRoot opens rootPath as a workspace. adopt makes it the caller's (tag's)
// latest; a fallback to the default root does not, or the next call would
// take it for a folder the caller chose.
func (r *Registry) openRoot(rootPath, tag string, adopt bool) (*WorkspaceContext, error) {
	root, err := AssertAllowedPath(rootPath, r.roots())
	if err != nil {
		return nil, fmt.Errorf("workspace root not allowed: %w", err)
	}
	if err := refuseProtected(rootPath, root); err != nil {
		return nil, fmt.Errorf("workspace root not allowed: %w", err)
	}

	// The folder must exist already: opening one never creates it, so a typo
	// fails here instead of leaving an empty folder in the root.
	if err := existingDir(root); err != nil {
		return nil, err
	}

	// Create workspace
	ws := &Workspace{
		ID:   workspaceID(root),
		Root: root,
	}

	r.mu.Lock()
	r.workspaces[ws.ID] = ws
	if adopt {
		r.latest[tag] = ws.ID
	}
	if r.rememberLocked(ws.ID, root) {
		r.saveKnownLocked()
	}
	r.mu.Unlock()

	// Load agents files
	agentsFiles := r.loadInitialAgentsFiles(root)
	availableAgentsFiles, cut := r.findAvailableAgentsFiles(root, agentsFiles)

	return &WorkspaceContext{
		Workspace:            ws,
		AgentsFiles:          agentsFiles,
		AvailableAgentsFiles: availableAgentsFiles,
		AvailableAgentsCut:   cut,
		Git:                  DescribeGitState(root),
	}, nil
}

// existingDir is nil when dir is a folder that exists, and otherwise says what
// is wrong and what to do.
func existingDir(dir string) error {
	info, err := os.Stat(dir)
	switch {
	case os.IsNotExist(err):
		return fmt.Errorf("cannot open %s: no such folder; open_workspace never creates one, so check the path (list_roots shows the roots) or create the folder first", dir)
	case err != nil:
		return fmt.Errorf("cannot open %s: %w", dir, err)
	case !info.IsDir():
		return fmt.Errorf("cannot open %s: it is a file, not a folder", dir)
	}
	return nil
}

// OpenDefaultWorkspace opens the first configured allowed root. This avoids
// sending local absolute paths through remote MCP clients that may block them.
func (r *Registry) OpenDefaultWorkspace() (*WorkspaceContext, error) {
	return r.openRoot(r.defaultRoot(), "", false)
}

// AllowedRoots reports the roots this server accepts, so a caller can discover
// the projects it may open instead of guessing paths.
func (r *Registry) AllowedRoots() []string {
	configured := r.roots()
	roots := make([]string, 0, len(configured))
	for _, root := range configured {
		if strings.TrimSpace(root) != "" {
			roots = append(roots, filepath.Clean(root))
		}
	}
	if len(roots) == 0 {
		roots = append(roots, filepath.Clean(r.defaultRoot()))
	}
	return roots
}

// DefaultRoot reports the root that OpenDefaultWorkspace would open.
func (r *Registry) DefaultRoot() string {
	return filepath.Clean(r.defaultRoot())
}

func (r *Registry) defaultRoot() string {
	if roots := r.roots(); len(roots) > 0 && strings.TrimSpace(roots[0]) != "" {
		return roots[0]
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

// An agent of a shared chat gets a workspaceId of its own for a folder: the
// folder's id with a tag for the agent, "ws_<uuid>.<tag>". The registry reads
// it as the folder's; the server reads the tag to know who is calling.

// SplitAgentTag cuts an agent's tag off a workspace id.
func SplitAgentTag(id string) (base, tag string) {
	id = strings.TrimSpace(id)
	if i := strings.LastIndexByte(id, '.'); i > 0 && i < len(id)-1 {
		return id[:i], id[i+1:]
	}
	return id, ""
}

// WithAgentTag is a workspace id an agent's tag rides on.
func WithAgentTag(id, tag string) string {
	if tag == "" {
		return id
	}
	return id + "." + tag
}

// GetWorkspace retrieves a workspace by ID. A client that reconnects often
// sends an identifier this process no longer knows about, so instead of
// failing the call, an unusable identifier falls back to the most recent
// workspace and the returned copy carries a notice about the change. An
// agent's tag on the id (SplitAgentTag) does not change the workspace.
func (r *Registry) GetWorkspace(id string) (*Workspace, error) {
	id, tag := SplitAgentTag(id)
	if strings.EqualFold(id, "default") {
		return r.defaultFor(tag, false)
	}
	if id == "" || strings.EqualFold(id, "latest") || strings.EqualFold(id, "last") {
		return r.defaultFor(tag, true)
	}

	r.mu.Lock()
	ws, ok := r.workspaces[id]
	if ok {
		r.latest[tag] = id
	}
	r.mu.Unlock()

	gone := ok && existingDir(ws.Root) != nil
	if ok && !gone && insideAny(ws.Root, r.roots()) {
		return ws, nil
	}
	r.mu.Lock()
	dropped := (ok && !gone) || r.dropped[id]
	delete(r.workspaces, id)
	r.forgetLatestLocked(id)
	r.mu.Unlock()
	// An agent's call never moves to another folder: with several agents on
	// the server, the latest folder may well be someone else's.
	agentRefusal := func(why string) error {
		return fmt.Errorf("workspaceId %s is unusable because %s; nothing was done. Call open_workspace again with your folder and your key (as)", WithAgentTag(id, tag), why)
	}
	if gone {
		why := fmt.Sprintf("its folder %s no longer exists", ws.Root)
		if tag != "" {
			return nil, agentRefusal(why)
		}
		return r.recoverWorkspace(id, why)
	}
	if dropped {
		if tag != "" {
			return nil, agentRefusal("its folder was removed from the allowed roots")
		}
		return r.recoverWorkspace(id, "its folder was removed from the allowed roots")
	}
	ws, goneRoot := r.reopenKnown(id, tag)
	if ws != nil {
		return ws, nil
	}
	if goneRoot != "" {
		why := fmt.Sprintf("its folder %s no longer exists", goneRoot)
		if tag != "" {
			return nil, agentRefusal(why)
		}
		return r.recoverWorkspace(id, why)
	}
	if ws := r.reopenConfiguredRoot(id, tag); ws != nil {
		return ws, nil
	}
	if tag != "" {
		return nil, agentRefusal("this server has no record of it")
	}
	return r.recoverWorkspace(id, "this server has no record of it")
}

// reopenKnown reopens the folder an identifier was opened on before, by this
// run or an earlier one (knownFile), while it is still allowed. When that
// folder no longer exists it gives its path instead, so the caller can say so.
func (r *Registry) reopenKnown(id, tag string) (*Workspace, string) {
	r.mu.RLock()
	root, ok := r.known[id]
	r.mu.RUnlock()
	if !ok {
		return nil, ""
	}
	if existingDir(root) != nil {
		return nil, root
	}
	wsCtx, err := r.openRoot(root, tag, true)
	if err != nil || wsCtx.Workspace.ID != id {
		return nil, ""
	}
	return wsCtx.Workspace, ""
}

// reopenConfiguredRoot reopens the configured root an identifier was derived
// from, typically one issued before a restart. It is nil when no configured
// root matches; workspaces opened on a subdirectory are not found this way.
func (r *Registry) reopenConfiguredRoot(id, tag string) *Workspace {
	for _, root := range r.AllowedRoots() {
		abs, err := AssertAllowedPath(root, r.roots())
		if err != nil || workspaceID(abs) != id {
			continue
		}
		wsCtx, err := r.openRoot(root, tag, true)
		if err != nil {
			return nil
		}
		return wsCtx.Workspace
	}
	return nil
}

// recoverWorkspace falls back to a usable workspace so a stale identifier does
// not fail the call. It never consults GetDefaultWorkspace, which would route
// back here for the same broken session.
func (r *Registry) recoverWorkspace(id, reason string) (*Workspace, error) {
	if ws := r.latestUsableWorkspace("", id); ws != nil {
		return noticeOfRecovery(ws, id, reason), nil
	}

	wsCtx, err := r.OpenDefaultWorkspace()
	if err != nil {
		return nil, fmt.Errorf(
			"workspaceId %s is unusable because %s, and no replacement workspace could be opened: %w. "+
				"Retry with workspaceId 'default' or 'latest', which always select the most recent or default workspace, "+
				"or call list_roots and then open_workspace to start a fresh one",
			id, reason, err)
	}
	recovered := noticeOfRecovery(wsCtx.Workspace, id, reason)
	recovered.Fallback = true
	return recovered, nil
}

// latestUsableWorkspace returns the caller's (tag's) most recent open
// workspace, skipping the identifier that just failed. It is nil when that
// caller has none open.
func (r *Registry) latestUsableWorkspace(tag, skipID string) *Workspace {
	r.mu.RLock()
	defer r.mu.RUnlock()

	ws := r.workspaces[r.latest[tag]]
	if ws == nil || ws.ID == skipID {
		return nil
	}
	return ws
}

// noticeOfRecovery copies a workspace and attaches the explanation, so the
// cached entry stays clean and the message is delivered exactly once.
func noticeOfRecovery(ws *Workspace, id, reason string) *Workspace {
	recovered := *ws
	recovered.Notice = fmt.Sprintf(
		"Note: workspaceId %s could not be used because %s. Reconnected to %s (workspaceId %s); paths are relative to that root. "+
			"Use that workspaceId from here on, or pass 'default' or 'latest' to always get the most recent workspace.",
		id, reason, recovered.Root, recovered.ID)
	return &recovered
}

// GetDefaultWorkspace retrieves the latest workspace of the callers without an
// agent tag, or opens the default root if they have none open yet.
func (r *Registry) GetDefaultWorkspace() (*Workspace, error) {
	return r.defaultFor("", false)
}

// defaultFor is GetDefaultWorkspace for the caller with tag: "latest" never
// reaches a folder only another caller used. asked says the caller wanted its
// latest, not the default root: an agent with none is refused (after a
// restart none has one, and the default root is a folder it never chose), and
// a caller without a key is told it got the default root.
func (r *Registry) defaultFor(tag string, asked bool) (*Workspace, error) {
	if ws := r.latestUsableWorkspace(tag, ""); ws != nil {
		return ws, nil
	}
	if asked && tag != "" {
		return nil, fmt.Errorf("workspaceId latest.%s names no workspace: you have opened none since the server started, or its folder left the roots; nothing was done. Call open_workspace with your folder and your key (as)", tag)
	}

	wsCtx, err := r.openRoot(r.defaultRoot(), tag, false)
	if err != nil {
		return nil, err
	}
	opened := *wsCtx.Workspace
	opened.Fallback = true
	if asked {
		opened.Notice = fmt.Sprintf("Note: no workspace was open yet, so 'latest' opened the default root %s (workspaceId %s); paths are relative to it. Call open_workspace for another folder.", opened.Root, opened.ID)
	}
	return &opened, nil
}

// ResolvePath resolves a relative path within a workspace to an absolute path.
func (r *Registry) ResolvePath(ws *Workspace, inputPath string) (string, error) {
	absPath, err := ResolvePath(inputPath, ws.Root, []string{ws.Root})
	if err != nil {
		return "", err
	}

	if !IsPathInsideRoot(absPath, ws.Root) {
		return "", fmt.Errorf(
			"path is outside workspace root: %s resolves to %s, which is not under %s. "+
				"Paths are relative to the workspace root; to reach another folder, open a workspace on it",
			inputPath, absPath, ws.Root)
	}

	return absPath, nil
}

// ResolveWorkingDirectory resolves a working directory for shell commands.
func (r *Registry) ResolveWorkingDirectory(ws *Workspace, workingDir string) (string, error) {
	if workingDir == "" {
		return ws.Root, nil
	}

	absPath, err := r.ResolvePath(ws, workingDir)
	if err != nil {
		return "", fmt.Errorf("resolve working directory %q: %w", workingDir, err)
	}
	return absPath, nil
}

// maxAgentsFileBytes caps what one instruction file puts into the
// open_workspace reply; the rest stays on disk for read.
const maxAgentsFileBytes = 64 << 10

// maxAgentsWalkFiles bounds the files the search for nested instruction files
// looks at, so opening a workspace on a huge tree (a home folder, a monorepo
// with vendored code) answers at once. A variable for tests.
var maxAgentsWalkFiles = 20000

// maxAgentsListed bounds the nested instruction files listed.
const maxAgentsListed = 50

// loadInitialAgentsFiles loads the AGENTS.md/CLAUDE.md files at the workspace root.
//
// Each spelling is tried in turn, but a filesystem that ignores case answers
// to all of them, so every resolved path is loaded at most once. Without that
// guard one file on disk was read up to four times and reported as several
// separate instruction files.
//
// A file is read only as the file tools would read it: it must stay inside the
// root and outside the server's own files after its links are resolved, be a
// regular file (a FIFO would block the call for good), and only its first
// maxAgentsFileBytes are sent. Anything left out is said in Note.
func (r *Registry) loadInitialAgentsFiles(root string) []AgentsFile {
	contextNames := []string{"AGENTS.md", "AGENTS.MD", "CLAUDE.md", "CLAUDE.MD"}

	var files []AgentsFile
	seen := make(map[string]bool)

	load := func(dir, name string) {
		path := filepath.Join(dir, name)
		key := pathKey(path)
		if seen[key] {
			return
		}
		seen[key] = true

		info, err := os.Lstat(path)
		if err != nil {
			return
		}
		if _, err := ResolvePath(name, dir, []string{dir}); err != nil {
			files = append(files, AgentsFile{Path: path, Note: "not read: it is a link that leads outside the workspace root, or to the server's own files"})
			return
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if info, err = os.Stat(path); err != nil {
				return
			}
		}
		if !info.Mode().IsRegular() {
			files = append(files, AgentsFile{Path: path, Note: "not read: it is not a regular file"})
			return
		}
		content, note, err := readAgentsFile(path, info.Size())
		if err != nil {
			files = append(files, AgentsFile{Path: path, Note: "not read: " + err.Error()})
			return
		}
		files = append(files, AgentsFile{Path: path, Content: content, Note: note})
	}

	for _, name := range contextNames {
		load(root, name)
	}

	return files
}

// readAgentsFile reads at most maxAgentsFileBytes of path, cut after the last
// whole line when it is longer, with a note saying how much was left.
func readAgentsFile(path string, size int64) (string, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxAgentsFileBytes+1))
	if err != nil {
		return "", "", err
	}
	if len(data) <= maxAgentsFileBytes {
		return string(data), "", nil
	}
	data = data[:maxAgentsFileBytes]
	if i := bytes.LastIndexByte(data, '\n'); i > 0 {
		data = data[:i+1]
	}
	note := fmt.Sprintf("cut at %d of %d bytes; read the rest with read, offset %d", len(data), size, bytes.Count(data, []byte("\n"))+1)
	return string(data), note, nil
}

// errAgentsWalkDone stops the search for nested instruction files.
var errAgentsWalkDone = errors.New("enough")

// findAvailableAgentsFiles discovers the AGENTS.md/CLAUDE.md files in the
// workspace. The walk is bounded (maxAgentsWalkFiles looked at, maxAgentsListed
// listed); when it stops early the second result says so.
func (r *Registry) findAvailableAgentsFiles(root string, loaded []AgentsFile) ([]AgentsFileEntry, string) {
	seen := make(map[string]bool)
	for _, f := range loaded {
		seen[pathKey(f.Path)] = true
	}

	var discovered []AgentsFileEntry
	cut := ""
	looked := 0
	_ = WalkWorkspace(root, func(path string, info os.FileInfo) error {
		if looked++; looked > maxAgentsWalkFiles {
			cut = fmt.Sprintf("the search stopped after %d files", maxAgentsWalkFiles)
			return errAgentsWalkDone
		}
		if !isAgentsFileName(info.Name()) {
			return nil
		}

		key := pathKey(path)
		if seen[key] {
			return nil
		}
		seen[key] = true

		if len(discovered) == maxAgentsListed {
			cut = fmt.Sprintf("only the first %d are listed", maxAgentsListed)
			return errAgentsWalkDone
		}
		discovered = append(discovered, AgentsFileEntry{Path: path})
		return nil
	})

	return discovered, cut
}

// isAgentsFileName reports whether a file is an instruction file. The compare
// ignores case so that AGENTS.MD and agents.md are recognised too; the old
// table compared an uppercased name against lowercase keys, so it matched
// neither.
func isAgentsFileName(name string) bool {
	for _, contextName := range []string{"AGENTS.md", "CLAUDE.md"} {
		if strings.EqualFold(name, contextName) {
			return true
		}
	}
	return false
}

// FormatPath formats a path relative to the workspace root.
func FormatPath(path string, workspaceRoot string) string {
	rel, err := filepath.Rel(workspaceRoot, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(path)
	}
	return filepath.ToSlash(rel)
}
