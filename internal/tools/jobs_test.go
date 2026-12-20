package tools

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// startTestJob runs a command in the background and stops it when the test
// ends, so a stuck job cannot outlive the test binary.
func startTestJob(t *testing.T, command string) BashOutput {
	t.Helper()

	res, out, err := RunBash(context.Background(), nil, BashInput{
		Command:    command,
		Background: true,
	}, t.TempDir())
	if err != nil {
		t.Fatalf("RunBash returned an error: %v", err)
	}
	if res.IsError {
		t.Fatalf("starting a background job failed: %s", out.Result)
	}
	if out.JobID == "" {
		t.Fatal("a background command must return a jobId")
	}

	t.Cleanup(func() {
		if j, ok := backgroundJobs.lookup(out.JobID); ok {
			j.kill()
		}
	})
	return out
}

func TestBackgroundCommandReturnsBeforeTheCommandFinishes(t *testing.T) {
	start := time.Now()
	out := startTestJob(t, "sleep 5")

	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("starting a background job blocked for %s; it must return at once", elapsed)
	}
	if out.Status != JobRunning {
		t.Fatalf("status = %q, want %q", out.Status, JobRunning)
	}
}

func TestJobStatusWaitsForTheJobInsteadOfSleeping(t *testing.T) {
	out := startTestJob(t, "echo hello-from-job")

	res, status, err := JobStatus(context.Background(), nil, JobStatusInput{
		JobID: out.JobID,
		Wait:  maxJobWaitSeconds,
	})
	if err != nil {
		t.Fatalf("JobStatus returned an error: %v", err)
	}
	if res.IsError {
		t.Fatalf("JobStatus failed: %s", status.Result)
	}

	if status.Status != JobExited {
		t.Fatalf("status = %q, want %q; waiting must not answer before the job ends", status.Status, JobExited)
	}
	if status.ExitCode != 0 {
		t.Errorf("exit code = %d, want 0", status.ExitCode)
	}
	if !strings.Contains(status.Output, "hello-from-job") {
		t.Errorf("output %q does not contain what the command printed", status.Output)
	}
	if status.NextLine <= 1 {
		t.Errorf("nextLine = %d; it must advance past the lines already returned", status.NextLine)
	}
}

