package tools

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcp_coder/internal/redact"
	"mcp_coder/internal/slots"
)

const (
	// defaultJobTimeout is the wall clock budget for a background job when the
	// caller does not ask for one. A background job is not holding a request
	// open, so it can afford far more time than a foreground command.
	defaultJobTimeout = 3600
	// maxJobTimeout caps what a caller may ask for.
	maxJobTimeout = 86400
	// maxJobOutputBytes caps what one job keeps in memory. The oldest lines are
	// dropped first and the count of dropped lines is reported, so a chatty
	// build can neither grow without bound nor quietly lose its tail.
	maxJobOutputBytes = 1024 * 1024
	// maxJobLineBytes is the longest line a job keeps unbroken. Output with no
	// newline at all, a progress bar or a binary stream, is stored in pieces
	// of this size, so it is bounded by maxJobOutputBytes like any other.
	maxJobLineBytes = 64 * 1024
	// maxTrackedJobs bounds how many finished jobs stay readable.
	maxTrackedJobs = 64
	// jobRetention is how long a finished job stays readable.
	jobRetention = 2 * time.Hour
	// defaultJobLines and maxJobLines bound one job_status answer.
	defaultJobLines = 200
	maxJobLines     = 2000
	// maxJobWaitSeconds caps the optional wait in job_status. It stays well
	// inside the request budget of the clients seen so far, so waiting for a
	// job to finish never costs the caller the answer.
	maxJobWaitSeconds = 25
	// maxSyncCommandTimeout is the longest a foreground command may ask for.
	// Past this point a client abandons the request and the caller loses the
	// output entirely, so a longer request becomes a background job.
	maxSyncCommandTimeout = 120
)

// Job states reported to the caller.
const (
	JobRunning = "running"
	JobExited  = "exited"
	JobKilled  = "killed"
	JobTimeout = "timeout"
)

// lineSink collects command output as whole lines so a caller can read it
// incrementally with a cursor instead of receiving the same bytes again on
// every poll.
type lineSink struct {
	mu      sync.Mutex
	lines   []string
	partial []byte
	// cr is a CR not yet known to end a CRLF: if anything but LF follows,
	// the line is being redrawn, as a progress bar does.
	cr      bool
	held    int
	dropped int
}

func (s *lineSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, b := range p {
		if s.cr {
			s.cr = false
			// Another CR keeps the line pending (CR CR LF is still one line
			// ending); anything else redraws it.
			if b != '\n' && b != '\r' {
				// A lone CR returns to the start of the line: like a
				// terminal, keep what is drawn last.
				s.partial = s.partial[:0]
			}
		}
		switch b {
		case '\r':
			s.cr = true
			continue
		case '\n':
			s.appendLine(string(s.partial))
			s.partial = s.partial[:0]
			continue
		}
		s.partial = append(s.partial, b)
		if len(s.partial) >= maxJobLineBytes {
			s.appendLine(string(s.partial))
			s.partial = s.partial[:0]
		}
	}
	return len(p), nil
}

// appendLine stores one line, discarding the oldest lines once the job has
// printed more than the in-memory cap allows. The caller must hold the mutex.
func (s *lineSink) appendLine(line string) {
	s.lines = append(s.lines, line)
	s.held += len(line) + 1

	for s.held > maxJobOutputBytes && len(s.lines) > 1 {
		s.held -= len(s.lines[0]) + 1
		s.lines = s.lines[1:]
		s.dropped++
	}
}

// flush stores a trailing line that never got its newline, which is how most
// commands print their last line before exiting.
func (s *lineSink) flush() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.cr = false
	if len(s.partial) > 0 {
		s.appendLine(string(s.partial))
		s.partial = s.partial[:0]
	}
}

// snapshot returns stored lines starting at a 1-based cursor, along with the
// cursor to pass next time. Line numbers count lines that were dropped, so a
// cursor stays monotonic even when output was trimmed.
func (s *lineSink) snapshot(since, limit int) (lines []string, next, total, dropped int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	total = s.dropped + len(s.lines)
	if since <= 0 {
		since = 1
	}
	if limit <= 0 {
		limit = defaultJobLines
	}
	if limit > maxJobLines {
		limit = maxJobLines
	}

	first := since - s.dropped - 1
	if first < 0 {
		first = 0
	}
	if first > len(s.lines) {
		first = len(s.lines)
	}

	end := len(s.lines)
	if end-first > limit {
		end = first + limit
	}

	out := make([]string, end-first, end-first+1)
	copy(out, s.lines[first:end])
	// The line still being drawn (a progress bar, a prompt) is shown at the
	// end without being counted, so the next call shows it again, updated.
	if end == len(s.lines) && len(s.partial) > 0 && len(out) < limit {
		out = append(out, string(s.partial))
	}
	return out, s.dropped + end + 1, total, s.dropped
}

