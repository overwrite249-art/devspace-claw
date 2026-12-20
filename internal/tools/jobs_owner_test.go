package tools

import (
	"context"
	"strings"
	"testing"
	"time"
)

// startJobAs starts a background job as the agent named owner.
func startJobAs(t *testing.T, owner, command string) *job {
	t.Helper()
	ctx := WithAgent(context.Background(), owner, owner)
	res, out, err := RunBash(ctx, nil, BashInput{Command: command, Background: true}, t.TempDir())
	if err != nil || (res != nil && res.IsError) {
		t.Fatalf("start: %v %s", err, out.Result)
	}
	j, ok := backgroundJobs.lookup(out.JobID)
	if !ok {
		t.Fatal("job not registered")
	}
	t.Cleanup(func() { j.kill() })
	return j
}

// TestJobKillRefusesAnotherAgentsJob: job ids are small numbers anyone can
// guess, so a kill is the owner's alone.
func TestJobKillRefusesAnotherAgentsJob(t *testing.T) {
	j := startJobAs(t, "Builder", "sleep 20")

	other := WithAgent(context.Background(), "Reviewer", "Reviewer")
	res, _, err := JobKill(other, nil, JobKillInput{JobID: j.id})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Error("another agent's kill was accepted")
	} else if text := resultError(res); !strings.Contains(text, "Builder") {
		t.Errorf("the refusal does not name the owner: %s", text)
	}
	if !j.running() {
		t.Fatal("another agent's kill stopped the job")
	}

	owner := WithAgent(context.Background(), "Builder", "Builder")
	if res, _, err := JobKill(owner, nil, JobKillInput{JobID: j.id}); err != nil || res.IsError {
		t.Fatalf("the owner could not kill its job: %v %s", err, resultError(res))
	}
}

// TestJobStatusByAnotherAgentLeavesTheOwnersNotice: reading someone else's job
// must not count as the owner having heard that it ended.
func TestJobStatusByAnotherAgentLeavesTheOwnersNotice(t *testing.T) {
	j := startJobAs(t, "Builder", "true")
	<-j.done

	other := WithAgent(context.Background(), "Reviewer", "Reviewer")
	if _, _, err := JobStatus(other, nil, JobStatusInput{JobID: j.id}); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, told := range TakeEndedJobs("Builder") {
		found = found || told.JobID == j.id
	}
	if !found {
		t.Error("the owner was never told its job ended, because another agent looked at it")
	}
}

// TestJobStatusWaitFollowsOnlyTheCallersJobs: a wait without a jobId follows
// the caller's running job, not another agent's.
func TestJobStatusWaitFollowsOnlyTheCallersJobs(t *testing.T) {
	startJobAs(t, "Builder", "sleep 20")

	other := WithAgent(context.Background(), "Reviewer", "Reviewer")
	start := time.Now()
	_, out, err := JobStatus(other, nil, JobStatusInput{Wait: 3})
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("the wait followed another agent's job for %s", elapsed)
	}
	if out.JobID != "" {
		t.Errorf("the answer is about job %s, which is not the caller's", out.JobID)
	}
}

// TestJobListingShowsOwnerAndFolder: a listing names who started each job,
// where, and when, so the room can tell whose build holds the machine.
func TestJobListingShowsOwnerAndFolder(t *testing.T) {
	j := startJobAs(t, "Builder", "sleep 20")
	res, _, err := JobList(context.Background(), nil, JobListInput{})
	if err != nil {
		t.Fatal(err)
	}
	text := resultText(t, res)
	var row string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, j.id+"  ") {
			row = line
		}
	}
	folder := shortFolder(j.cwd)
	if row == "" || !strings.Contains(row, "  Builder  ") || !strings.Contains(row, "in "+folder) || !strings.Contains(row, "since ") {
		t.Errorf("the row of %s lacks its owner, folder %q or start:\n%s", j.id, folder, text)
	}

	other := WithAgent(context.Background(), "Reviewer", "Reviewer")
	res, _, err = JobStatus(other, nil, JobStatusInput{JobID: j.id})
	if err != nil {
		t.Fatal(err)
	}
	if head, _, _ := strings.Cut(resultText(t, res), "\n"); !strings.Contains(head, "(Builder's job)") || !strings.Contains(head, "in "+folder) {
		t.Errorf("job_status header lacks the owner or folder: %s", head)
	}
}

// TestOverseerStopsAnotherAgentsJob: the lead or helper (SetJobOverseer) may
// stop any job; the owner then hears who stopped it, and the rest are still
// refused.
func TestOverseerStopsAnotherAgentsJob(t *testing.T) {
	SetJobOverseer(func(ctx context.Context) bool { return CallerID(ctx) == "Circe" })
	t.Cleanup(func() { SetJobOverseer(nil) })
	j := startJobAs(t, "Builder", "sleep 20")

	stranger := WithAgent(context.Background(), "Reviewer", "Reviewer")
	if res, _, _ := JobKill(stranger, nil, JobKillInput{JobID: j.id}); !res.IsError || !j.running() {
		t.Fatal("an agent that is neither owner nor overseer stopped the job")
	}

	helper := WithAgent(context.Background(), "Circe", "Circe")
	res, out, err := JobKill(helper, nil, JobKillInput{JobID: j.id})
	if err != nil || res.IsError {
		t.Fatalf("the helper could not stop the job: %v %s", err, resultError(res))
	}
	if out.Status != JobKilled || !strings.Contains(out.Result, "Builder") {
		t.Errorf("kill answer = %+v", out)
	}
	<-j.done
	var told []JobSummary
	for _, s := range TakeEndedJobs("Builder") {
		if s.JobID == j.id {
			told = append(told, s)
		}
	}
	if len(told) != 1 {
		t.Fatalf("the owner was told %d times that the helper stopped its job", len(told))
	}
	if notice := EndedJobsNotice(told); !strings.Contains(notice, "killed by Circe") {
		t.Errorf("notice = %q, want who stopped it", notice)
	}
}
