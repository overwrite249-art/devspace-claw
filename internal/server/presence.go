package server

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcp_coder/internal/tools"
)

// Presence (Zeus #3762, TODO #151): who waits on a long run of theirs, and
// since when, so the lead hands out side work at once. It is told on the
// lead's replies and shown on the chat page.

const (
	// waitingAfter is how long a run goes before its agent counts as
	// waiting on it.
	waitingAfter = 2 * time.Minute
	// presenceEvery is how often the lead's replies repeat the same line.
	presenceEvery = 2 * time.Minute
)

// The runs looked at; tests put their own in.
var (
	runningJobsNow = tools.RunningJobs
	queuedSlotsNow = tools.QueuedSlots
)

// waitingAgent is one agent waiting on one of its runs.
type waitingAgent struct {
	Agent string    `json:"agent"`
	On    string    `json:"on"` // job_161, slot_12
	Since time.Time `json:"since"`
	// Queued is a slot still waiting for its grant.
	Queued bool `json:"queued,omitempty"`
	// Doing is what the agent does meanwhile: "in a wait" or "idle".
	Doing      string    `json:"doing"`
	DoingSince time.Time `json:"doingSince,omitzero"`
}

// presence remembers what the lead was last told.
type presence struct {
	mu   sync.Mutex
	told string
	at   time.Time
	// said are the agents that said they are free, and when; freeSince
	// when each free agent became free; freeTold the free agents the lead
	// and the helper were told of (free.go, TODO #422).
	said, freeSince map[string]time.Time
	freeTold        map[string]map[string]bool
}

// waiting lists the joined agents with a run (a job, a queued slot) of
// waitingAfter or more that sit in a wait call or make none; one busy with
// another call is working, not waiting.
func (h *chatHub) waiting(now time.Time) []waitingAgent {
	seen := map[string]time.Time{}
	lead := h.store.Lead()
	for _, a := range h.store.Agents() {
		if !strings.EqualFold(a.Name, lead) { // the line is the lead's, for the others
			seen[a.Name] = a.Seen
		}
	}
	calls := h.act.inflightByAgent()
	var out []waitingAgent
	add := func(agent, on string, since time.Time, queued bool) {
		last, joined := seen[agent]
		if !joined || since.IsZero() || now.Sub(since) < waitingAfter {
			return
		}
		w := waitingAgent{Agent: agent, On: on, Since: since, Queued: queued}
		for _, c := range calls[agent] {
			if !isWaitCall(c) {
				return // working on something else
			}
			w.Doing, w.DoingSince = "in a wait", c.Started
		}
		if w.Doing == "" {
			w.Doing, w.DoingSince = "idle", last
		}
		out = append(out, w)
	}
	for _, j := range runningJobsNow() {
		add(j.Owner, j.JobID, j.StartedAt, false)
	}
	for _, t := range queuedSlotsNow() {
		add(t.Agent, fmt.Sprintf("slot_%d", t.ID), t.Asked, true)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	return out
}

// isWaitCall is a call that only waits: chat wait (with a say too: "asked
// you and is waiting"), job_status with wait.
func isWaitCall(c activityCall) bool {
	return (c.Tool == "chat" || c.Tool == "job_status") && (strings.HasPrefix(c.Summary, "waiting") || strings.Contains(c.Summary, "is waiting"))
}

// presenceLine is the lead's line: "Waiting: Athena on job_161 (9m, in a
// wait), Eos on slot_12 (queued 4m, idle 3m): give them side items."
func presenceLine(ws []waitingAgent, now time.Time) string {
	if len(ws) == 0 {
		return ""
	}
	parts := make([]string, 0, len(ws))
	for _, w := range ws {
		run := chatAge(now.Sub(w.Since))
		if w.Queued {
			run = "queued " + run
		}
		doing := w.Doing
		if !w.DoingSince.IsZero() {
			doing += " " + chatAge(now.Sub(w.DoingSince))
		}
		parts = append(parts, fmt.Sprintf("%s on %s (%s, %s)", w.Agent, w.On, run, doing))
	}
	return "Waiting: " + strings.Join(parts, ", ") + ": give them side items (todo {\"side\":true})."
}

// tellLead puts the waiting line on a reply of the lead's: when who waits
// changed, else every presenceEvery.
func (h *chatHub) tellLead(result *mcp.CallToolResult, now time.Time) {
	ws := h.waiting(now)
	var key []string
	for _, w := range ws {
		key = append(key, w.Agent+" "+w.On)
	}
	told := strings.Join(key, ",")
	h.pres.mu.Lock()
	tell := told != "" && (told != h.pres.told || now.Sub(h.pres.at) >= presenceEvery)
	if tell || told == "" {
		h.pres.told, h.pres.at = told, now
	}
	h.pres.mu.Unlock()
	if tell {
		result.Content = append([]mcp.Content{&mcp.TextContent{Text: presenceLine(ws, now)}}, result.Content...)
	}
	h.tellFree(result, h.store.Lead(), now)
}