// job is one command running outside the lifetime of a single tool call.
type job struct {
	id      string
	command string
	// owner is the caller that started it (agentFrom's id); the news that
	// it ended goes to that caller's replies alone.
	owner   string
	cwd     string
	shell   string
	timeout int

	sink *lineSink
	cmd  *exec.Cmd
	done chan struct{}
	// extend takes the time a freeze held the job, added to its timeout
	// (TODO #973).
	extend chan time.Duration

	mu       sync.Mutex
	status   string
	exitCode int
	killed   bool
	// slot is the build slot the job holds (0: none), freed when it ends;
	// class and item say what for (TODO #75).
	slot        int
	slotQueue   *slots.Queue // the queue the slot is from
	class, item string
	// beside is a small heavy run beside the one going (TODO #195), which
	// the memory rule stops first.
	beside bool
	// mem and peak are the memory its processes held at the last
	// measurement and at most (MeasureRunningJobs, listings); helped is
	// what a build cache's server's compilers held for it at the last
	// sample, counted in mem (TODO #133).
	mem, peak, helped uint64
	// commit and commitPeak are its commit charge now and at most, where
	// the system reports one per job (Windows' job objects, TODO #1378).
	commit, commitPeak uint64
	// killedBy names the lead or helper who stopped another agent's job
	// (empty when the owner did, or nobody).
	killedBy string
	// strays says what a kill stopped (or could not) beyond the job's own
	// tree, for the kill's reply (TODO #139).
	strays    string
	startedAt time.Time
	endedAt   time.Time
	// told is whether the agent has heard that the job ended: a job_status
	// answer said so, it asked for the kill, or a reply carried the notice.
	told bool
}

// ownedBy reports whether the caller behind ctx started the job. A job started
// without an identity belongs to everyone.
func (j *job) ownedBy(ctx context.Context) bool {
	return j.owner == "" || j.owner == CallerID(ctx)
}

// summary describes the job for a listing or a notice; withMemory also
// measures what its processes hold now (a walk of the process table, so only
// where a caller reads it).
func (j *job) summary(withMemory bool) JobSummary {
	if withMemory {
		j.measure()
	}
	j.mu.Lock()
	status, exitCode, startedAt, killedBy := j.status, j.exitCode, j.startedAt, j.killedBy
	class, item, mem, peak := j.class, j.item, j.mem, j.peak
	j.mu.Unlock()
	_, _, total, _ := j.sink.snapshot(1, 1)
	s := JobSummary{
		JobID:      j.id,
		Status:     status,
		ExitCode:   exitCode,
		Command:    j.command,
		ElapsedMS:  j.elapsed().Milliseconds(),
		TotalLines: total,
		Owner:      j.owner,
		Folder:     shortFolder(j.cwd),
		StartedAt:  startedAt,
		KilledBy:   killedBy,
		Class:      class,
		Item:       item,
		PeakBytes:  peak,
	}
	if status == JobRunning {
		s.MemoryBytes = mem
	}
	return s
}

// noteCommitPeak reads the job object's commit peak, its ended processes
// included, into commitPeak: once more as the job ends, since a build's last
// link may spike between two samples (Iris n1 on TODO #1378).
func (j *job) noteCommitPeak() {
	if peak, ok := jobCommitPeakOf(j.cmd); ok {
		j.mu.Lock()
		j.commitPeak = max(j.commitPeak, peak)
		j.mu.Unlock()
	}
}

// measure reads the memory the job's processes hold now and keeps the peak.
func (j *job) measure() {
	if !j.running() {
		return
	}
	bytes, ok := jobMemoryOf(j.cmd)
	commit, commitPeak, committed := jobCommitOf(j.cmd)
	j.mu.Lock()
	defer j.mu.Unlock()
	if committed {
		j.commit = commit
		j.commitPeak = max(j.commitPeak, commitPeak, commit)
	}
	if !ok {
		j.mem = 0
		return
	}
	j.mem = bytes + j.helped
	j.peak = max(j.peak, j.mem)
}

// MeasureRunningJobs reads every running job's memory, so listings and the
// chat page show it and its peak without walking the process table each
// time (the server's sampler calls it).
func MeasureRunningJobs() {
	jobs := backgroundJobs.list()
	help := cacheHelp(jobs)
	for _, j := range jobs {
		j.mu.Lock()
		j.helped = help[j]
		j.mu.Unlock()
		j.measure()
		j.mu.Lock()
		id, q, mem, commit := j.slot, j.slotQueue, j.mem, j.commit
		j.mu.Unlock()
		if id != 0 && q != nil {
			q.Measure(id, mem) // for a third heavy grant (TODO #109)
			if commit > 0 {
				q.MeasureCommit(id, commit) // the merge reserve's commit test (TODO #1378)
			}
		}
	}
}

// shortFolder keeps the last two parts of a folder, which tell worktrees
// apart (devspace-wt/job-owner) without the whole path.
func shortFolder(dir string) string {
	parts := strings.FieldsFunc(dir, func(r rune) bool { return r == '/' || r == '\\' })
	if len(parts) > 2 {
		parts = parts[len(parts)-2:]
	}
	return strings.Join(parts, "/")
}

// jobDetails is the owner, folder, start time and memory of a job, as one
// listing or header puts them: empty parts are left out.
func jobDetails(s JobSummary) []string {
	var parts []string
	if s.Class != "" {
		parts = append(parts, strings.TrimSpace(s.Class+" "+s.Item))
	}
	if s.Owner != "" {
		parts = append(parts, slotName(s.Owner))
	}
	if s.Folder != "" {
		parts = append(parts, "in "+s.Folder)
	}
	if !s.StartedAt.IsZero() {
		parts = append(parts, "since "+s.StartedAt.Format("15:04"))
	}
	switch {
	case s.MemoryBytes > 0 && s.PeakBytes > s.MemoryBytes*11/10:
		parts = append(parts, formatBytes(s.MemoryBytes)+" (peak "+formatBytes(s.PeakBytes)+")")
	case s.MemoryBytes > 0:
		parts = append(parts, formatBytes(s.MemoryBytes))
	case s.PeakBytes > 0:
		parts = append(parts, "peak "+formatBytes(s.PeakBytes))
	}
	return parts
}

