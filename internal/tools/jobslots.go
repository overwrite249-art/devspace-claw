package tools

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"mcp_coder/internal/slots"
)

// Build slots (TODO #75): a background command started with a slot (bash
// {slot: "heavy"}) waits in the server's queue until the machine has room,
// starts by itself once granted, and gives the slot back when it ends. The
// queue is the server's (SetSlotQueue); without one a slot is not waited for.

var (
	slotQueue    atomic.Pointer[slots.Queue]
	slotLead     atomic.Pointer[func(context.Context) bool]
	slotAnnounce atomic.Pointer[func(string)]
)

// SetSlotQueue is the queue slot commands wait in; nil: none.
func SetSlotQueue(q *slots.Queue) { slotQueue.Store(q) }

// SetSlotLead tells whether the caller is the lead, whose merge check goes
// first and who may ask a quiet run any time.
func SetSlotLead(isLead func(context.Context) bool) {
	if isLead == nil {
		slotLead.Store(nil)
		return
	}
	slotLead.Store(&isLead)
}

// SetSlotAnnounce posts what the queue does to the room (grants, stops, ends).
func SetSlotAnnounce(announce func(string)) {
	if announce == nil {
		slotAnnounce.Store(nil)
		return
	}
	slotAnnounce.Store(&announce)
}

func announceSlot(format string, args ...any) {
	if hook := slotAnnounce.Load(); hook != nil {
		(*hook)(fmt.Sprintf(format, args...))
	}
}

// slotAsked, set by tests, runs between the queue's answer and the
// asker's reply: the window in which another goroutine may grant the ticket.
// slotCancelling runs between a cancel's read of the ticket and the cancel.
var (
	slotAsked      func(slots.Ticket)
	slotCancelling func(slots.Ticket)
)

// slotEnvDefaults are what a slot's build gets unless its environment says
// otherwise (Circe, #46): four jobs, as the limits assume. Incremental builds
// are the command's or the repository's to choose (Zeus #3853, TODO #155).
var slotEnvDefaults = jobEnv(4)

// jobEnv is the job count n for every build the slots know: cargo, go,
// cmake --build (Ninja through kiri's build.cmd) and SLOT_JOBS for a script
// that takes a count (zig build -j$SLOT_JOBS; advisory: a step that ignores
// it is counted at its full peak, TODO #963). The server's numbers only.
func jobEnv(n int) []string {
	s := strconv.Itoa(n)
	return []string{"CARGO_BUILD_JOBS=" + s, "GOFLAGS=-p=" + s, "CMAKE_BUILD_PARALLEL_LEVEL=" + s, "SLOT_JOBS=" + s}
}

// slotEnv is slotEnvDefaults for a run of class: the first heavy run gets
// every core (Mike, TODO #155); a small one beside it four (TODO #195), a
// bigger one beside it half the cores (TODO #308).
func slotEnv(class slots.Class, beside, small bool) []string {
	if class != slots.Heavy || (beside && small) {
		return slotEnvDefaults
	}
	return jobEnv(heavyJobs(beside, small))
}

// heavyJobs is how many build jobs a heavy run gets: every core for the
// first, four for a small one beside it, half the cores (four at least) for a
// bigger one beside it.
func heavyJobs(beside, small bool) int {
	switch {
	case !beside:
		return runtime.NumCPU()
	case small:
		return 4
	}
	return max(4, runtime.NumCPU()/2)
}

// envJobCount is a build job count a command sets in its environment:
// CARGO_BUILD_JOBS, CMAKE_BUILD_PARALLEL_LEVEL, SLOT_JOBS, -p in GOFLAGS, or
// -j in kiri's KIRI_BUILD_ARGS (handed to Ninja).
var envJobCount = regexp.MustCompile(`\b(CARGO_BUILD_JOBS|CMAKE_BUILD_PARALLEL_LEVEL|SLOT_JOBS)=\d+\b|\bKIRI_BUILD_ARGS=["']?[^"'\s]*-j\s?\d+|\bGOFLAGS=("[^"]*-p=\d+[^"]*"|'[^']*-p=\d+[^']*'|\S*-p=\d+\S*)`)

// jobFlags are the flags that set a build's job count, by program: nextest's
// -j is its test threads, so only its --build-jobs is one.
var jobFlags = map[string][]string{
	"cargo":   {"-j", "--jobs"},
	"nextest": {"--build-jobs"},
	"go":      {"-p"},
	"ninja":   {"-j"},
	"cmake":   {"-j", "--parallel"},
	"zig":     {"-j"},
}

// stepWrappers are the words before a step's program (env A=b cargo ...).
var stepWrappers = map[string]bool{"export": true, "env": true, "time": true, "nice": true, "command": true, "exec": true}

