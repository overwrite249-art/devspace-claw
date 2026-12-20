package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// This file is the part of the server that assumes more than one agent is
// talking to it at the same time over the same endpoint.
//
// Two things are needed for that to be safe. First, the server has to know who
// is calling, so job listings, hints and diagnostics can be attributed rather
// than pooled. Second, concurrent mutations of the same path have to be
// serialized, because a read-modify-write from two agents that interleave will
// silently drop one agent's work.

// agentIdentity is who the server believes is calling.
type agentIdentity struct {
	ID    string
	Label string
}

type agentContextKey struct{}

// WithAgent attaches a caller identity to the context. The server derives it
// from the MCP session id or an explicit client header, so an agent does not
// have to pass anything for attribution to work.
func WithAgent(ctx context.Context, id, label string) context.Context {
	id = strings.TrimSpace(id)
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, agentContextKey{}, agentIdentity{ID: id, Label: strings.TrimSpace(label)})
}

func agentFrom(ctx context.Context) agentIdentity {
	if ctx == nil {
		return agentIdentity{}
	}
	if identity, ok := ctx.Value(agentContextKey{}).(agentIdentity); ok {
		return identity
	}
	return agentIdentity{}
}

// ClientPrefix starts the id of a caller that has not joined the chat (its
// clientInfo name follows), so no client is taken for an agent of that name.
const ClientPrefix = "client:"

// CallerName is what error messages and job listings show.
func CallerName(ctx context.Context) string {
	identity := agentFrom(ctx)
	identity.ID = strings.TrimPrefix(identity.ID, ClientPrefix)
	switch {
	case identity.Label != "" && (identity.ID == "" || shortAgentID(identity.ID) == shortAgentID(identity.Label)):
		// A name that is its own id (a client's name, a chat agent's) once.
		return identity.Label
	case identity.Label != "":
		return fmt.Sprintf("%s (%s)", identity.Label, shortAgentID(identity.ID))
	case identity.ID != "":
		return shortAgentID(identity.ID)
	default:
		return "an unidentified caller"
	}
}

// shortAgentID keeps identifiers readable. Session ids are long and only their
// prefix is needed to tell two agents apart in a report.
func shortAgentID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:12]
}

// --- path locks ---

// defaultLockWait is how long a mutation waits for a path another caller is
// already writing. It is short on purpose: waiting briefly absorbs the common
// case of two agents touching one file moments apart, while a longer wait would
// just burn the caller's request budget.
const defaultLockWait = 15 * time.Second

// heldLock is one path being changed, with its owner, so a caller that cannot
// get in can be told who is holding the path instead of just being refused.
type heldLock struct {
	path   string // as the holder named it, for messages
	holder string
	since  time.Time
}

// A lock covers its path and everything under it: a folder's remove or move
// and a write inside that folder exclude each other, whichever came first.
// Held locks are few, so a conflict is a scan of them; released is closed and
// replaced on every release to wake the callers waiting.
var (
	gateMu   sync.Mutex
	held     = map[string]heldLock{}
	released = make(chan struct{})
)

// lockKey normalizes a path the way the host filesystem compares names, so two
// spellings of the same file cannot both be locked at once. Symlinked parent
// folders are resolved, so a path reached through a link meets the same lock.
func lockKey(absPath string) string {
	clean := entryPhysical(absPath)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(clean)
	}
	return clean
}

// nested reports whether one key is the other or lies under it.
func nested(a, b string) bool {
	within := func(path, dir string) bool {
		if path == dir {
			return true
		}
		if !strings.HasSuffix(dir, string(filepath.Separator)) {
			dir += string(filepath.Separator)
		}
		return strings.HasPrefix(path, dir)
	}
	return within(a, b) || within(b, a)
}

// lockPath serializes mutations of one path and everything under it. The
// returned function must be called to release it; callers defer it
// immediately.
func lockPath(ctx context.Context, absPath, holder string, wait time.Duration) (func(), error) {
	return lockPaths(ctx, holder, wait, absPath)
}

// lockPaths takes several paths at once, all or none, which is what keeps a
// two path operation such as move from deadlocking against its mirror image,
// or against itself when its two ends nest.
func lockPaths(ctx context.Context, holder string, wait time.Duration, absPaths ...string) (func(), error) {
	if wait <= 0 {
		wait = defaultLockWait
	}
	keys := make(map[string]string, len(absPaths))
	for _, path := range absPaths {
		if path != "" {
			keys[lockKey(path)] = path
		}
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		gateMu.Lock()
		blocker, blocked := conflictLocked(keys)
		if !blocked {
			now := time.Now()
			for key, path := range keys {
				held[key] = heldLock{path: path, holder: holder, since: now}
			}
			gateMu.Unlock()
			var once sync.Once
			return func() { once.Do(func() { unlock(keys) }) }, nil
		}
		wake := released
		gateMu.Unlock()

		select {
		case <-wake:
		case <-timer.C:
			return nil, busyPathError(blocker.path, blocker.holder, blocker.since, wait)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// conflictLocked returns a held lock that overlaps any of keys. The caller
// must hold gateMu.
func conflictLocked(keys map[string]string) (heldLock, bool) {
	for heldKey, lock := range held {
		for key := range keys {
			if nested(key, heldKey) {
				return lock, true
			}
		}
	}
	return heldLock{}, false
}

// unlock releases keys and wakes every waiter to look again.
func unlock(keys map[string]string) {
	gateMu.Lock()
	for key := range keys {
		delete(held, key)
	}
	close(released)
	released = make(chan struct{})
	gateMu.Unlock()
}

// busyPathError explains a contended path in terms the caller can act on.
func busyPathError(absPath, holder string, since time.Time, wait time.Duration) error {
	who := holder
	if who == "" {
		who = "another caller"
	}
	heldFor := ""
	if !since.IsZero() {
		heldFor = fmt.Sprintf(" for %s", time.Since(since).Round(time.Second))
	}
	return withRetryGuidance(fmt.Errorf(
		"%s is being written by %s%s; this call waited %s and stopped rather than interleaving two writes to the same file",
		filepath.Base(absPath), who, heldFor, wait.Round(time.Second)))
}

// LockedPaths reports the paths currently held, for status output.
func LockedPaths() []string {
	gateMu.Lock()
	defer gateMu.Unlock()

	out := make([]string, 0, len(held))
	for key, lock := range held {
		out = append(out, fmt.Sprintf("%s held by %s for %s", key, lock.holder, time.Since(lock.since).Round(time.Second)))
	}
	sort.Strings(out)
	return out
}