// formatBytes rounds a memory size to what a person reads at a glance.
func formatBytes(n uint64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%d MB", n>>20)
	default:
		return fmt.Sprintf("%d KB", max(1, n>>10))
	}
}

// markTold records that the agent knows the job's outcome.
func (j *job) markTold() {
	j.mu.Lock()
	j.told = true
	j.mu.Unlock()
}

// state reports the job's current bookkeeping under one lock.
func (j *job) state() (status string, exitCode int, startedAt, endedAt time.Time) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.status, j.exitCode, j.startedAt, j.endedAt
}

func (j *job) running() bool {
	status, _, _, _ := j.state()
	return status == JobRunning
}

// elapsed reports how long the job ran, or has been running.
func (j *job) elapsed() time.Duration {
	status, _, startedAt, endedAt := j.state()
	if status == JobRunning || endedAt.IsZero() {
		return time.Since(startedAt)
	}
	return endedAt.Sub(startedAt)
}

// supervise waits for the command, enforcing the job's own timeout, and
// records how it ended.
func (j *job) supervise() {
	waited := make(chan error, 1)
	go func() {
		err := j.cmd.Wait()
		j.noteCommitPeak() // before the job object goes (Iris n1 on TODO #1378)
		releaseProcessTree(j.cmd)
		waited <- err
	}()

	deadline := time.Now().Add(time.Duration(j.timeout) * time.Second)
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()

	for ended := false; !ended; {
		select {
		case err := <-waited:
			j.sink.flush()
			j.finish(exitCodeOf(err))
			ended = true
		case <-timer.C:
			j.noteCommitPeak()
			killProcessTree(j.cmd)
			reap(waited)
			j.sink.flush()
			j.settle(JobTimeout, -1)
			ended = true
		case frozen := <-j.extend:
			// A freeze's time does not count against the job's timeout (TODO #973).
			deadline = deadline.Add(frozen)
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(time.Until(deadline))
		}
	}

	forgetJob(j)
	status, exitCode, _, _ := j.state()
	releaseJobSlot(j, status, exitCode)
	close(j.done)
	if hook := jobEndHook.Load(); hook != nil {
		(*hook)()
	}
}

// jobEndHook, when set, runs as each job ends: the chat wakes a waiting agent
// with it (SetJobEndHook).
var jobEndHook atomic.Pointer[func()]

// SetJobEndHook runs hook each time a background job ends; nil removes it.
func SetJobEndHook(hook func()) {
	if hook == nil {
		jobEndHook.Store(nil)
		return
	}
	jobEndHook.Store(&hook)
}

// EndedJobsWaiting reports whether a job the caller called owner started has
// ended and nobody has told it yet, without telling it (TakeEndedJobs does).
func EndedJobsWaiting(owner string) bool {
	for _, j := range backgroundJobs.list() {
		j.mu.Lock()
		ended := j.status != JobRunning && !j.told && j.owner == owner
		j.mu.Unlock()
		if ended {
			return true
		}
	}
	return false
}

// jobOverseer, when set, reports whether the caller behind ctx may stop any
// agent's job: the chat's lead and helper (SetJobOverseer).
var jobOverseer atomic.Pointer[func(context.Context) bool]

// SetJobOverseer lets the callers oversees approves stop other agents' jobs;
// nil leaves each job to its owner.
func SetJobOverseer(oversees func(ctx context.Context) bool) {
	if oversees == nil {
		jobOverseer.Store(nil)
		return
	}
	jobOverseer.Store(&oversees)
}

// overseesJobs reports whether the caller may stop any agent's job.
func overseesJobs(ctx context.Context) bool {
	if hook := jobOverseer.Load(); hook != nil {
		return (*hook)(ctx)
	}
	return false
}

// CallerID is the id of the agent behind a call (WithAgent), the owner of the
// jobs it starts.
func CallerID(ctx context.Context) string { return agentFrom(ctx).ID }

// finish records a natural exit, reporting a job that was killed on request as
// killed rather than as whatever exit code the signal produced.
func (j *job) finish(exitCode int) {
	j.mu.Lock()
	killed := j.killed
	j.mu.Unlock()

	if killed {
		j.settle(JobKilled, exitCode)
		return
	}
	j.settle(JobExited, exitCode)
}

func (j *job) settle(status string, exitCode int) {
	j.mu.Lock()
	defer j.mu.Unlock()

	if j.status != JobRunning {
		return
	}
	j.status = status
	j.exitCode = exitCode
	j.endedAt = time.Now()
}

// kill stops the job's whole process tree. Killing an already finished job is
// not an error, so a caller does not have to race the job to clean up.
func (j *job) kill() bool {
	j.mu.Lock()
	if j.status != JobRunning {
		j.mu.Unlock()
		return false
	}
	j.killed = true
	j.mu.Unlock()

	j.noteCommitPeak() // a stopped run's peak is a floor, still learned (TODO #1378)
	if procs.killSparing(j, spareShared) {
		// A server other builds share (mspdbsrv) was in its job: the rest went
		// one by one, the server stays (Hestia, Iris on TODO #973).
		_ = j.cmd.Process.Kill()
	} else {
		killProcessTree(j.cmd)
	}
	if report := killStrays(j); report != "" {
		j.mu.Lock()
		j.strays = report
		j.mu.Unlock()
	}
	return true
}

