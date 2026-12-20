package tools

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"mcp_coder/internal/logger"
)

// The background jobs' ledger (TODO #351). A job's id lives in memory, so a
// server that ends without its shutdown (a crash, kill -9) leaves the job
// running where nobody can see or stop it: builds and test runs that hold
// memory for hours. The ledger notes each running job's process group, and
// when its leader started, in the state folder; the next start stops the
// groups still there (SweepLeftJobs) before it serves.

// ledgerEntry is one running job, as the ledger keeps it.
type ledgerEntry struct {
	// Group is the job's process group: the shell's pid.
	Group int `json:"group"`
	// Start is when the group's leader started, as the system counts it
	// (empty where it cannot be read): a pid reused since is told apart.
	Start   string    `json:"start,omitempty"`
	Command string    `json:"command"`
	Started time.Time `json:"started"`
}

// ledgerFile is the ledger as written: the server whose jobs they are, so
// a second server started beside it never takes them for a crashed run's.
type ledgerFile struct {
	Server ledgerServer  `json:"server"`
	Jobs   []ledgerEntry `json:"jobs"`
}

// ledgerServer names a server process as a pid and when it started.
type ledgerServer struct {
	PID   int    `json:"pid"`
	Start string `json:"start,omitempty"`
}

var ledger struct {
	mu      sync.Mutex
	path    string
	entries map[string]ledgerEntry
}

// SetJobLedger names the file the running jobs are noted in; empty keeps no
// ledger. Call it after SweepLeftJobs: it starts the file afresh.
func SetJobLedger(path string) {
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	ledger.path = path
	ledger.entries = map[string]ledgerEntry{}
	if path != "" {
		writeLedgerLocked()
	}
}

// noteJob adds a job that just started to the ledger.
func noteJob(j *job) {
	group := processGroup(j.cmd)
	if group <= 0 {
		return
	}
	entry := ledgerEntry{Group: group, Command: clipCommand(j.command), Started: j.startedAt}
	entry.Start, _ = processStart(group)
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	if ledger.path == "" {
		return
	}
	ledger.entries[j.id] = entry
	writeLedgerLocked()
}

// forgetJob drops a job that ended from the ledger.
func forgetJob(j *job) {
	ledger.mu.Lock()
	defer ledger.mu.Unlock()
	if _, ok := ledger.entries[j.id]; !ok || ledger.path == "" {
		return
	}
	delete(ledger.entries, j.id)
	writeLedgerLocked()
}

// writeLedgerLocked writes the ledger whole, beside and renamed over: a
// crash mid-write leaves the last whole one.
func writeLedgerLocked() {
	list := make([]ledgerEntry, 0, len(ledger.entries))
	for _, e := range ledger.entries {
		list = append(list, e)
	}
	slices.SortFunc(list, func(a, b ledgerEntry) int { return a.Started.Compare(b.Started) })
	self := ledgerServer{PID: os.Getpid()}
	self.Start, _ = processStart(self.PID)
	data, err := json.MarshalIndent(ledgerFile{Server: self, Jobs: list}, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(ledger.path), 0o755)
	}
	if err == nil {
		tmp := ledger.path + ".tmp"
		if err = os.WriteFile(tmp, data, 0o644); err == nil {
			err = os.Rename(tmp, ledger.path)
		}
	}
	if err != nil {
		logger.Default().Warn().Err(err).Str("file", ledger.path).Msg("the background jobs' ledger was not written: a crash now would leave them running unseen")
	}
}

// SweepLeftJobs stops the background jobs the ledger at path says a server
// that ended without its shutdown left running, and removes the ledger. It
// answers the commands of the jobs it stopped. A group whose leader runs
// with another start time is another program's now (its pid was reused)
// and is left alone, as is one that is gone.
//
// A ledger whose server still runs is that server's (another mcp-coder on
// the same state folder): nothing is stopped, the file stays, and owner is
// that server's pid, for the caller to keep no ledger of its own.
func SweepLeftJobs(path string) (stopped []string, owner int) {
	data, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			logger.Default().Warn().Err(err).Str("file", path).Msg("the background jobs' ledger could not be read")
		}
		return nil, 0
	}
	var file ledgerFile
	if err := json.Unmarshal(data, &file); err != nil {
		logger.Default().Warn().Err(err).Str("file", path).Msg("the background jobs' ledger is damaged; nothing was stopped")
	}
	if serverRuns(file.Server) {
		return nil, file.Server.PID
	}
	stopped = []string{}
	for _, e := range file.Jobs {
		if stopGroupLeft(e) {
			stopped = append(stopped, e.Command)
		}
	}
	_ = os.Remove(path)
	return stopped, 0
}

// serverRuns reports whether the server a ledger names still runs: its pid
// alive and, where it can be read, started when noted. This process is not
// another server.
func serverRuns(s ledgerServer) bool {
	if s.PID <= 0 || s.PID == os.Getpid() {
		return false
	}
	start, ok := processStart(s.PID)
	if ok {
		return s.Start == "" || start == s.Start
	}
	return processAlive(s.PID)
}