// Asked to wait, job_status without a jobId follows the one running job, or
// waits for the first of several to end, instead of answering at once.
func TestJobStatusWithoutAnIDWaits(t *testing.T) {
	one := startTestJob(t, "sleep 0.3; echo done-late")
	res, status, err := JobStatus(context.Background(), nil, JobStatusInput{Wait: 10})
	if err != nil || res.IsError {
		t.Fatalf("JobStatus: %v %s", err, status.Result)
	}
	if status.JobID != one.JobID || status.Status != JobExited || !strings.Contains(status.Output, "done-late") {
		t.Fatalf("followed %q (%s), want %q to its end; output %q", status.JobID, status.Status, one.JobID, status.Output)
	}

	// The clock starts before the short job does: spawning the second shell
	// can take a few hundred milliseconds on a loaded machine, which would
	// otherwise eat into the 0.3 s being measured.
	start := time.Now()
	startTestJob(t, "sleep 0.3")
	long := startTestJob(t, "sleep 20")
	res, status, err = JobStatus(context.Background(), nil, JobStatusInput{Wait: 10})
	if err != nil || res.IsError {
		t.Fatalf("JobStatus: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 200*time.Millisecond || elapsed > 5*time.Second {
		t.Errorf("waited %s; want until the first job ended", elapsed)
	}
	if len(status.Jobs) < 2 {
		t.Errorf("want the job list after the wait, got %+v", status.Jobs)
	}
	if j, ok := backgroundJobs.lookup(long.JobID); !ok || !j.running() {
		t.Errorf("the long job should still run")
	}
}

// A job that ended is reported once: by job_status, or else by the next reply.
func TestEndedJobsAreToldOnce(t *testing.T) {
	TakeEndedJobs("") // whatever earlier tests left
	quiet := startTestJob(t, "echo one; echo two")
	asked := startTestJob(t, "true")
	for _, id := range []string{quiet.JobID, asked.JobID} {
		j, _ := backgroundJobs.lookup(id)
		<-j.done
	}
	if _, status, _ := JobStatus(context.Background(), nil, JobStatusInput{JobID: asked.JobID}); status.Status != JobExited {
		t.Fatalf("status = %q", status.Status)
	}
	// Jobs other tests stopped may end in between; only these two matter.
	mine := func(jobs []JobSummary) []JobSummary {
		var out []JobSummary
		for _, j := range jobs {
			if j.JobID == quiet.JobID || j.JobID == asked.JobID {
				out = append(out, j)
			}
		}
		return out
	}
	ended := mine(TakeEndedJobs(""))
	if len(ended) != 1 || ended[0].JobID != quiet.JobID || ended[0].TotalLines != 2 {
		t.Fatalf("ended = %+v, want only the job nobody asked about", ended)
	}
	notice := EndedJobsNotice(ended)
	if !strings.Contains(notice, quiet.JobID+" exited 0") || !strings.Contains(notice, "; 2 output lines]") {
		t.Errorf("notice = %q", notice)
	}
	if again := mine(TakeEndedJobs("")); len(again) != 0 {
		t.Errorf("told twice: %+v", again)
	}
}

// Several agents share one server: a job's end is news to the agent that
// started it, not to whoever calls next.
func TestEndedJobsAreToldToTheirOwner(t *testing.T) {
	ctx := WithAgent(context.Background(), "Builder", "Builder")
	res, out, err := RunBash(ctx, nil, BashInput{Command: "true", Background: true}, t.TempDir())
	if err != nil || (res != nil && res.IsError) {
		t.Fatalf("start: %v %s", err, out.Result)
	}
	j, _ := backgroundJobs.lookup(out.JobID)
	t.Cleanup(func() { j.kill() })
	<-j.done
	for _, other := range []string{"", "Reviewer"} {
		for _, told := range TakeEndedJobs(other) {
			if told.JobID == out.JobID {
				t.Fatalf("%q was told of Builder's job", other)
			}
		}
	}
	found := false
	for _, told := range TakeEndedJobs("Builder") {
		found = found || told.JobID == out.JobID
	}
	if !found {
		t.Error("Builder was not told its job ended")
	}
}

func TestJobStatusReturnsOnlyNewOutput(t *testing.T) {
	out := startTestJob(t, "echo first-line")

	_, first, err := JobStatus(context.Background(), nil, JobStatusInput{
		JobID: out.JobID,
		Wait:  maxJobWaitSeconds,
	})
	if err != nil {
		t.Fatalf("JobStatus returned an error: %v", err)
	}
	if !strings.Contains(first.Output, "first-line") {
		t.Fatalf("first read %q does not contain the output", first.Output)
	}

	_, second, err := JobStatus(context.Background(), nil, JobStatusInput{
		JobID:     out.JobID,
		SinceLine: first.NextLine,
	})
	if err != nil {
		t.Fatalf("JobStatus returned an error: %v", err)
	}
	if second.Output != "" {
		t.Errorf("reading from the cursor returned %q again; a poll must not repeat output", second.Output)
	}
}

func TestJobKillStopsARunningJobAndIsSafeToRepeat(t *testing.T) {
	out := startTestJob(t, "sleep 10")

	res, killed, err := JobKill(context.Background(), nil, JobKillInput{JobID: out.JobID})
	if err != nil {
		t.Fatalf("JobKill returned an error: %v", err)
	}
	if res.IsError {
		t.Fatalf("JobKill failed: %s", killed.Result)
	}
	if killed.Status == JobRunning {
		t.Fatalf("status = %q; the job should no longer be running", killed.Status)
	}

	res, again, err := JobKill(context.Background(), nil, JobKillInput{JobID: out.JobID})
	if err != nil {
		t.Fatalf("JobKill returned an error: %v", err)
	}
	if res.IsError {
		t.Fatalf("stopping a finished job must be reported, not an error: %s", again.Result)
	}
}

func TestJobListReportsAStartedJob(t *testing.T) {
	out := startTestJob(t, "sleep 5")

	_, list, err := JobList(context.Background(), nil, JobListInput{})
	if err != nil {
		t.Fatalf("JobList returned an error: %v", err)
	}

	for _, summary := range list.Jobs {
		if summary.JobID == out.JobID {
			return
		}
	}
	t.Fatalf("job %s is missing from job_list:\n%s", out.JobID, list.Result)
}

// A listing shows every running job and the newest finished ones, each command
// on one short line.
func TestJobListingKeepsToRunningAndRecentJobs(t *testing.T) {
	var jobs []JobSummary
	for i := 20; i > 0; i-- {
		status := JobExited
		if i%7 == 0 {
			status = JobRunning
		}
		jobs = append(jobs, JobSummary{
			JobID:   fmt.Sprintf("job_%d", i),
			Status:  status,
			Command: "echo " + strings.Repeat("long ", 100) + "\nsecond line",
		})
	}
	text, shown := jobListing(jobs)
	running := 0
	for _, s := range shown {
		if s.Status == JobRunning {
			running++
		}
		if len(s.Command) > 120 || strings.Contains(s.Command, "\n") {
			t.Errorf("%s keeps its whole command: %q", s.JobID, s.Command)
		}
	}
	if running != 2 || len(shown) != 2+listedFinished {
		t.Fatalf("shown %d jobs, %d running; want both running and %d finished:\n%s", len(shown), running, listedFinished, text)
	}
	if !strings.Contains(text, "13 older finished job(s) not shown") {
		t.Errorf("the listing should say what it left out:\n%s", text)
	}
	if !strings.HasPrefix(text, "job_14  running") {
		t.Errorf("running jobs come first:\n%s", text)
	}
	if empty, none := jobListing(nil); none != nil || !strings.Contains(empty, "No background jobs") {
		t.Errorf("empty listing: %q %v", empty, none)
	}
}

func TestTimeoutPastTheForegroundCeilingBecomesAJob(t *testing.T) {
	res, out, err := RunBash(context.Background(), nil, BashInput{
		Command: "echo promoted-marker",
		Timeout: maxSyncCommandTimeout + 60,
	}, t.TempDir())
	if err != nil {
		t.Fatalf("RunBash returned an error: %v", err)
	}
	if res.IsError {
		t.Fatalf("RunBash failed: %s", out.Result)
	}

	if out.JobID == "" {
		t.Fatal("a timeout past the foreground ceiling must become a background job, not a request the client abandons")
	}
	t.Cleanup(func() {
		if j, ok := backgroundJobs.lookup(out.JobID); ok {
			j.kill()
		}
	})
}

func TestJobStatusRejectsAnUnknownJob(t *testing.T) {
	res, _, err := JobStatus(context.Background(), nil, JobStatusInput{JobID: "job_does_not_exist"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatal("an unknown jobId must be reported as an error")
	}
}

func TestNormalizeJobTimeoutAppliesTheDocumentedDefaultAndCap(t *testing.T) {
	cases := []struct {
		requested int
		want      int
	}{
		{0, defaultJobTimeout},
		{-5, defaultJobTimeout},
		{45, 45},
		{maxJobTimeout + 1, maxJobTimeout},
	}

	for _, c := range cases {
		if got := normalizeJobTimeout(c.requested); got != c.want {
			t.Errorf("normalizeJobTimeout(%d) = %d, want %d", c.requested, got, c.want)
		}
	}
}

func TestLineSinkStreamsFromACursor(t *testing.T) {
	sink := &lineSink{}
	_, _ = sink.Write([]byte("one\ntwo\r\n"))

	lines, next, total, dropped := sink.snapshot(1, 0)
	if len(lines) != 2 || lines[0] != "one" || lines[1] != "two" {
		t.Fatalf("lines = %q; want one and two without the carriage return", lines)
	}
	if total != 2 || dropped != 0 {
		t.Fatalf("total = %d, dropped = %d; want 2 and 0", total, dropped)
	}

	_, _ = sink.Write([]byte("three"))
	sink.flush()

	lines, _, total, _ = sink.snapshot(next, 0)
	if len(lines) != 1 || lines[0] != "three" {
		t.Fatalf("lines after the cursor = %q; want only the new line", lines)
	}
	if total != 3 {
		t.Errorf("total = %d, want 3; a final line without a newline must still be stored", total)
	}
}

func TestLineSinkDropsOldestOutputAndKeepsNumberingMonotonic(t *testing.T) {
	sink := &lineSink{}
	line := strings.Repeat("x", 1024)
	for i := 0; i < 2000; i++ {
		_, _ = fmt.Fprintf(sink, "%s\n", line)
	}

	_, next, total, dropped := sink.snapshot(1, maxJobLines)
	if dropped == 0 {
		t.Fatal("2 MB of output must drop the oldest lines instead of growing without bound")
	}
	if total != 2000 {
		t.Errorf("total = %d, want 2000; the count must include dropped lines", total)
	}
	if next <= dropped {
		t.Errorf("next = %d must sit past the %d dropped lines", next, dropped)
	}
}

func TestJobStatusWaitEndsWhenTheUserWrites(t *testing.T) {
	job := startTestJob(t, "sleep 20")
	fired := make(chan struct{})
	close(fired)
	SetUserInterrupt(func(context.Context) <-chan struct{} { return fired })
	t.Cleanup(func() { SetUserInterrupt(nil) })

	start := time.Now()
	_, status, err := JobStatus(context.Background(), nil, JobStatusInput{JobID: job.JobID, Wait: maxJobWaitSeconds})
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("the wait ignored the user's message and took %s", time.Since(start))
	}
	if status.Status != JobRunning {
		t.Skipf("the job already finished with status %q", status.Status)
	}
	if !strings.Contains(status.Result, "the user wrote") || !strings.Contains(status.Result, "next: job_status") {
		t.Fatalf("report does not explain the early answer:\n%s", status.Result)
	}
}

func TestJobStatusEchoesTheCommandOnTheFirstPageOnly(t *testing.T) {
	job := startTestJob(t, "echo page-one-line")
	_, first, err := JobStatus(context.Background(), nil, JobStatusInput{JobID: job.JobID, Wait: maxJobWaitSeconds})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(first.Result, "$ echo page-one-line") {
		t.Fatalf("first page does not name the command:\n%s", first.Result)
	}
	_, later, err := JobStatus(context.Background(), nil, JobStatusInput{JobID: job.JobID, SinceLine: 2})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(later.Result, "$ echo") {
		t.Fatalf("a later page repeats the command:\n%s", later.Result)
	}
	if strings.Count(later.Result, "\n") > 2 {
		t.Errorf("a drained page should be a header, a note and a footer:\n%s", later.Result)
	}
}

func TestShortDuration(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want string
	}{
		{350 * time.Millisecond, "350ms"},
		{12345 * time.Millisecond, "12.3s"},
		{125*time.Second + 400*time.Millisecond, "2m5s"},
	}
	for _, c := range cases {
		if got := shortDuration(c.in); got != c.want {
			t.Errorf("shortDuration(%s) = %q, want %q", c.in, got, c.want)
		}
	}
}