// ownJobCount finds a build job count a command sets for itself, which keeps
// a heavy run from its every core: CARGO_BUILD_JOBS=4, cargo's -j 4 or
// --jobs 4, nextest's --build-jobs 4, GOFLAGS=-p=4 and go's -p 4. nextest's
// -j, make's -j and flags handed on to the tests are not (Dionysus on TODO
// #155). Empty when it sets none.
func ownJobCount(command string) string {
	if set := envJobCount.FindString(command); set != "" {
		return set
	}
	for _, sep := range []string{"&&", "||", ";", "|", "\n"} {
		command = strings.ReplaceAll(command, sep, "\x00")
	}
	for _, step := range strings.Split(command, "\x00") {
		if set := stepJobCount(strings.Fields(step)); set != "" {
			return set
		}
	}
	return ""
}

// stepJobCount is the job count flag one step of a command gives its
// program, before a "--" or -args that hands the rest to the tests.
func stepJobCount(words []string) string {
	i := 0
	for i < len(words) && (stepWrappers[words[i]] || isShellAssignment(words[i])) {
		i++
	}
	if i == len(words) {
		return ""
	}
	prog := strings.ToLower(strings.TrimSuffix(path.Base(strings.ReplaceAll(strings.Trim(words[i], `"'`), `\`, "/")), ".exe"))
	args := words[i+1:]
	if prog == "cargo" {
		// cargo [+toolchain] [flags] nextest ...
		for _, a := range args {
			if !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
				if a == "nextest" {
					prog = "nextest"
				}
				break
			}
		}
	}
	if prog == "cargo-nextest" {
		prog = "nextest"
	}
	flags := jobFlags[prog]
	for k, a := range args {
		if a == "--" || a == "-args" {
			break
		}
		for _, f := range flags {
			if a == f && k+1 < len(args) && isCount(args[k+1]) {
				return a + " " + args[k+1]
			}
			if v, ok := strings.CutPrefix(a, f+"="); ok && isCount(v) {
				return a
			}
			if v, ok := strings.CutPrefix(a, f); ok && f == "-j" && isCount(v) {
				return a // -j8
			}
		}
	}
	return ""
}

// isCount is a job count's value: digits.
func isCount(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// isShellAssignment is a shell variable's assignment: NAME=value.
func isShellAssignment(w string) bool {
	name, _, ok := strings.Cut(w, "=")
	if !ok || name == "" {
		return false
	}
	for i, c := range name {
		if c != '_' && !unicode.IsLetter(c) && (i == 0 || !unicode.IsDigit(c)) {
			return false
		}
	}
	return true
}

// jobCountHint tells the asker of a heavy run whose command sets its own job
// count that it would get every core without it; empty otherwise.
func jobCountHint(class slots.Class, command string) string {
	if class != slots.Heavy {
		return ""
	}
	if set := ownJobCount(command); set != "" {
		return fmt.Sprintf(" Your command sets its own job count (%s): a heavy run gets all %d cores when it leaves that out.", strings.TrimSpace(set), runtime.NumCPU())
	}
	return ""
}

// withDefaults adds each NAME=value of defaults that env does not set.
func withDefaults(env, defaults []string) []string {
	set := map[string]bool{}
	for _, e := range env {
		if name, _, ok := strings.Cut(e, "="); ok {
			set[envKey(name)] = true
		}
	}
	out := append([]string(nil), env...)
	for _, d := range defaults {
		if name, _, _ := strings.Cut(d, "="); !set[envKey(name)] {
			out = append(out, d)
		}
	}
	return out
}

func envKey(name string) string {
	if runtimeIsCaseless {
		return strings.ToUpper(name)
	}
	return name
}

// SeedOwner owns the seed builds the server runs (TODO #154): no agent's
// name holds a ':'. Its heavy run has the lowest priority: any other heavy
// ask stops it (yieldSeedRuns), and the seed rebuilds later.
const SeedOwner = "server:seed"

// StartSlotCommand runs command in cwd through the queue as owner, as bash
// {slot} would: the job's or the queued slot's id (TODO #154).
func StartSlotCommand(owner, cwd, command string, class slots.Class, item string, timeout int) (string, error) {
	return StartSlotCommandFor(context.Background(), owner, cwd, command, class, item, timeout)
}

// StartSlotCommandFor is StartSlotCommand for a tool call: its caller is
// the one asking, so the lead's merge check (item merge) goes first, as the
// lead's bash {slot} would (TODO #866).
func StartSlotCommandFor(ctx context.Context, owner, cwd, command string, class slots.Class, item string, timeout int) (string, error) {
	res, out, err := startSlotBash(ctx, owner, cwd, currentShell(), BashInput{Command: command, Slot: string(class), Item: item, Timeout: timeout}, class)
	if err != nil {
		return "", err
	}
	if res != nil && res.IsError {
		return "", errors.New(toolErrorText(res))
	}
	return out.JobID, nil
}

// toolErrorText is a failed tool result's text.
func toolErrorText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, t.Text)
		}
	}
	return strings.Join(parts, " ")
}

// JobState is where a job or slot (job_N, slot_N) is: queued, running, or
// how it ended with its exit code; false when nothing of that name is known.
func JobState(id string) (status string, exitCode int, ok bool) {
	id = strings.TrimSpace(id)
	if t, held := slotTicket(id); held {
		if t.State == slots.Queued || t.JobID == "" {
			return string(slots.Queued), -1, true
		}
		id = t.JobID
	} else if what, ended := slotEnd(id); ended {
		ran, _, found := strings.Cut(strings.TrimPrefix(what, "ran as "), ";")
		if !found || !strings.HasPrefix(ran, "job_") {
			return "cancelled", -1, true
		}
		id = ran
	}
	j, found := backgroundJobs.lookup(id)
	if !found {
		return "", 0, false
	}
	status, exitCode, _, _ = j.state()
	return status, exitCode, true
}

// yieldSeedRuns stops the seed builds that hold a heavy slot when someone
// else asks for one: a seed is a warm cache, worth less than any agent's
// run, and resumes later where it stopped (Zeus #4046, TODO #154).
func yieldSeedRuns(asker string) {
	for _, j := range backgroundJobs.list() {
		j.mu.Lock()
		seed := j.owner == SeedOwner && j.slot != 0 && j.class == string(slots.Heavy) && j.status == JobRunning
		if seed {
			j.killedBy = SeedYieldPrefix + slotName(asker) + " asked for a heavy slot"
		}
		j.mu.Unlock()
		if seed && j.kill() {
			announceSlot("The seed rebuild %s yields to %s's heavy run; it resumes when no heavy run waits.", j.id, slotName(asker))
		}
	}
}

// SeedYieldPrefix starts the killedBy of a seed run that yielded to an
// agent's heavy ask: such a seed builds again; one stopped by a person
// waits for main to move (TODO #225).
const SeedYieldPrefix = "the queue: "

// SeedOffPrefix starts the killedBy of a seed run the lead's seeds-off
// switch stopped: the switch alone keeps it from starting, so seeds on
// builds it again (Orpheus F1, TODO #238).
const SeedOffPrefix = "seeds off: "

// JobKilledBy is who or what stopped a job or slot (job_N, slot_N) that its
// owner did not stop: the lead's or helper's name, the queue (a seed's yield,
// SeedYieldPrefix), the low-memory rule; empty otherwise or when unknown.
func JobKilledBy(id string) string {
	id = strings.TrimSpace(id)
	if t, held := slotTicket(id); held {
		id = t.JobID
	} else if what, ended := slotEnd(id); ended {
		ran, _, _ := strings.Cut(strings.TrimPrefix(what, "ran as "), ";")
		if !strings.HasPrefix(ran, "job_") {
			return strings.TrimPrefix(what, "was cancelled by ")
		}
		id = ran
	}
	j, found := backgroundJobs.lookup(id)
	if !found {
		return ""
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.killedBy
}

// StopSeedRuns stops every seed run, queued or running, for by (the lead
// turning seeds off, TODO #225): queued ones are cancelled, running ones
// killed, each marked SeedOffPrefix + by. It returns how many it stopped.
func StopSeedRuns(by string) int {
	by = SeedOffPrefix + slotName(by)
	n := 0
	if q := slotQueue.Load(); q != nil {
		for _, t := range q.Tickets() {
			if t.Agent != SeedOwner || t.State != slots.Queued {
				continue
			}
			if _, cancelled := q.Cancel(t.ID); cancelled {
				noteSlotEnd(t.ID, "was cancelled by "+by)
				n++
			}
		}
	}
	for _, j := range backgroundJobs.list() {
		j.mu.Lock()
		seed := j.owner == SeedOwner && j.status == JobRunning
		if seed {
			j.killedBy = by
		}
		j.mu.Unlock()
		if seed && j.kill() {
			n++
		}
	}
	return n
}

// besideNote says a heavy run runs beside the one going, or a light one is
// short, and how long it waited, for its start and the room; empty when
// none applies (TODO #195, #231).
func besideNote(t slots.Ticket) string {
	note := ""
	switch {
	case t.Lane == "merge":
		// one merge lane per repository; two checks at once take half the cores each (TODO #1287)
		lane := "the merge lane"
		if repo := slots.RepoOf(t.Worktree); repo != "" {
			lane = repo + "'s merge lane"
		}
		if t.Beside {
			note = fmt.Sprintf(" in %s, with half the cores (%d jobs) beside another repository's check", lane, heavyJobs(true, false))
		} else {
			note = fmt.Sprintf(" in %s, with every core (%d jobs)", lane, heavyJobs(false, false)) // TODO #996
		}
	case t.Lane != "" && t.Beside:
		note = fmt.Sprintf(" in build lane %s, with half the cores (%d jobs)", strings.TrimPrefix(t.Lane, "build "), heavyJobs(true, false))
	case t.Lane != "":
		note = fmt.Sprintf(" in build lane %s, with every core (%d jobs)", strings.TrimPrefix(t.Lane, "build "), heavyJobs(false, false))
	case t.Beside && t.Short:
		// Predicted short (TODO #894): it passed the long ones waiting.
		note = fmt.Sprintf(" beside the running heavy run as a short one, with %d jobs", heavyJobs(true, t.Small))
	case t.Beside:
		note = fmt.Sprintf(" beside the running heavy run, with %d jobs", heavyJobs(true, t.Small))
	case t.Short:
		note = " (a short run, outside the light places)"
	}
	return note + waitedNote(t)
}

// waitedNote says how long a run waited for its slot, so the slot history
// in the room tells waits from grants (TODO #231); empty under 5 s.
func waitedNote(t slots.Ticket) string {
	if w := t.Waited(); w >= 5*time.Second {
		return " after waiting " + shortDuration(w.Round(time.Second))
	}
	return ""
}

// slotPrefix names a queued slot where a job id goes (job_status, job_kill).
const slotPrefix = "slot_"

// slotName is how an agent's name shows in the room: on one line whatever
// it holds (TODO #99).
func slotName(owner string) string {
	return strings.ReplaceAll(singleLine(strings.TrimPrefix(owner, ClientPrefix)), "`", "'")
}

// startSlotBash queues a background command for a slot of class, or starts
// it at once when the slot is free.
func startSlotBash(ctx context.Context, owner, cwd string, sel shellSelection, input BashInput, class slots.Class) (*mcp.CallToolResult, BashOutput, error) {
	q := slotQueue.Load()
	if q == nil {
		return startBackgroundBash(owner, cwd, sel, input)
	}
	lead := false
	if hook := slotLead.Load(); hook != nil {
		lead = (*hook)(ctx)
	}
	item, err := cleanItem(input.Item)
	if err == nil && item == mergeItem && !lead {
		err = errors.New("item merge is the lead's merge check, which goes first; give your TODO item's number, such as #75")
	}
	if err != nil {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, BashOutput{}, nil
	}
	if class == slots.Quiet {
		// A quiet run holds the whole machine: only an agent that joined
		// the chat may ask one, an hour apart, the agents' one at a time and
		// QuietGap after the last one ended, the lead any time (Zeus,
		// Apollo F18, N2 on #710; TODO #121, #730).
		why := ""
		if !lead && !joinedCaller(ctx) {
			why = "a quiet slot holds the whole machine, so only an agent that joined the chat (its key passed as as) or the lead may ask one"
		} else {
			why = q.TakeQuietTurn(owner, lead)
		}
		if why != "" {
			result := &mcp.CallToolResult{}
			result.SetError(errors.New(why))
			return result, BashOutput{}, nil
		}
	}
	req := slots.Request{Agent: owner, Item: item, Class: class,
		Worktree: singleLine(shortFolder(cwd)), Command: wholeCommand(input.Command), Lead: item == mergeItem, Seed: owner == SeedOwner,
		ByLead: lead}
	req.Declared = hintsFor(cwd).Declare(req.Command) // TODO #960
	// Its peaks at half the jobs beside another are learned apart only when
	// every step takes the slot's count and it sets none (TODO #963).
	req.JobsFollow = slots.FollowsSlotJobs(req.Command) && ownJobCount(input.Command) == ""
	byHints := ""
	if class == slots.Heavy && q.RunsLight(req) {
		// Its declaration says light, and its learned runs agree (Iris on #960).
		class, req.Class, req.AskedHeavy = slots.Light, slots.Light, true
		byHints = fmt.Sprintf(" (asked heavy; it runs light: %s says so and its runs here peaked low)", req.Declared.Path)
	}
	timeout := normalizeJobTimeout(input.Timeout)
	alone := ""
	if class == slots.Quiet {
		// A quiet run holds the whole machine, so it is capped (TODO #108).
		if limit := int(q.Rules().QuietFor / time.Second); limit > 0 && timeout > limit {
			timeout = limit
		}
		alone = fmt.Sprintf("; nothing else starts until it ends (at most %s)", shortDuration(time.Duration(timeout)*time.Second))
	}
	// The asker's view, guarded: a grant may run start on another
	// goroutine (a job's end, the sampler) before the asker has replied; a
	// start that ran before the reply counts as started now (TODO #86).
	var view struct {
		sync.Mutex
		asking     bool
		startedNow *job
		startErr   error
	}
	view.asking = true
	start := func(t slots.Ticket) {
		j, err := backgroundJobs.startWith(withDefaults(commandEnv(), slotEnv(class, t.Beside, t.Small)), owner, cwd, sel.shell.Path, sel.shell.Path,
			shellArgs(sel.shell, input.Command), input.Command, timeout, func(j *job) {
				j.mu.Lock()
				j.slot, j.slotQueue, j.class, j.item, j.beside = t.ID, q, string(class), req.Item, t.Beside
				j.mu.Unlock()
			})
		if err != nil {
			q.Release(t.ID)
			view.Lock()
			inline := view.asking
			if inline {
				view.startErr = err
			}
			view.Unlock()
			if !inline {
				announceSlot("%s's %s slot #%d was granted, but the command failed to start: %v", slotName(owner), class, t.ID, err)
			}
			return
		}
		q.Attach(t.ID, j.id)
		noteSlotEnd(t.ID, "ran as "+j.id+"; follow that job: job_status {\"jobId\":\""+j.id+"\"}")
		outside := ""
		if n := q.Unclaimed(); class == slots.Quiet && n > 0 {
			// The queue cannot end them; the timing is the prober's to judge (TODO #112).
			outside = fmt.Sprintf("; %d build(s) outside the queue still run", n)
		}
		announceSlot("%s %s slot #%d%s%s: %s started in %s: %s%s%s", slotName(owner), class, t.ID, itemSuffix(req.Item), besideNote(t), j.id, codeSpan(req.Worktree), codeSpan(clipCommand(req.Command)), alone, outside)
		view.Lock()
		if view.asking {
			view.startedNow = j
		}
		view.Unlock()
	}
	ticket, why := q.Ask(req, start)
	if ticket.State == slots.Queued && class == slots.Heavy && owner != SeedOwner {
		yieldSeedRuns(owner)
		if now, ok := q.Ticket(ticket.ID); ok && now.State == slots.Granted {
			ticket, why = now, ""
		}
	}
	if slotAsked != nil {
		slotAsked(ticket)
	}
	view.Lock()
	view.asking = false
	startedNow, startErr := view.startedNow, view.startErr
	view.Unlock()
	if startErr != nil {
		result := &mcp.CallToolResult{}
		result.SetError(fmt.Errorf("command failed to start: %v", startErr))
		return result, BashOutput{}, nil
	}
	if startedNow != nil {
		report := fmt.Sprintf("Started %s in %s slot #%d (timeout %ds); the slot is freed when it ends. Next: job_status {\"jobId\":%q,\"wait\":%d}.",
			startedNow.id, class, ticket.ID, timeout, startedNow.id, maxJobWaitSeconds)
		if class == slots.Heavy {
			// A heavy run is long: no waits on it (TODO #152).
			report = fmt.Sprintf("Started %s in heavy slot #%d%s (timeout %ds); the slot is freed when it ends. You'll be told when it ends, on any call: take your next item meanwhile (todo {\"side\":true} lists side items); job_status {\"jobId\":%q} shows its output.",
				startedNow.id, ticket.ID, besideNote(ticket), timeout, startedNow.id)
		}
		report += byHints + jobCountHint(class, input.Command)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: report}}},
			BashOutput{Result: report, JobID: startedNow.id, Status: JobRunning}, nil
	}
	id := slotPrefix + strconv.Itoa(ticket.ID)
	if when := q.Expect(ticket.ID); when != "" {
		why += "; " + when // so the agent takes a side item that fits (TODO #202)
	}
	if predicted := q.Predicted(ticket.ID); predicted != "" {
		why += "; " + predicted // TODO #894
	}
	report := fmt.Sprintf("Queued as %s (%s): %s. It starts by itself once granted, announced in the chat, and you'll be told when it ends: take your next item meanwhile (todo {\"side\":true} lists side items). job_status {\"jobId\":%q} shows its place, job_kill {\"jobId\":%q} cancels it.",
		id, class, why, id, id) + byHints + jobCountHint(class, input.Command)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: report}}},
		BashOutput{Result: report, JobID: id, Status: string(slots.Queued)}, nil
}