// jobRegistry tracks background jobs for the life of the process.
type jobRegistry struct {
	mu     sync.Mutex
	jobs   map[string]*job
	order  []string
	lastID int
}

var backgroundJobs = &jobRegistry{jobs: make(map[string]*job)}

// start launches a command in the background and returns immediately.
// setup runs on the job before it is supervised, so what it sets (a slot)
// is there even for a job that ends at once.
func (r *jobRegistry) start(owner, cwd, shellLabel, name string, args []string, command string, timeoutSec int, setup ...func(*job)) (*job, error) {
	return r.startWith(commandEnv(), owner, cwd, shellLabel, name, args, command, timeoutSec, setup...)
}

// startWith is start with the environment the command gets.
func (r *jobRegistry) startWith(env []string, owner, cwd, shellLabel, name string, args []string, command string, timeoutSec int, setup ...func(*job)) (*job, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = cwd
	cmd.Env = env
	configureProcessGroup(cmd)

	sink := &lineSink{}
	cmd.Stdout = sink
	cmd.Stderr = sink

	if err := startProcessTree(cmd); err != nil {
		return nil, err
	}

	r.mu.Lock()
	r.lastID++
	j := &job{
		id:        fmt.Sprintf("job_%d", r.lastID),
		command:   command,
		owner:     owner,
		cwd:       cwd,
		shell:     shellLabel,
		timeout:   timeoutSec,
		sink:      sink,
		cmd:       cmd,
		done:      make(chan struct{}),
		extend:    make(chan time.Duration, 1),
		status:    JobRunning,
		exitCode:  -1,
		startedAt: time.Now(),
	}
	r.jobs[j.id] = j
	r.order = append(r.order, j.id)
	r.pruneLocked()
	r.mu.Unlock()

	for _, f := range setup {
		f(j)
	}
	noteJob(j)
	go j.supervise()
	return j, nil
}

func (r *jobRegistry) lookup(id string) (*job, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	j, ok := r.jobs[id]
	return j, ok
}

// list returns the tracked jobs, newest first.
func (r *jobRegistry) list() []*job {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := make([]*job, 0, len(r.order))
	for i := len(r.order) - 1; i >= 0; i-- {
		if j, ok := r.jobs[r.order[i]]; ok {
			out = append(out, j)
		}
	}
	return out
}

// pruneLocked forgets finished jobs that are old or in excess of the cap. A
// running job is never forgotten, however many there are, because dropping it
// would leave a process nobody can report on or stop.
func (r *jobRegistry) pruneLocked() {
	keep := make([]string, 0, len(r.order))
	for _, id := range r.order {
		j, ok := r.jobs[id]
		if !ok {
			continue
		}
		status, _, _, endedAt := j.state()
		if status != JobRunning && !endedAt.IsZero() && time.Since(endedAt) > jobRetention {
			delete(r.jobs, id)
			continue
		}
		keep = append(keep, id)
	}

	for len(keep) > maxTrackedJobs {
		oldest := -1
		for i, id := range keep {
			if j, ok := r.jobs[id]; ok && !j.running() {
				oldest = i
				break
			}
		}
		if oldest < 0 {
			break
		}
		delete(r.jobs, keep[oldest])
		keep = append(keep[:oldest], keep[oldest+1:]...)
	}

	r.order = keep
}

// normalizeJobTimeout applies the background default and cap.
func normalizeJobTimeout(requested int) int {
	if requested <= 0 {
		return defaultJobTimeout
	}
	if requested > maxJobTimeout {
		return maxJobTimeout
	}
	return requested
}

// JobStatusInput represents the input for the job_status tool.
type JobStatusInput struct {
	JobID       string `json:"jobId,omitempty" jsonschema:"Job id from a background bash call. Omit it to list the jobs."`
	WorkspaceID string `json:"workspaceId,omitempty" jsonschema:"It names you: your own jobs answer as yours."`
	SinceLine   int    `json:"sinceLine,omitempty" jsonschema:"First output line to return, from 1: pass nextLine from the last answer for new lines only."`
	MaxLines    int    `json:"maxLines,omitempty" jsonschema:"Output lines to return: 200 by default, at most 2000."`
	Wait        int    `json:"wait,omitempty" jsonschema:"Seconds to wait for the job to end, at most 25; your own run past 2 min answers at once."`
}

// JobStatusOutput represents the output for the job_status tool.
type JobStatusOutput struct {
	Jobs         []JobRef `json:"jobs,omitempty" jsonschema:"The jobs listed, newest first. Only set when jobId was omitted."`
	JobID        string   `json:"jobId,omitempty" jsonschema:"Job identifier."`
	Status       string   `json:"status,omitempty" jsonschema:"running, exited, killed, or timeout."`
	ExitCode     int      `json:"exitCode" jsonschema:"Exit code once the job has finished; -1 while it is still running."`
	Command      string   `json:"-"`
	ElapsedMS    int64    `json:"-"`
	Output       string   `json:"-"`
	NextLine     int      `json:"nextLine,omitempty" jsonschema:"Pass this as sinceLine on the next call to continue where this answer stopped."`
	TotalLines   int      `json:"totalLines,omitempty" jsonschema:"Total lines the job has printed so far."`
	DroppedLines int      `json:"droppedLines,omitempty" jsonschema:"Oldest lines discarded because the job exceeded the in-memory output cap."`
	NextCall     string   `json:"-"`
	Result       string   `json:"-"`
}

