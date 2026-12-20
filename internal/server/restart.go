package server

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// restartNews is what an agent hears around a server restart (TODO #1221,
// Mike #40723). Keys and workspaceIds outlive a restart (the chat log keeps
// the agents, workspace ids come from their folders), so nobody rejoins; what
// an agent misses is that it happened: a chat wait cut by the shutdown read
// "No message in 60s", and its background jobs and slots were gone without a
// word. Now a call answered while the server stops says so, and each agent's
// first call after the restart says when it was and what did not survive.
type restartNews struct {
	started  time.Time
	stopping atomic.Bool
	mu       sync.Mutex
	told     map[string]bool
}

// stoppingLine answers a call still running when the server stops.
const stoppingLine = "The server is stopping for a restart: wait a minute, then call again with the same key (as) and workspaceIds; there is nothing to rejoin. Background jobs and build slots end with it: queue them again afterwards."

// badKeyText is the answer to a key nobody has. A restart is not why: keys
// are kept in the chat log.
const badKeyText = "that key (as) belongs to no agent (a restart keeps keys: it is mistyped, or its agent was taken out on the chat page): join again with chat {join: \"<your name>\", key: \"<your key>\"}, or chat {join: \"any\"} for a new name"

// restartLine is what name hears on its first call after a restart, once;
// empty for an agent that joined since (it was not here before) and for
// every later call.
func (h *chatHub) restartLine(name string) string {
	if name == "" {
		return ""
	}
	r := &h.restart
	key := strings.ToLower(name)
	r.mu.Lock()
	told := r.told[key]
	r.told[key] = true
	r.mu.Unlock()
	if told {
		return ""
	}
	// The store's lock is taken outside restart.mu (Iris n2 on 365a9ff).
	for _, a := range h.store.Agents() {
		if strings.EqualFold(a.Name, name) && a.Joined.Before(r.started) {
			return fmt.Sprintf("The server restarted at %s: your key (as) and workspaceIds work as before, nothing to rejoin. Background jobs, build slots and their queue from before it are gone: start or queue them again.", r.started.Local().Format("15:04"))
		}
	}
	return ""
}