// joinedCaller reports whether the caller joined the chat: its calls carry
// its name, not a client's (ClientPrefix).
func joinedCaller(ctx context.Context) bool {
	id := CallerID(ctx)
	return id != "" && !strings.HasPrefix(id, ClientPrefix)
}

func itemSuffix(item string) string {
	if item == "" {
		return ""
	}
	return " for " + item
}

// releaseJobSlot gives a finished job's slot back.
func releaseJobSlot(j *job, status string, exitCode int) {
	j.mu.Lock()
	id, class, q, peak, commitPeak := j.slot, j.class, j.slotQueue, j.peak, j.commitPeak
	j.slot = 0
	j.mu.Unlock()
	if _, frozen := j.frozenSince(); frozen {
		// It ended frozen (killed, or its last process went): no freeze left (TODO #973).
		frozenJobs.Lock()
		delete(frozenJobs.at, j)
		delete(frozenJobs.pids, j)
		frozenJobs.Unlock()
		if q != nil && id != 0 {
			q.Thaw(id)
		}
	}
	if id == 0 || q == nil {
		return
	}
	byLead, missed := false, ""
	if t, ok := q.Ticket(id); ok {
		byLead = t.ByLead
		if limit := q.Rules().ShortHeavyRun; t.Short && t.Class == slots.Heavy && limit > 0 && j.elapsed() > 3*limit {
			// It started beside as a short one and was not: the room sees it, and the run time just learned
			// moves its worktree's median (Iris on TODO #894).
			missed = "; it was predicted short and ran longer"
		}
		// What it reached is its command's peak for a third heavy grant;
		// a stopped or failed run's only a floor (TODO #109), and so is one
		// that ended far sooner than its runs here (a broken build whose
		// chain exits 0) until another agrees (TODO #962).
		whole := status == JobExited && exitCode == 0
		if whole && !q.WentTheDistance(t.Request, j.elapsed()) {
			whole = false
			missed += "; it ended far sooner than its runs here, so its time counts only if the next run agrees"
		}
		q.Learn(t.Request, peak, whole)
		q.LearnCommit(t.Request, commitPeak, whole) // none where unmeasured (TODO #1378)
		if whole {
			q.Ran(t.Request, j.elapsed()) // its run time, for the next one's wait (TODO #202)
		}
	}
	q.Release(id)
	outcome := status
	if status == JobExited {
		outcome = fmt.Sprintf("exited %d", exitCode)
	}
	next := ""
	if at := q.NextQuietAt(); class == string(slots.Quiet) && !byLead && !at.IsZero() {
		// The agents' quiet runs go QuietGap apart: the room hears when the next may be asked, at the end of
		// an agent's (the lead's does not start the gap; Athena's nit, TODO #730).
		next = "; the next agent's quiet run may be asked at " + at.Format("15:04")
	}
	announceSlot("%s's %s slot #%d is free: %s %s after %s%s%s", slotName(j.owner), class, id, j.id, outcome, shortDuration(j.elapsed()), missed, next)
}

