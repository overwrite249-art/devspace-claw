package server

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcp_coder/internal/chat"
)

// Free agents (Mike #8584, TODO #422): a joined agent with no open item of
// its own (pending or in work) and no run of its own (a job, a queued slot),
// or one that said so (chat {free: true}), is free. Only its own acts clear
// its word: an item of its own it marks in work, a run it starts; another's
// note on its item does not (Iris on TODO #422). The page shows it, and the lead's reply is
// told once when one becomes free, so no one idles unnoticed.

// freeSeen is how recently an agent must have called to count: one gone
// for longer (its session ended) is not free, it is away.
const freeSeen = 15 * time.Minute

// freeAgent is one free agent.
type freeAgent struct {
	Agent string    `json:"agent"`
	Since time.Time `json:"since"`
	// Said is an agent that said it is free, while an item or a run of its
	// own older than that still stands.
	Said bool `json:"said,omitempty"`
}

// setFree records (on) or clears an agent's own word that it is free; its
// next item in work or run clears it too.
func (h *chatHub) setFree(agent string, on bool, now time.Time) {
	k := strings.ToLower(agent)
	h.pres.mu.Lock()
	defer h.pres.mu.Unlock()
	if h.pres.said == nil {
		h.pres.said = map[string]time.Time{}
	}
	if on {
		h.pres.said[k] = now
	} else {
		delete(h.pres.said, k)
	}
}

// free lists the free agents, the longest free first. The lead is not
// listed: it hands out the items.
func (h *chatHub) free(now time.Time) []freeAgent {
	// busy are the agents with an open item or a run; ranAt the start of
	// their newest run, which clears an older word of theirs.
	busy, ranAt := map[string]bool{}, map[string]time.Time{}
	ran := func(agent string, at time.Time) {
		k := strings.ToLower(strings.TrimSpace(agent))
		busy[k] = true
		if at.After(ranAt[k]) {
			ranAt[k] = at
		}
	}
	for _, it := range h.store.Todos() {
		if it.Owner != "" && it.Status != chat.StatusDone {
			busy[strings.ToLower(strings.TrimSpace(it.Owner))] = true
		}
	}
	for _, j := range runningJobsNow() {
		ran(j.Owner, j.StartedAt)
	}
	for _, t := range queuedSlotsNow() {
		ran(t.Agent, t.Asked)
	}
	lead := h.store.Lead()
	h.pres.mu.Lock()
	defer h.pres.mu.Unlock()
	if h.pres.freeSince == nil {
		h.pres.freeSince = map[string]time.Time{}
	}
	var out []freeAgent
	present := map[string]bool{}
	for _, a := range h.store.Agents() {
		k := strings.ToLower(a.Name)
		if strings.EqualFold(a.Name, lead) || a.Seen.IsZero() || now.Sub(a.Seen) > freeSeen {
			continue
		}
		isBusy := busy[k]
		saidAt, said := h.pres.said[k]
		if said && ranAt[k].After(saidAt) {
			delete(h.pres.said, k) // a run of its own since took it up
			said = false
		}
		if isBusy && !said {
			continue
		}
		present[k] = true
		since := h.pres.freeSince[k]
		if since.IsZero() {
			since = now
			if said {
				since = saidAt
			}
			h.pres.freeSince[k] = since
		}
		out = append(out, freeAgent{Agent: a.Name, Since: since, Said: said && isBusy})
	}
	for k := range h.pres.freeSince {
		if !present[k] {
			delete(h.pres.freeSince, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	return out
}

// freeLine is the lead's line: "Free: Orpheus (12m), Eos (said so): give
// them an item." Empty with none.
func freeLine(fs []freeAgent, now time.Time) string {
	if len(fs) == 0 {
		return ""
	}
	parts := make([]string, 0, len(fs))
	for _, f := range fs {
		how := chatAge(now.Sub(f.Since))
		if f.Said {
			how = "said so " + how + " ago"
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", f.Agent, how))
	}
	return "Free: " + strings.Join(parts, ", ") + ": no open item and no run of their own; give them an item."
}

// tellFree puts the free line on a reply of to's (the lead's or the
// helper's) when an agent became free since to was last told: each is told
// once each time it becomes free. to is not listed to itself.
func (h *chatHub) tellFree(result *mcp.CallToolResult, to string, now time.Time) {
	var fs []freeAgent
	for _, f := range h.free(now) {
		if !strings.EqualFold(f.Agent, to) {
			fs = append(fs, f)
		}
	}
	if h.newlyFree(strings.ToLower(to), fs) {
		result.Content = append([]mcp.Content{&mcp.TextContent{Text: freeLine(fs, now)}}, result.Content...)
	}
}

// newlyFree reports whether fs holds an agent to was not told of yet, and
// remembers fs as told to it.
func (h *chatHub) newlyFree(to string, fs []freeAgent) bool {
	h.pres.mu.Lock()
	defer h.pres.mu.Unlock()
	if h.pres.freeTold == nil {
		h.pres.freeTold = map[string]map[string]bool{}
	}
	now := map[string]bool{}
	tell := false
	for _, f := range fs {
		k := strings.ToLower(f.Agent)
		now[k] = true
		if !h.pres.freeTold[to][k] {
			tell = true
		}
	}
	h.pres.freeTold[to] = now
	return tell
}
