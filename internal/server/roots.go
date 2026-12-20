package server

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	"mcp_coder/internal/config"
	"mcp_coder/internal/slots"
	"mcp_coder/internal/workspace"
)

// The allowed roots, and the shape of results, change while the server runs.
// The chat page and the
// server terminal (this machine only) add and remove them, and so does an edit
// of config.json, by hand or through mcp-coder config set roots or
// mcp-coder roots; the server notices the file changed and takes the new list.
// The agent has no say: a root is what the agent may touch, so only the user
// widens it.

// configWatchEvery is how often the config file is looked at.
var configWatchEvery = 2 * time.Second

// changeRoots adds a root or takes one away, for the running server and in the
// config file, so a restart keeps the change. It returns the roots as kept.
func (s *Server) changeRoots(add, remove string) ([]string, error) {
	current := s.registry.Roots()
	if strings.TrimSpace(add) == "" && strings.TrimSpace(remove) == "" {
		return current, nil
	}
	next, found := withRootChange(current, add, remove)
	if !found {
		return current, errors.New("not an allowed root: " + strings.TrimSpace(remove))
	}
	kept, err := s.registry.SetRoots(next)
	if err != nil {
		return current, err
	}
	log.Info().Strs("roots", kept).Msg("roots_changed")
	if s.cfg.ConfigDir == "" {
		return kept, nil
	}
	save := kept
	if os.Getenv("MCP_CODER_ALLOWED_ROOTS") != "" {
		// This run's roots came from the environment, and saved they would
		// outlive the variable: the file gets the same change to its own list.
		var ok bool
		if save, ok = s.storedRootsWith(add, remove); !ok {
			return kept, nil
		}
	}
	if err := config.SaveRoots(s.cfg.ConfigDir, save); err != nil {
		return kept, errors.New("the roots changed, but saving them failed, so a restart will lose the change: " + err.Error())
	}
	return kept, nil
}

// storedRootsWith is the config file's own roots with one root added or taken
// away, for a server whose roots MCP_CODER_ALLOWED_ROOTS set. ok is false when
// the file is to stay as it is: it cannot be read, the root taken away is not
// in it, or it would be left with no usable root.
func (s *Server) storedRootsWith(add, remove string) ([]string, bool) {
	c := console()
	stored, err := config.StoredRoots(s.cfg.ConfigDir)
	if err != nil {
		c.Warn("the roots changed for this run; config.json cannot be read, so it stays as it is: %v", err)
		return nil, false
	}
	next, found := withRootChange(stored, add, remove)
	if !found {
		c.Note("MCP_CODER_ALLOWED_ROOTS set that root, so the change holds for this run and config.json stays as it is")
		return nil, false
	}
	clean, err := workspace.CleanRoots(next, stored)
	if err != nil {
		c.Warn("the roots changed for this run; config.json stays as it is: %v", err)
		return nil, false
	}
	c.Note("MCP_CODER_ALLOWED_ROOTS sets this run's roots: config.json got the change to its own list, and a start with the variable takes the variable's list again")
	return clean, true
}

// withRootChange is roots with add appended or remove taken out; found is
// false when remove was not among them.
func withRootChange(roots []string, add, remove string) (next []string, found bool) {
	if add = strings.TrimSpace(add); add != "" {
		return append(append([]string{}, roots...), add), true
	}
	want := rootKey(remove)
	for _, root := range roots {
		if rootKey(root) == want {
			found = true
			continue
		}
		next = append(next, root)
	}
	return next, found
}

// rootKey makes two spellings of a root comparable.
func rootKey(root string) string {
	root = strings.TrimSpace(root)
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	key := filepath.ToSlash(filepath.Clean(root))
	if os.PathSeparator == '\\' {
		key = strings.ToLower(key)
	}
	return key
}

// describeRootsNow is the roots for the chat page and the terminal.
func (s *Server) describeRootsNow() []workspace.RootInfo {
	return workspace.DescribeRoots(s.registry.AllowedRoots(), s.registry.DefaultRoot())
}

// watchConfig takes up a new list of roots when the config file changes,
// until stop closes.
//
// The file's state to compare against is read before it returns, not in the
// goroutine: read there, an edit made between the call and the goroutine's
// first run became the baseline and was never taken up.
func (s *Server) watchConfig(stop <-chan struct{}) {
	if s.cfg.ConfigDir == "" {
		return
	}
	path := config.FilePath(s.cfg.ConfigDir)
	last := fileStamp(path)
	go s.followConfig(stop, path, last)
}

// followConfig reloads the roots and results whenever the file at path no
// longer matches last, until stop closes.
func (s *Server) followConfig(stop <-chan struct{}, path, last string) {
	ticker := time.NewTicker(configWatchEvery)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		s.watchSecrets()
		stamp := fileStamp(path)
		if stamp == last {
			continue
		}
		last = stamp
		s.reloadRoots()
		s.reloadResults()
	}
}

// largestShare is slots.largestShare's share, within [0, 1]: unset is 1.
func largestShare(v *float64) float64 {
	if v == nil || math.IsNaN(*v) {
		return 1
	}
	return min(max(*v, 0), 1)
}

// buildLanes is slots.buildLanes's count, 1 or 2: unset is 2.
func buildLanes(n int) int {
	if n <= 0 {
		return 2
	}
	return min(n, 2)
}

// growthMode names a slots.growth value: optimistic unless cautious.
func growthMode(mode string) string {
	if mode == slots.GrowthCautious {
		return slots.GrowthCautious
	}
	return slots.GrowthOptimistic
}

// reloadResults takes up a result shape changed in the config file.
func (s *Server) reloadResults() {
	if os.Getenv("MCP_CODER_RESULTS") != "" {
		return // the environment wins, as it did at the start
	}
	stored, err := config.LoadStored(s.cfg.ConfigDir)
	if err != nil {
		log.Warn().Err(err).Msg("results_reload_failed")
		return // reloadRoots tells the terminal; the running shape stays
	}
	mode := config.NormalizeResultMode(stored.Results)
	if mode == s.resultMode(nil) {
		return
	}
	s.results.Store(mode)
	log.Info().Str("results", string(mode)).Msg("results_reloaded")
	console().OK("results shape reloaded from the config file: %s", mode)
}

// reloadRoots reads the roots from the config file and applies them when
// they differ from the running ones.
func (s *Server) reloadRoots() {
	if os.Getenv("MCP_CODER_ALLOWED_ROOTS") != "" {
		return // the environment wins, as it did at the start
	}
	roots, err := config.StoredRoots(s.cfg.ConfigDir)
	if err != nil {
		log.Warn().Err(err).Msg("roots_reload_failed")
		console().Warn("the config file changed but cannot be used, so the running settings stay: %v", err)
		return
	}
	if len(roots) == 0 || sameRoots(roots, s.registry.Roots()) {
		return
	}
	kept, err := s.registry.SetRoots(roots)
	if err != nil {
		log.Warn().Err(err).Msg("roots_reload_refused")
		console().Warn("the config file lists roots that cannot be used, so the running roots stay: %v", err)
		return
	}
	log.Info().Strs("roots", kept).Msg("roots_reloaded")
	console().OK("allowed roots reloaded from the config file: %s", strings.Join(kept, ", "))
}

func sameRoots(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if rootKey(a[i]) != rootKey(b[i]) {
			return false
		}
	}
	return true
}

// fileStamp changes whenever the file is written.
func fileStamp(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return info.ModTime().UTC().Format(time.RFC3339Nano) + "/" + strconv.FormatInt(info.Size(), 10)
}