// SlotGivenUp tells the room, and the slot's name, that a quiet slot was
// given up: the machine did not empty for it in time (TODO #112).
func SlotGivenUp(t slots.Ticket, why string) {
	waited := shortDuration(time.Since(t.Asked))
	noteSlotEnd(t.ID, "was given up after waiting "+waited+" for the machine to empty ("+why+")")
	announceSlot("%s's %s slot #%d%s was given up after waiting %s for the machine to empty: %s. Ask again when the board is emptier.", slotName(t.Agent), t.Class, t.ID, itemSuffix(t.Item), waited, why)
}

// SlotNext tells the room that a waiting quiet slot is next: it waited the
// queue's QuietPass for the machine to empty, so no new run but a short one
// starts before it (TODO #710).
func SlotNext(t slots.Ticket, why string) {
	announceSlot("%s's %s slot #%d%s is next: it has waited %s for the machine to empty, so no new light or heavy run starts until it has run (short ones still pass while longer ones run; %s).", slotName(t.Agent), t.Class, t.ID, itemSuffix(t.Item), shortDuration(time.Since(t.Asked)), why)
}

// StopHungriestJob is the low-memory rule's stop: of the agents' running
// jobs, in a slot or not, it stops the one holding the most memory now that
// is not the lead's merge check (item merge, its owner one isLead claims for
// the lead: its other runs are stopped like anyone's; Apollo, TODO #197);
// of those within a tenth of the most
// (three test links of about 3.7 GB), the newest, which has done the least
// work (Circe, TODO #110). Only jobs this server started are
// candidates: never the server, nor the user's own programs. The job is not
// restarted (it may not be safe to run twice); its owner's next slot ask goes
// first (Bump). False when no job could be chosen.
func StopHungriestJob(isLead func(owner string) bool) (JobSummary, bool) {
	summary, _, ok := stopHungriest(isLead)
	return summary, ok
}

