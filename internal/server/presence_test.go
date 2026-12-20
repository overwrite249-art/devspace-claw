package server

import (
	"strings"
	"testing"
	"time"

	"mcp_coder/internal/slots"
	"mcp_coder/internal/tools"
)

// An agent on a long run of its own that sits in a wait, or makes no call,
// is told on the lead's replies (once, until who waits changes) and shown on
// the page; one busy with another call, a short run and the lead's own are
// not (Zeus #3762, TODO #151).
func TestTheLeadIsToldWhoWaitsOnALongRun(t *testing.T) {
	srv, session := chatServer(t)
	store := srv.chat.store
	_, zeus, err := store.Join("Zeus", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetLead("Zeus"); err != nil {
		t.Fatal(err)
	}
	_, athena, _ := store.Join("Athena", "")
	if _, _, err := store.Join("Eos", ""); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	runningJobsNow = func() []tools.JobSummary {
		return []tools.JobSummary{
			{JobID: "job_7", Owner: "Athena", StartedAt: now.Add(-9 * time.Minute)},
			{JobID: "job_8", Owner: "Eos", StartedAt: now.Add(-30 * time.Second)},
			{JobID: "job_9", Owner: "Zeus", StartedAt: now.Add(-20 * time.Minute)},
		}
	}
	queuedSlotsNow = func() []slots.Ticket {
		return []slots.Ticket{{ID: 12, State: slots.Queued, Asked: now.Add(-4 * time.Minute), Request: slots.Request{Agent: "Eos"}}}
	}
	t.Cleanup(func() { runningJobsNow, queuedSlotsNow = tools.RunningJobs, tools.QueuedSlots })

	text := resultText(callTool(t, session, "todo", map[string]any{"as": zeus}, nil))
	if !strings.Contains(text, "Waiting: Athena on job_7 (9m, idle") || !strings.Contains(text, "Eos on slot_12 (queued 4m, idle") ||
		strings.Contains(text, "job_8") || strings.Contains(text, "job_9") {
		t.Errorf("the lead's reply:\n%s", text)
	}
	if text := resultText(callTool(t, session, "todo", map[string]any{"as": zeus}, nil)); strings.Contains(text, "Waiting:") {
		t.Errorf("the same line was told again at once:\n%s", text)
	}
	if text := resultText(callTool(t, session, "todo", map[string]any{"as": athena}, nil)); strings.Contains(text, "Waiting:") {
		t.Errorf("an agent that is no lead was told:\n%s", text)
	}

	busy := srv.chat.act.begin("bash", "cargo test", "agent", "Athena")
	if ws := srv.chat.waiting(time.Now()); len(ws) != 1 || ws[0].Agent != "Eos" {
		t.Errorf("with Athena busy: %+v", ws)
	}
	busy(false)
	wait := srv.chat.act.begin("job_status", summarizeCall("job_status", []byte(`{"jobId":"job_7","wait":25}`)), "agent", "Athena")
	ws := srv.chat.waiting(time.Now())
	wait(false)
	if len(ws) != 2 || ws[0].Agent != "Athena" || ws[0].Doing != "in a wait" {
		t.Errorf("with Athena in a wait: %+v", ws)
	}
	if line := presenceLine(ws, time.Now()); !strings.Contains(line, "Athena on job_7 (9m, in a wait 0s)") {
		t.Errorf("the line: %q", line)
	}
	// chat {say, wait} waits too (Dionysus's nit on #151).
	asked := srv.chat.act.begin("chat", summarizeCall("chat", []byte(`{"say":"done?","wait":60}`)), "agent", "Athena")
	ws = srv.chat.waiting(time.Now())
	asked(false)
	if len(ws) != 2 || ws[0].Doing != "in a wait" {
		t.Errorf("with Athena in chat say+wait: %+v", ws)
	}
}