// JobStatus reports a background job's state and streams its output from a
// cursor.
func JobStatus(ctx context.Context, req *mcp.CallToolRequest, input JobStatusInput) (*mcp.CallToolResult, JobStatusOutput, error) {
	// A wait without a jobId follows the one running job, or waits for the
	// first of several to end, rather than answering at once: the call was
	// asked to wait, and listing is what it does after.
	if strings.TrimSpace(input.JobID) == "" && input.Wait > 0 {
		// Only the caller's own jobs: another agent's build is not what this
		// caller is waiting for.
		running := runningJobsOf(ctx)
		switch len(running) {
		case 0:
		case 1:
			input.JobID = running[0].JobID
		default:
			waitForAnyJob(ctx, running, min(input.Wait, maxJobWaitSeconds))
		}
	}
	if strings.TrimSpace(input.JobID) == "" {
		res, list, err := JobList(ctx, req, JobListInput{})
		return res, JobStatusOutput{Jobs: list.Jobs}, err
	}
	if res, out, ok := slotStatus(input.JobID); ok {
		return res, out, nil
	}
	j, ok := backgroundJobs.lookup(strings.TrimSpace(input.JobID))
	if !ok {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("no background job %q; call job_status without a jobId to see the jobs this server is tracking", input.JobID))
		return result, JobStatusOutput{}, nil
	}

	wait := input.Wait
	if wait > maxJobWaitSeconds {
		wait = maxJobWaitSeconds
	}
	// The caller's own long run is not waited on: it is told when it ends,
	// on any call, and takes its next item meanwhile rather than sitting in
	// one wait after another (Zeus #3762, TODO #152). Another agent's run is
	// waited on as before: its end is told to its owner alone (Dionysus F19,
	// TODO #167).
	long := j.running() && j.elapsed() >= longRunAfter && j.ownedBy(ctx)
	if long {
		wait = 0
	}
	interrupted := false
	if wait > 0 && j.running() {
		timer := time.NewTimer(time.Duration(wait) * time.Second)
		defer timer.Stop()
		watch, stopWatch := context.WithCancel(ctx)
		defer stopWatch()
		select {
		case <-j.done:
		case <-timer.C:
		case <-ctx.Done():
		case <-userInterrupt(watch):
			interrupted = true
		}
	}

	lines, next, total, dropped := j.sink.snapshot(input.SinceLine, input.MaxLines)
	status, exitCode, _, _ := j.state()
	elapsed := j.elapsed()
	summary := j.summary(true)
	// Another agent reading the job does not tell its owner anything.
	owned := j.ownedBy(ctx)
	if status != JobRunning && owned {
		j.markTold()
	}

	// The command is echoed on the first page only: a poll loop already knows
	// what it is following, and the footer is one line for the same reason.
	var report strings.Builder
	fmt.Fprintf(&report, "%s %s %s", j.id, status, shortDuration(elapsed))
	if !owned {
		fmt.Fprintf(&report, " (%s's job)", j.owner)
	}
	// Who started it, where and when is said with the command, on the first
	// page; the memory it holds changes, so a running job says it each time.
	if input.SinceLine <= 1 {
		summary.Owner = "" // said above when it is not the caller's
		if details := jobDetails(summary); len(details) > 0 {
			fmt.Fprintf(&report, ", %s", strings.Join(details, ", "))
		}
		fmt.Fprintf(&report, ": $ %s", wholeCommand(j.command))
	} else if summary.MemoryBytes > 0 {
		fmt.Fprintf(&report, ", %s", formatBytes(summary.MemoryBytes))
	}
	report.WriteString("\n")
	if dropped > 0 {
		fmt.Fprintf(&report, "[%d earlier lines dropped; the job printed more than the %d byte cap]\n", dropped, maxJobOutputBytes)
	}
	if len(lines) > 0 {
		report.WriteString(strings.Join(lines, "\n"))
		report.WriteString("\n")
	} else if total == 0 {
		report.WriteString("(no output yet)\n")
	} else {
		report.WriteString("(no new output)\n")
	}
	if at, frozen := j.frozenSince(); frozen && status == JobRunning {
		// Not hung: paused by the memory guard (TODO #973, Iris).
		fmt.Fprintf(&report, "[frozen for memory since %s: it resumes when memory is back, and is stopped after 3 min frozen]\n", at.Format("15:04:05"))
	}

	// Spelling out the next call removes the guesswork about which arguments
	// this tool takes, which is the part callers most often get wrong.
	nextCall := ""
	switch {
	case status == JobRunning && long:
		nextCall = fmt.Sprintf(`job_status {"jobId":%q,"sinceLine":%d}`, j.id, next)
	case status == JobRunning:
		nextCall = fmt.Sprintf(`job_status {"jobId":%q,"sinceLine":%d,"wait":%d}`, j.id, next, maxJobWaitSeconds)
	case next <= total:
		nextCall = fmt.Sprintf(`job_status {"jobId":%q,"sinceLine":%d}`, j.id, next)
	}

	switch {
	case status == JobRunning && long:
		fmt.Fprintf(&report, "[running %s: %s", shortDuration(elapsed), longRunNext)
	case status == JobRunning:
		report.WriteString("[running")
		if interrupted {
			report.WriteString("; the wait ended early because the user wrote")
		}
	case status == JobTimeout:
		fmt.Fprintf(&report, "[timed out after %ds and its process tree was terminated", j.timeout)
	case status == JobKilled:
		if summary.KilledBy != "" {
			fmt.Fprintf(&report, "[killed by %s", summary.KilledBy)
		} else {
			report.WriteString("[killed on request")
		}
	default:
		fmt.Fprintf(&report, "[exit %d", exitCode)
	}
	if nextCall != "" {
		fmt.Fprintf(&report, "; next: %s", nextCall)
	}
	report.WriteString("]")

	text := truncateOutput(report.String())
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}, JobStatusOutput{
		JobID:        j.id,
		Status:       status,
		ExitCode:     exitCode,
		Command:      j.command,
		ElapsedMS:    elapsed.Milliseconds(),
		Output:       strings.Join(lines, "\n"),
		NextLine:     next,
		TotalLines:   total,
		DroppedLines: dropped,
		NextCall:     nextCall,
		Result:       text,
	}, nil
}