// stopHungriest is StopHungriestJob with the job it stopped.
func stopHungriest(isLead func(owner string) bool) (JobSummary, *job, bool) {
	victim := hungriest(isLead)
	if victim == nil {
		return JobSummary{}, nil, false
	}
	victim.mu.Lock()
	if victim.status == JobRunning {
		victim.killedBy = "the low-memory rule"
	}
	q := victim.slotQueue
	victim.mu.Unlock()
	summary := victim.summary(false)
	if !victim.kill() {
		return JobSummary{}, nil, false
	}
	if q == nil {
		q = slotQueue.Load()
	}
	if q != nil {
		q.Bump(victim.owner)
	}
	return summary, victim, true
}

// hungriest is the job the low-memory rule stops (StopHungriestJob), a
// frozen one never (it holds no growing memory: TODO #973); nil when none.
func hungriest(isLead func(owner string) bool) *job {
	type candidate struct {
		j       *job
		mem     uint64
		started time.Time
	}
	// A run beside the heavy one joined on its learned peak: it goes
	// first, and the run it joined keeps going (TODO #195).
	var candidates, beside []candidate
	var most, mostBeside uint64
	for _, j := range backgroundJobs.list() {
		j.measure()
		j.mu.Lock()
		mem, running, owner, started, joined, item := j.mem, j.status == JobRunning, j.owner, j.startedAt, j.beside, j.item
		j.mu.Unlock()
		merge := item == mergeItem && (isLead == nil || isLead(owner))
		if !running || merge || mem == 0 {
			continue
		}
		if _, frozen := j.frozenSince(); frozen {
			continue
		}
		if joined {
			beside = append(beside, candidate{j, mem, started})
			mostBeside = max(mostBeside, mem)
			continue
		}
		candidates = append(candidates, candidate{j, mem, started})
		most = max(most, mem)
	}
	if len(beside) > 0 {
		candidates, most = beside, mostBeside
	}
	var victim *job
	var newest time.Time
	for _, c := range candidates {
		if c.mem*10 >= most*9 && (victim == nil || c.started.After(newest)) {
			victim, newest = c.j, c.started
		}
	}
	return victim
}

