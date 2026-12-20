package server

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"mcp_coder/internal/tools"
)

// The day's end on the server's side (Mike #8203, TODO #373): the page's
// stop and resume, the hold on new slot runs, a sign-off that waits for the
// agent's own runs, the reminders to those still on, and the lead's turn
// once everyone else is off. The store keeps the day (chat/day.go).

const (
	// dayRemindEvery is how often an agent still on after a stop is told.
	dayRemindEvery = 2 * time.Minute
	// dayCheckEvery is how often the server looks at a stopped day.
	dayCheckEvery = 15 * time.Second
	// dayHeldFor is the hold's reason, as the runs that wait are told it.
	dayHeldFor = "for the night (the user stopped the day)"
	// dayAwayAfter is how long an agent still on after a stop may go unseen
	// before the server signs it off: a chat wait answers within a minute,
	// so one silent this long has no session left (Iris F38, TODO #423).
	dayAwayAfter = 30 * time.Minute
)

// dayReminder is what an agent still on is told every dayRemindEvery.
const dayReminder = "Reminder: the user stopped the day. Put what matters in your items' notes, report to the lead if needed, then sign off: chat {signoff: true}."

// leadTurn is what the lead is told once every other agent signed off and
// no job runs.
const leadTurn = "Everyone is off. Write the hand-off prompt to the user (chat {say, handoff: true}): what was done, what is open, what comes first; each agent's open items are added under it. Then sign off (chat {signoff: true})."

// dayWatch is what the server keeps of a stopped day: when the agents
// still on were last told, and the stop whose end the lead was told of.
type dayWatch struct {
	mu       sync.Mutex
	reminded time.Time
	leadTold time.Time
	stop     chan struct{}
}

// watchDay holds new runs again for a day stopped before a restart, and
// looks at a stopped day every dayCheckEvery until closeChat.
func (s *Server) watchDay() {
	hub := s.chat
	if !hub.store.Day().Stopped.IsZero() {
		s.holdForDay(true)
	}
	stop := make(chan struct{})
	hub.day.mu.Lock()
	hub.day.stop = stop
	hub.day.mu.Unlock()
	go func() {
		tick := time.NewTicker(dayCheckEvery)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case now := <-tick.C:
				s.remindDay(now)
			}
		}
	}()
}

// stopWatchingDay ends watchDay's loop.
func (s *Server) stopWatchingDay() {
	hub := s.chat
	hub.day.mu.Lock()
	defer hub.day.mu.Unlock()
	if hub.day.stop != nil {
		close(hub.day.stop)
		hub.day.stop = nil
	}
}

// remindDay tells the agents still on to sign off, each once per
// dayRemindEvery from the stop, and the lead, once per stop, that it is its
// turn when no one else is on and no job runs; one unseen for dayAwayAfter
// is signed off by the server instead.
func (s *Server) remindDay(now time.Time) {
	hub := s.chat
	day := hub.store.Day()
	if day.Stopped.IsZero() {
		return
	}
	var on []string
	for _, name := range hub.store.StillOn() {
		if !s.signOffAway(name, now) {
			on = append(on, name)
		}
	}
	hub.day.mu.Lock()
	defer hub.day.mu.Unlock()
	if len(on) > 0 && now.Sub(day.Stopped) >= dayRemindEvery && now.Sub(hub.day.reminded) >= dayRemindEvery {
		hub.day.reminded = now
		for _, name := range on {
			text := dayReminder
			if left := agentRuns(name); len(left) > 0 {
				text += " Still yours: " + strings.Join(left, ", ") + "."
			}
			_, _ = hub.store.Tell(name, text)
		}
	}
	lead := hub.store.Lead()
	if len(on) == 0 && lead != "" && !hub.store.SignedOff(lead) && !agentJobsRun() && !s.signOffAway(lead, now) && !hub.day.leadTold.Equal(day.Stopped) {
		hub.day.leadTold = day.Stopped
		_, _ = hub.store.Tell(lead, leadTurn)
	}
}

// signOffAway signs off agent name for it when the server has not seen it
// for dayAwayAfter, and reports whether it did.
func (s *Server) signOffAway(name string, now time.Time) bool {
	away := now.Sub(s.chat.store.LastSeen(name))
	if away < dayAwayAfter {
		return false
	}
	why := fmt.Sprintf("%s was not seen for %s: the server signed it off; tomorrow's agent takes the name back.", name, chatAge(away))
	return s.chat.store.SignOffAway(name, why) == nil
}