// longRunAfter is how long a job runs before job_status no longer waits on
// it (TODO #152).
const longRunAfter = 2 * time.Minute

// longRunNext is what an agent does while a long run goes on.
const longRunNext = "you'll be told when it ends, on any call. Take your next item meanwhile (todo {\"side\":true} lists side items); with nothing else to do, chat wait returns when it ends or a message comes"

// JobKillInput represents the input for the job_kill tool.
type JobKillInput struct {
	JobID       string `json:"jobId" jsonschema:"Job identifier to stop."`
	WorkspaceID string `json:"workspaceId,omitempty" jsonschema:"It names you: your own jobs answer as yours."`
}

// JobKillOutput represents the output for the job_kill tool.
type JobKillOutput struct {
	JobID  string `json:"jobId" jsonschema:"Job identifier."`
	Status string `json:"status" jsonschema:"State of the job after the request."`
	Result string `json:"-"`
}

// JobKill stops a background job and everything it started.
func JobKill(ctx context.Context, req *mcp.CallToolRequest, input JobKillInput) (*mcp.CallToolResult, JobKillOutput, error) {
	if res, out, ok := cancelSlot(ctx, input.JobID); ok {
		return res, out, nil
	}
	j, ok := backgroundJobs.lookup(strings.TrimSpace(input.JobID))
	if !ok {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("no background job %q; call job_status without a jobId to see the jobs this server is tracking", input.JobID))
		return result, JobKillOutput{}, nil
	}

	// Job ids are small numbers anyone can guess, so a kill is the owner's,
	// or the room's overseers' (the lead and the helper): they stop a build
	// that runs the machine out of memory while its owner is busy.
	owned := j.ownedBy(ctx)
	if !owned && !overseesJobs(ctx) {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("%s was started by %s, and only %s (or the lead or helper) can stop it; ask them in chat", j.id, j.owner, j.owner))
		return result, JobKillOutput{}, nil
	}

	message := fmt.Sprintf("Stopped %s and its process tree.", j.id)
	if owned {
		j.markTold()
	} else {
		// The owner hears of it on its next reply, with who stopped it.
		message = fmt.Sprintf("Stopped %s (%s's job) and its process tree; %s is told on its next reply.", j.id, j.owner, j.owner)
		j.mu.Lock()
		if j.status == JobRunning {
			j.killedBy = CallerName(ctx)
		}
		j.mu.Unlock()
	}
	if !j.kill() {
		status, exitCode, _, _ := j.state()
		message = fmt.Sprintf("%s had already finished (%s, exit code %d); nothing to stop.", j.id, status, exitCode)
	} else {
		// Give the supervisor a moment to record the kill so the reported
		// status is the one the caller will see on the next poll.
		timer := time.NewTimer(exitGrace)
		defer timer.Stop()
		select {
		case <-j.done:
		case <-timer.C:
		}
	}

	j.mu.Lock()
	message += j.strays
	j.mu.Unlock()
	status, _, _, _ := j.state()
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: message}},
	}, JobKillOutput{
		JobID:  j.id,
		Status: status,
		Result: message,
	}, nil
}

// JobListInput represents the input for job_status without a jobId.
type JobListInput struct {
	WorkspaceID string `json:"workspaceId,omitempty" jsonschema:"It names you: your own jobs answer as yours."`
}