// mergeItem is the item of the lead's merge check, the one run that goes
// first; the lead's other runs queue in order (Zeus #4573, TODO #197).
const mergeItem = "merge"

// cleanItem is a slot's TODO item as the room shows it: "#75" (or "75"), or
// merge; anything else, which goes into every agent's replies, is refused.
func cleanItem(item string) (string, error) {
	if strings.EqualFold(strings.TrimSpace(item), mergeItem) {
		return mergeItem, nil
	}
	item = strings.TrimPrefix(strings.TrimSpace(item), "#")
	if item == "" {
		return "", nil
	}
	if len(item) > 6 || strings.Trim(item, "0123456789") != "" {
		return "", fmt.Errorf("item %q: give the TODO item's number, such as #75", item)
	}
	return "#" + item, nil
}

// codeSpan quotes agent text (a command, a folder) for the room, where it
// must not read as markup or as a line of its own.
func codeSpan(text string) string {
	return "`" + strings.ReplaceAll(singleLine(text), "`", "'") + "`"
}

// SlotJobRoots are the pids of the running slot jobs' shells: a build in one
// of their trees is the queue's own; any other, a plain background job's
// too, is unclaimed and counted as such (TODO #97).
func SlotJobRoots() []int {
	var out []int
	for _, j := range backgroundJobs.list() {
		j.mu.Lock()
		inSlot := j.slot != 0
		j.mu.Unlock()
		if inSlot && j.running() && j.cmd != nil && j.cmd.Process != nil {
			out = append(out, j.cmd.Process.Pid)
		}
	}
	return out
}