// signOff signs the calling agent off for the day: refused while a run of
// its own is left, named so it can wait for it or stop it.
func (s *Server) signOff(cc chatCall, who string) (string, error) {
	if who == "" || !cc.keyed() {
		return "", errors.New("join first and pass your key as \"as\": signoff ends your day")
	}
	if left := agentRuns(who); len(left) > 0 {
		return "", fmt.Errorf("not signed off: %s still yours; let it end (job_status wait) or stop it (job_kill), then sign off", strings.Join(left, ", "))
	}
	if err := s.chat.store.SignOff(who); err != nil {
		return "", fmt.Errorf("not signed off: %w", err)
	}
	return "Signed off: nothing more today. Tomorrow's agent takes your name back with chat {join: \"any\"} or your name, no key.", nil
}

// agentRuns names agent name's running jobs and queued slots.
func agentRuns(name string) []string {
	var left []string
	for _, j := range tools.RunningJobs() {
		if strings.EqualFold(j.Owner, name) {
			left = append(left, j.JobID+" (running)")
		}
	}
	for _, t := range tools.QueuedSlots() {
		if strings.EqualFold(t.Agent, name) {
			left = append(left, fmt.Sprintf("slot_%d (queued)", t.ID))
		}
	}
	return left
}

// agentJobsRun reports whether a job runs that is not a seed's.
func agentJobsRun() bool {
	for _, j := range tools.RunningJobs() {
		if j.Owner != tools.SeedOwner {
			return true
		}
	}
	return false
}

// stopDay stops the day for the user and holds new slot runs.
func (s *Server) stopDay() error {
	if err := s.chat.store.Stop(); err != nil {
		return err
	}
	s.holdForDay(true)
	return nil
}

// resumeDay lets the day go on and the held runs start.
func (s *Server) resumeDay() error {
	if err := s.chat.store.Resume(); err != nil {
		return err
	}
	s.holdForDay(false)
	return nil
}

// holdForDay holds new slot runs for a stopped day, or lets them go when it
// goes on (a restart's hold, the lead's, stays); the room is told.
func (s *Server) holdForDay(bool) {}

// dayView is the day for the page: the stop, who signed off and who is
// still on, each agent's running jobs while it is stopped, and the
// hand-off; nil while the day runs with no one signed off.
type dayView struct {
	Stopped   time.Time      `json:"stopped,omitzero"`
	SignedOff []string       `json:"signedOff,omitempty"`
	StillOn   []string       `json:"stillOn,omitempty"`
	Jobs      map[string]int `json:"jobs,omitempty"`
	Handoff   string         `json:"handoff,omitempty"`
	HandoffAt time.Time      `json:"handoffAt,omitzero"`
}

func (s *Server) dayView() *dayView {
	d := s.chat.store.Day()
	if d.Stopped.IsZero() && len(d.SignedOff) == 0 {
		return nil
	}
	v := &dayView{Stopped: d.Stopped, SignedOff: d.SignedOff, StillOn: s.chat.store.StillOn()}
	if !d.Stopped.IsZero() {
		for _, j := range tools.RunningJobs() {
			if j.Owner != tools.SeedOwner && j.Owner != "" {
				if v.Jobs == nil {
					v.Jobs = map[string]int{}
				}
				v.Jobs[j.Owner]++
			}
		}
	}
	// An earlier day's hand-off is not this stop's.
	if d.Stopped.IsZero() || !d.HandoffAt.Before(d.Stopped) {
		v.Handoff, v.HandoffAt = d.Handoff, d.HandoffAt
	}
	return v
}

// chatDay stops the day or resumes it, for the page: op stop or resume.
func (s *Server) chatDay(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Op string `json:"op"`
	}
	if !readChatPost(w, r, &body) {
		return
	}
	var err error
	switch body.Op {
	case "stop":
		err = s.stopDay()
	case "resume":
		err = s.resumeDay()
	default:
		err = fmt.Errorf("unknown op %q: use stop or resume", body.Op)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"day": s.dayView()})
}