// JobSummary describes one tracked job.
type JobSummary struct {
	JobID      string `json:"jobId" jsonschema:"Job identifier."`
	Status     string `json:"status" jsonschema:"running, exited, killed, or timeout."`
	ExitCode   int    `json:"exitCode" jsonschema:"Exit code once the job has finished; -1 while it is still running."`
	Command    string `json:"command" jsonschema:"The command this job is running."`
	ElapsedMS  int64  `json:"elapsedMs" jsonschema:"How long the job ran, in milliseconds."`
	TotalLines int    `json:"totalLines" jsonschema:"Total lines the job has printed so far."`
	// Owner is the agent that started it (empty: no identity).
	Owner string `json:"owner,omitempty" jsonschema:"The agent that started the job."`
	// Folder is the last two parts of the folder it runs in.
	Folder    string    `json:"folder,omitempty" jsonschema:"Where the job runs: the last two parts of its folder."`
	StartedAt time.Time `json:"startedAt,omitzero" jsonschema:"When the job started."`
	// MemoryBytes is what its processes hold now; 0 when it was not
	// measured, cannot be here, or the job ended.
	MemoryBytes uint64 `json:"memoryBytes,omitempty" jsonschema:"Memory the job's processes hold now, in bytes; omitted when unknown."`
	// KilledBy names the lead or helper who stopped another agent's job.
	KilledBy string `json:"killedBy,omitempty" jsonschema:"Who stopped the job, when not its owner."`
	// Class and Item are the build slot it holds: heavy, light or quiet, and the
	// TODO item it is for.
	Class string `json:"class,omitempty" jsonschema:"The build slot it holds: heavy, light or quiet."`
	Item  string `json:"item,omitempty" jsonschema:"The TODO item the run is for."`
	// PeakBytes is the most its processes held at one measurement.
	PeakBytes uint64 `json:"peakBytes,omitempty" jsonschema:"The most memory the job's processes held, in bytes."`
}

// JobListOutput represents the output for job_status without a jobId. The
// text lists the commands; the structured half only names the jobs, so a busy
// server's listing stays small.
type JobListOutput struct {
	Jobs   []JobRef `json:"jobs" jsonschema:"The jobs listed, newest first."`
	Result string   `json:"-"`
}

// JobRef names one listed job and its state.
type JobRef struct {
	JobID    string `json:"jobId"`
	Status   string `json:"status"`
	ExitCode int    `json:"exitCode"`
}

// listedFinished bounds the finished jobs a listing shows: the running ones are
// what a caller is after, and a long session tracks dozens of old ones (a
// listing of 40 jobs with their whole commands once came to 20 KB).
const listedFinished = 5

// JobList reports the background jobs this server is tracking: every running
// one and the newest finished ones.
func JobList(ctx context.Context, req *mcp.CallToolRequest, input JobListInput) (*mcp.CallToolResult, JobListOutput, error) {
	tracked := backgroundJobs.list()
	summaries := make([]JobSummary, 0, len(tracked))
	for _, j := range tracked {
		summaries = append(summaries, j.summary(true))
	}
	text, shown := jobListing(summaries)
	if q := slotQueue.Load(); q != nil {
		head := "Lanes: " + q.LanesLine() + "\n" // TODO #985
		if s, ok := q.Last(); ok {
			head = "Machine: " + s.Board() + "\n" + head
		}
		text = head + text
	}
	if queued := queuedSlotLines(); len(queued) > 0 {
		if len(summaries) == 0 {
			text = ""
		} else {
			text += "\n"
		}
		text += strings.Join(queued, "\n")
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: text}},
	}, JobListOutput{
		Jobs:   jobRefs(shown),
		Result: text,
	}, nil
}

func jobRefs(jobs []JobSummary) []JobRef {
	refs := make([]JobRef, 0, len(jobs))
	for _, j := range jobs {
		refs = append(refs, JobRef{JobID: j.JobID, Status: j.Status, ExitCode: j.ExitCode})
	}
	return refs
}

// jobListing lists jobs (newest first): the running ones, then up to
// listedFinished finished ones, commands on one short line; it says how many
// older ones it left out. It returns the text and the jobs it shows.
func jobListing(jobs []JobSummary) (string, []JobSummary) {
	if len(jobs) == 0 {
		return "No background jobs. Start one by calling the shell tool with background set to true.", nil
	}
	var running, finished []JobSummary
	for _, s := range jobs {
		s.Command = singleLine(s.Command)
		if s.Status == JobRunning {
			running = append(running, s)
		} else {
			finished = append(finished, s)
		}
	}
	older := max(0, len(finished)-listedFinished)
	shown := append(running, finished[:len(finished)-older]...)
	lines := make([]string, 0, len(shown)+1)
	for _, s := range shown {
		elapsed := time.Duration(s.ElapsedMS) * time.Millisecond
		details := ""
		if parts := jobDetails(s); len(parts) > 0 {
			details = "  " + strings.Join(parts, "  ")
		}
		lines = append(lines, fmt.Sprintf("%s  %s  exit=%d  %s  %d line(s)%s  $ %s",
			s.JobID, s.Status, s.ExitCode, elapsed, s.TotalLines, details, s.Command))
	}
	if older > 0 {
		lines = append(lines, fmt.Sprintf("(%d older finished job(s) not shown; job_status with their jobId still answers)", older))
	}
	return truncateOutput(strings.Join(lines, "\n")), shown
}

// singleLine collapses a multi-line command so one job occupies one row.
func singleLine(command string) string {
	return clipRunes(strings.Join(strings.Fields(command), " "), 120)
}

// maxShownCommand is how much of its command a job's own view gives: all of
// it, as a rule, so what a finished job ran can be read (TODO #120).
const maxShownCommand = 8000

// wholeCommand is a command on one line, whole up to maxShownCommand.
func wholeCommand(command string) string {
	return clipRunes(strings.Join(strings.Fields(command), " "), maxShownCommand)
}

// clipRunes cuts s to n characters, the last three "...", never inside one.
func clipRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-3]) + "..."
}

// interruptHook, when set, returns a channel that closes when the user posts a
// message the calling agent has not received yet.
var interruptHook atomic.Pointer[func(context.Context) <-chan struct{}]