// SlotJobs are the running slot jobs as the unclaimed-build scan sees them:
// shell, start, command and folder, so a build whose parent links broke is
// still matched to its job (TODO #135).
func SlotJobs() []slots.SlotJob {
	var out []slots.SlotJob
	for _, j := range backgroundJobs.list() {
		j.mu.Lock()
		inSlot, started := j.slot != 0, j.startedAt
		j.mu.Unlock()
		if inSlot && j.running() && j.cmd != nil && j.cmd.Process != nil {
			out = append(out, slots.SlotJob{Root: j.cmd.Process.Pid, Start: started, Command: j.command, Folder: j.cwd, Members: jobMembers(j.cmd)})
		}
	}
	return out
}

// slotTicket finds a queued or granted slot by its "slot_N" name.
func slotTicket(name string) (slots.Ticket, bool) {
	q := slotQueue.Load()
	rest, ok := strings.CutPrefix(strings.TrimSpace(name), slotPrefix)
	if q == nil || !ok {
		return slots.Ticket{}, false
	}
	id, err := strconv.Atoi(rest)
	if err != nil {
		return slots.Ticket{}, false
	}
	return q.Ticket(id)
}

// slotEnds says what became of slots no longer in the queue (ran as a
// job, cancelled), so their names still answer (TODO #105); the newest
// maxSlotEnds are kept.
var slotEnds = struct {
	sync.Mutex
	what  map[int]string
	order []int
}{what: map[int]string{}}