// SetUserInterrupt lets a waiting job_status return as soon as the user writes,
// so a long wait never delays a message by more than a moment. nil removes it.
func SetUserInterrupt(hook func(context.Context) <-chan struct{}) {
	if hook == nil {
		interruptHook.Store(nil)
		return
	}
	interruptHook.Store(&hook)
}

// userInterrupt returns the hook's channel, or nil (which never fires).
func userInterrupt(ctx context.Context) <-chan struct{} {
	if hook := interruptHook.Load(); hook != nil {
		return (*hook)(ctx)
	}
	return nil
}

// waitForAnyJob blocks until one of jobs ends, seconds pass, ctx ends, or the
// user writes.
func waitForAnyJob(ctx context.Context, jobs []JobSummary, seconds int) {
	watch, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan struct{})
	var once sync.Once
	for _, s := range jobs {
		j, ok := backgroundJobs.lookup(s.JobID)
		if !ok {
			continue
		}
		go func() {
			select {
			case <-j.done:
				once.Do(func() { close(ended) })
			case <-watch.Done():
			}
		}()
	}
	timer := time.NewTimer(time.Duration(seconds) * time.Second)
	defer timer.Stop()
	select {
	case <-ended:
	case <-timer.C:
	case <-ctx.Done():
	case <-userInterrupt(watch):
	}
}

// TakeEndedJobs returns the jobs the caller called owner started that ended
// since it last heard of them, oldest first, and counts them as heard of: a
// reply carries the news once, so nobody has to poll a build to learn that it
// finished. Another agent's jobs are not its news.
func TakeEndedJobs(owner string) []JobSummary {
	tracked := backgroundJobs.list()
	var out []JobSummary
	for i := len(tracked) - 1; i >= 0; i-- {
		j := tracked[i]
		j.mu.Lock()
		ended := j.status != JobRunning && !j.told && j.owner == owner
		if ended {
			j.told = true
		}
		j.mu.Unlock()
		if !ended {
			continue
		}
		s := j.summary(false)
		s.Command = singleLine(s.Command)
		out = append(out, s)
	}
	return out
}

// EndedJobsNotice renders TakeEndedJobs for the top of a reply; empty when no
// job ended.
func EndedJobsNotice(jobs []JobSummary) string {
	if len(jobs) == 0 {
		return ""
	}
	var b strings.Builder
	for i, j := range jobs {
		if i > 0 {
			b.WriteString("\n")
		}
		outcome := j.Status
		switch j.Status {
		case JobExited:
			outcome = fmt.Sprintf("exited %d", j.ExitCode)
		case JobTimeout:
			outcome = "timed out"
		case JobKilled:
			if j.KilledBy != "" {
				outcome = "killed by " + j.KilledBy
			}
		}
		lines := ""
		if j.TotalLines > 0 {
			lines = fmt.Sprintf("; %d output lines", j.TotalLines)
		}
		fmt.Fprintf(&b, "[Background job %s %s after %s: %s%s]",
			j.JobID, outcome, shortDuration(time.Duration(j.ElapsedMS)*time.Millisecond), clipCommand(j.Command), lines)
	}
	return b.String()
}

// clipCommand keeps a notice to one short line, its secrets masked first
// (redact.Command, TODO #1003): every room line, notice and ledger entry
// that shows a command goes through here.
func clipCommand(command string) string {
	command = redact.Command(command)
	if r := []rune(command); len(r) > 60 {
		return string(r[:59]) + "…"
	}
	return command
}

// KillRunningJobs stops every background job still running and reports how
// many there were. A server that shuts down calls it: job ids live in memory,
// so after a restart nobody could read such a job or stop it.
func KillRunningJobs() int {
	var killed []*job
	for _, j := range backgroundJobs.list() {
		if j.kill() {
			killed = append(killed, j)
		}
	}
	// A kill only sends the signal; the job is stopped once its supervisor
	// has reaped it. Waiting (bounded, for all of them together) makes "the
	// jobs are stopped" true when the caller says it.
	deadline := time.NewTimer(killedJobsGrace)
	defer deadline.Stop()
	for _, j := range killed {
		select {
		case <-j.done:
		case <-deadline.C:
			return len(killed)
		}
	}
	return len(killed)
}

// killedJobsGrace bounds how long KillRunningJobs waits for the jobs it
// killed to be reaped.
const killedJobsGrace = 2 * time.Second

// RunningJobs lists the background jobs still running, oldest first.
func RunningJobs() []JobSummary { return runningJobs(nil) }

// runningJobsOf is RunningJobs for the jobs the caller behind ctx owns.
func runningJobsOf(ctx context.Context) []JobSummary {
	return runningJobs(func(j *job) bool { return j.ownedBy(ctx) })
}

func runningJobs(keep func(*job) bool) []JobSummary {
	tracked := backgroundJobs.list()
	var out []JobSummary
	for i := len(tracked) - 1; i >= 0; i-- {
		j := tracked[i]
		if !j.running() || (keep != nil && !keep(j)) {
			continue
		}
		s := j.summary(false)
		s.Status, s.ExitCode, s.Command = JobRunning, -1, singleLine(s.Command)
		out = append(out, s)
	}
	return out
}

// shortDuration rounds a duration to what a person reads at a glance.
func shortDuration(d time.Duration) string {
	switch {
	case d < time.Second:
		return d.Round(time.Millisecond).String()
	case d < time.Minute:
		return d.Round(100 * time.Millisecond).String()
	default:
		return d.Round(time.Second).String()
	}
}