const maxSlotEnds = 256

func noteSlotEnd(id int, what string) {
	slotEnds.Lock()
	defer slotEnds.Unlock()
	if _, ok := slotEnds.what[id]; !ok {
		slotEnds.order = append(slotEnds.order, id)
	}
	slotEnds.what[id] = what
	for len(slotEnds.order) > maxSlotEnds {
		delete(slotEnds.what, slotEnds.order[0])
		slotEnds.order = slotEnds.order[1:]
	}
}

func slotEnd(name string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(name), slotPrefix)
	if !ok {
		return "", false
	}
	id, err := strconv.Atoi(rest)
	if err != nil {
		return "", false
	}
	slotEnds.Lock()
	defer slotEnds.Unlock()
	what, ok := slotEnds.what[id]
	return what, ok
}

// slotStatus answers job_status for a "slot_N" name.
func slotStatus(name string) (*mcp.CallToolResult, JobStatusOutput, bool) {
	t, ok := slotTicket(name)
	if !ok {
		what, ended := slotEnd(name)
		if !ended {
			return nil, JobStatusOutput{}, false
		}
		text := fmt.Sprintf("%s is no longer in the queue: it %s.", strings.TrimSpace(name), what)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}},
			JobStatusOutput{Status: "done", ExitCode: -1, Result: text}, true
	}
	var text string
	if t.State == slots.Granted {
		text = fmt.Sprintf("%s is granted: it runs as %s; follow that job.", name, t.JobID)
	} else {
		why := slotQueue.Load().WhyWhen(t.ID)
		text = fmt.Sprintf("%s queued for %s (%s%s, %s's): %s.\n$ %s", name, time.Since(t.Asked).Round(time.Second), t.Class, itemSuffix(t.Item), slotName(t.Agent), why, t.Command)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}},
		JobStatusOutput{JobID: t.JobID, Status: string(t.State), ExitCode: -1, Result: text}, true
}

// cancelSlot answers job_kill for a "slot_N" name: its owner, the lead or the
// helper takes a queued slot back.
func cancelSlot(ctx context.Context, name string) (*mcp.CallToolResult, JobKillOutput, bool) {
	t, ok := slotTicket(name)
	if !ok {
		return nil, JobKillOutput{}, false
	}
	fail := func(err error) (*mcp.CallToolResult, JobKillOutput, bool) {
		result := &mcp.CallToolResult{}
		result.SetError(err)
		return result, JobKillOutput{}, true
	}
	if t.State == slots.Granted {
		return fail(fmt.Errorf("%s runs as %s: stop that job with job_kill {\"jobId\":%q}", name, t.JobID, t.JobID))
	}
	if t.Agent != CallerID(ctx) && !overseesJobs(ctx) {
		return fail(fmt.Errorf("%s is %s's, and only %s (or the lead or helper) can cancel it", name, slotName(t.Agent), slotName(t.Agent)))
	}
	if slotCancelling != nil {
		slotCancelling(t)
	}
	// Only a ticket still queued is taken back: one granted since it was
	// read above runs, and its slot stays its job's (TODO #119).
	if now, cancelled := slotQueue.Load().Cancel(t.ID); !cancelled {
		if now.JobID == "" {
			return fail(fmt.Errorf("%s was granted just now and its job is starting: job_status {\"jobId\":%q} names it; stop that job with job_kill", name, name))
		}
		return fail(fmt.Errorf("%s was granted just now and runs as %s: stop that job with job_kill {\"jobId\":%q}", name, now.JobID, now.JobID))
	}
	noteSlotEnd(t.ID, "was cancelled by "+slotName(CallerID(ctx)))
	text := fmt.Sprintf("Cancelled %s; it will not start.", name)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}},
		JobKillOutput{JobID: name, Status: "cancelled", Result: text}, true
}

// QueuedSlots are the slots still waiting for their grant, for presence
// (TODO #151).
func QueuedSlots() []slots.Ticket {
	q := slotQueue.Load()
	if q == nil {
		return nil
	}
	var out []slots.Ticket
	for _, t := range q.Tickets() {
		if t.State == slots.Queued {
			out = append(out, t)
		}
	}
	return out
}

// queuedSlotLines lists the waiting slots for job_status without a jobId.
func queuedSlotLines() []string {
	q := slotQueue.Load()
	if q == nil {
		return nil
	}
	var lines []string
	for _, t := range q.Tickets() {
		if t.State != slots.Queued {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s%d  queued  %s%s  %s  in %s  waiting %s: %s  $ %s",
			slotPrefix, t.ID, t.Class, itemSuffix(t.Item), slotName(t.Agent), t.Worktree,
			time.Since(t.Asked).Round(time.Second), q.WhyWhen(t.ID), singleLine(t.Command)))
	}
	return lines
}
