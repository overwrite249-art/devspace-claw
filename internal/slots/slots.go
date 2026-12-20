// Package slots is the server's build queue (TODO #75): agents ask for a heavy
// or a light slot before a build or a test run, and the server grants it by the
// class limits and the machine's live free memory, commit charge and disk, so
// that several agents' builds never run the machine out of memory or disk. A
// slot belongs to the background job it runs and is freed when that job ends.
package slots

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
)

// Class is how much of the machine a run takes.
type Class string

// The classes: a heavy run links or tests a big binary, runs a workspace-wide
// lint or a release build; a light one is a small crate, a Go test, a render;
// a quiet one is a timing probe, which needs the machine to itself: it waits
// for every run to end and nothing starts while it runs (TODO #108).
const (
	Heavy Class = "heavy"
	Light Class = "light"
	Quiet Class = "quiet"
)

// ParseClass reads a class as an agent writes it.
func ParseClass(s string) (Class, error) {
	switch Class(strings.ToLower(strings.TrimSpace(s))) {
	case Heavy:
		return Heavy, nil
	case Light:
		return Light, nil
	case Quiet:
		return Quiet, nil
	}
	return "", fmt.Errorf("slot %q: use heavy (links or tests a big binary, workspace lint, release build), light (one small crate, go test, a render) or quiet (a timing probe, which runs alone)", s)
}

// MB is a mebibyte, the unit the rules are written in.
const MB = 1 << 20

// GB is a gibibyte.
const GB = 1 << 30

// Rules are the limits a grant is checked against (Circe's slot rules, #46).
type Rules struct {
	MaxHeavy, MaxLight int
	// PlainLight is how many light runs memory's LightFree alone admits;
	// each one past it, up to MaxLight, also needs room for its learned
	// peak (UnknownLightPeak with none) and what the running runs may still
	// take, LightFree left over: three light runs held the slots most of a
	// session while half the machine's memory and cores sat idle (TODO
	// #231). 0: MaxLight alone.
	PlainLight       int
	UnknownLightPeak uint64
	// UnknownHeavyPeak is what a running heavy run with no learned peak
	// counts at for a light run past PlainLight: refusing held lights 4-6
	// whenever a new heavy command ran (Zeus on TODO #250); Neiro's gates
	// peak at 7-10 GB.
	UnknownHeavyPeak uint64
	// LightCPU holds the light runs past PlainLight while the machine's
	// recent CPU (the mean of the last cpuSamples samples) is at it or
	// over (0: never): memory may have room while every core is busy, and
	// more compilers then only slow every run (Iris, Zeus on TODO #250).
	LightCPU float64
	// HeavyCPU holds a heavy run past the first place (the second place, the
	// third by memory) while the recent CPU is at it or over (0: never):
	// builds always run CPU-hot, so at 85 % it held every second build and
	// serialized the queue (Mike, Zeus #28820 on TODO #939). The memory,
	// commit and KillFree rules still guard. SetHeavyCPU changes it live.
	HeavyCPU float64
	// ThirdHeavyCPU holds the third heavy run (MaxHeavyByMemory) while the
	// recent CPU is at it or over (0: never): three compilers on these
	// cores mostly stretch all three and the light runs behind them (Hestia
	// on d656bbc). The lower (stricter) of it and HeavyCPU when both are set.
	ThirdHeavyCPU float64
	// ShortRun and ShortPeak make a light run short: its learned run time
	// at most ShortRun and its learned peak at most ShortPeak (0: none). A
	// short run (go vet, gofmt, a git step) takes no light place and passes
	// the light runs waiting: half of all light runs took under 30 s and
	// waited behind 5-minute builds (TODO #231).
	ShortRun  time.Duration
	ShortPeak uint64
	// ShortHeavyRun makes a heavy run short: its predicted run time (its
	// worktree's last runs of the command, else the command's) at most this
	// (0: none). One short heavy run at a time passes the heavy runs waiting
	// and starts beside the ones going when the learned peaks leave
	// SecondHeavyLeft free; the busy-CPU rule does not hold it: a
	// ccache-incremental build of seconds waited 25 min behind 5-minute
	// builds (Mike #24636, TODO #894; backfill.go).
	ShortHeavyRun time.Duration
	// ThirdHeavy lets one heavy run past MaxHeavy while free memory is above
	// ThirdHeavyFree (0: never), and only when the running heavy runs and
	// it, at their learned peaks, leave ThirdHeavyLeft free (TODO #109).
	ThirdHeavyFree uint64
	ThirdHeavyLeft uint64
	// SmallHeavyPeak lets a heavy run whose learned peak is at most this
	// (0: none) run beside the MaxHeavy ones, past them by one, when they at
	// their learned peaks and it at its own leave ThirdHeavyLeft free: a
	// Sayumi gate or a go test need not wait for an 11 GB Neiro gate (Zeus
	// #4541, TODO #195).
	SmallHeavyPeak uint64
	// SecondHeavyLeft lets any heavy run, not only a small one, take the
	// place past MaxHeavy (0: never) when it at its learned peak
	// (UnknownHeavyPeak with none) and the running runs at theirs, as for a
	// light run past PlainLight, leave SecondHeavyLeft free: with one heavy
	// place, agents waited 10-30 min behind a gate while a Neiro test run
	// and a Sayumi gate fit together (Zeus, TODO #308).
	SecondHeavyLeft uint64
	// OwnHeavyLeft is SecondHeavyLeft for a newcomer counted at its own
	// worktree's last runs (not a folder's estimate, an unknown or a fresh
	// build, where the 4-5 GB surprises come from): 3000 MB made today's
	// replay wait 4h03 against 2h42 at 2000 (Zeus, Iris on TODO #939). 0:
	// SecondHeavyLeft for all. Since TODO #963 (Mike #29544: the margin 3000
	// → 2000) also for a count from its folder's runs of its kinds, but for a
	// fresh build (clean, --fresh), where the 4-5 GB surprises are (Iris).
	OwnHeavyLeft uint64
	// MaxHeavyByMemory is how many heavy runs may run at once when their
	// peaks fit (0 or MaxHeavy+1 or less: the two places alone). Each one
	// past the first two needs what a second needs (SecondHeavyLeft left
	// over at the peaks, the CPU not busy), a known peak for it and every
	// run going, and MoreHeavyGap since the last heavy grant: 8 warm builds
	// of ~1 GB queued at CPU 10% with 8 GB free (Zeus F3, TODO #939).
	MaxHeavyByMemory int
	MoreHeavyGap     time.Duration
	// BackfillHeavy lets a heavy run start past a waiting head that doesn't
	// fit when it fits and is predicted to end before the heavy runs going
	// do (backfill2.go, TODO #939).
	BackfillHeavy bool
	// BackfillSlack is how much later than the head's predicted start a run
	// past it may end (0: never later: the head's wait doesn't grow).
	BackfillSlack time.Duration
	HeavyFree     uint64  // free memory a heavy grant needs
	LightFree     uint64  // free memory a light grant needs, at most
	MaxCommit     float64 // commit charge, percent, at or above which nothing is granted
	HoldDisk      uint64  // free bytes on the system drive under which nothing is granted
	WarnDisk      uint64  // free bytes under which the room is told to clean up
	// LightLeft is what a light run with a known peak must leave free past
	// it: such a run needs its peak and LightLeft, LightFree at most (Zeus on
	// TODO #960: a go test waited 5 min with 5.6 GB free).
	LightLeft uint64
	// GrantGap is the least time between two heavy grants: a build takes a
	// while to reach its memory, so a second grant on the same sample would
	// count memory the first one is about to take. A light run is small and
	// waits only for memory (TODO #106).
	GrantGap time.Duration
	// KillFree and KillFor are the stop rule: memory low for KillFor stops
	// the hungriest agent job that is not the lead's merge check. Low is free memory
	// under KillFree or a commit charge at KillCommit or more (0: free
	// alone); the period ends only on a sample back over KillRecover free
	// with the commit charge under KillCommit-5, not on one just over the
	// line (TODO #110).
	KillFree    uint64
	KillFor     time.Duration
	KillRecover uint64
	KillCommit  float64
	// GrowthShare counts the running runs' growth to their peaks past the
	// largest at this share (1 cautious, the tests' default; the server
	// sets slots.growth, optimistic 0.25); CautiousCommit is the commit
	// charge at or over which every admission is cautious; OptimisticKillFor
	// is KillFor while optimistic (optimist.go, TODO #972).
	GrowthShare  float64
	LargestShare float64 // the largest growth's share, [0, 1]; 1 the default
	// Mode is lanes or estimate (lanes.go, TODO #980); empty is estimate,
	// the tests' default: the server sets slots.mode, lanes by default.
	// BuildLanes is how many build lanes (2 when 0); LaneFree and
	// LaneCommitFree the free memory and commit headroom a lane run needs
	// at its start.
	Mode                     string
	BuildLanes               int
	LaneFree, LaneCommitFree uint64
	// StepDownAfter low-memory episodes in lanes mode within StepDownWithin
	// close the second build lane for StepDownFor (stepdown.go, TODO #983;
	// 0 After: never).
	StepDownAfter               int
	StepDownWithin, StepDownFor time.Duration
	// FreezeFor is the most a run stays frozen for memory before it is
	// killed after all (freeze.go, TODO #973).
	FreezeFor time.Duration
	// ShortTier, PassStep, PassBudget and PassedFor are shortest-first with
	// aging (sjf.go, TODO #977).
	ShortTier, PassStep, PassBudget, PassedFor time.Duration
	CautiousCommit                             float64
	OptimisticKillFor                          time.Duration
	// QuietFor caps a quiet run's time (TODO #108); QuietWait is how long
	// one waits for the machine to empty before it is given up, since the
	// heavy runs asked after it wait behind it (TODO #112).
	QuietFor, QuietWait time.Duration
	// QuietEvery is how often one agent may ask a quiet run, which holds
	// the whole machine; the lead may any time (Zeus, Apollo F18; TODO #121).
	QuietEvery time.Duration
	// QuietPass is how long light runs asked after a waiting quiet run may
	// still start before it (0: until it starts). After that it is next: no
	// run but a short one starts until it has run, or new light runs kept
	// the machine from ever emptying for it (Hestia's slot_545, TODO #710).
	QuietPass time.Duration
	// QuietGap is the least time from the end of one agent's quiet run to the
	// ask of the next agent's, and agents' quiet runs go one at a time: with
	// QuietEvery alone a dozen agents could keep the machine quiet much of
	// the hour. The lead's are not counted (Apollo N2 on #710, TODO #730).
	QuietGap time.Duration
}

// DefaultRules are the ones measured on the 16 GB, 16 core machine (#46),
// with one heavy run at a time: three side by side at four jobs each left
// 2 GB free and crawled, so one runs at full power and the rest queue (Mike,
// TODO #155). ThirdHeavyFree 0: no heavy run past MaxHeavy.
func DefaultRules() Rules {
	return Rules{
		MaxHeavy: 1, MaxLight: 6, PlainLight: 3, UnknownLightPeak: 2000 * MB, UnknownHeavyPeak: 8000 * MB, LightCPU: 85,
		ShortRun: 30 * time.Second, ShortPeak: 500 * MB, ShortHeavyRun: time.Minute,
		ThirdHeavyFree: 0, ThirdHeavyLeft: 2000 * MB, SmallHeavyPeak: 3000 * MB, SecondHeavyLeft: 3000 * MB, OwnHeavyLeft: 2000 * MB,
		MaxHeavyByMemory: 3, MoreHeavyGap: 45 * time.Second, BackfillHeavy: true, ThirdHeavyCPU: 95,
		HeavyFree: 6000 * MB, LightFree: 3000 * MB, LightLeft: 1000 * MB,
		MaxCommit: 85,
		HoldDisk:  20 * GB, WarnDisk: 30 * GB,
		GrantGap: 20 * time.Second,
		KillFree: 1000 * MB, KillFor: 60 * time.Second, KillRecover: 2000 * MB, KillCommit: 95,
		BuildLanes: 2, LaneFree: 2000 * MB, LaneCommitFree: 6000 * MB,
		StepDownAfter: 2, StepDownWithin: 30 * time.Minute, StepDownFor: 30 * time.Minute,
		GrowthShare: 1, LargestShare: 1, CautiousCommit: 70, OptimisticKillFor: 30 * time.Second, FreezeFor: 3 * time.Minute,
		ShortTier: 3 * time.Minute, PassStep: 2 * time.Minute, PassBudget: 2 * time.Minute, PassedFor: 10 * time.Minute,
		QuietFor: 15 * time.Minute, QuietWait: 10 * time.Minute, QuietEvery: time.Hour, QuietPass: time.Minute,
		QuietGap: 10 * time.Minute,
	}
}

// State is where a ticket is.
type State string

// Ticket states; a released ticket is gone.
const (
	Queued  State = "queued"
	Granted State = "granted"
)

// Request is one ask for a slot.
type Request struct {
	Agent    string
	Item     string // the TODO item the run is for, e.g. "#59"
	Class    Class
	Worktree string
	Command  string
	// Lead is the lead's merge check (item merge), which takes the next
	// slot of its class; the lead's other runs queue in order (Zeus #4573,
	// TODO #197).
	Lead bool
	// Seed is a seed rebuild (a warm build folder): last in the queue and
	// never beside another heavy run; it yields to any (TODO #207).
	Seed bool
	// ByLead is any run of the lead's, whatever its item: its quiet runs are
	// not counted by QuietGap (TODO #730).
	ByLead bool
	// Declared is what its repository's slot hints say of its command, nil
	// with none (hints.go, TODO #960).
	Declared *Declared
	// AskedHeavy is a heavy ask its declaration ran light: its peak is
	// still learned under its kinds, so a run that grows turns it heavy
	// again (Hestia m1 on #960).
	AskedHeavy bool
	// JobsFollow says every build step of the command takes the job count
	// the slot gives it (CMAKE_BUILD_PARALLEL_LEVEL, SLOT_JOBS...) and the
	// command sets none of its own (FollowsSlotJobs and the server's look
	// at it); HalfJobs that it was granted beside another heavy run with
	// it: its peaks are learned and counted apart (half.go, TODO #963).
	JobsFollow, HalfJobs bool
}

// Ticket is a request the queue holds, queued or granted.
type Ticket struct {
	Request
	ID      int
	State   State
	Asked   time.Time
	Granted time.Time
	JobID   string
	// Mem is the memory its job held at the last measure (Measure); Top
	// the most of its measures, for a run with no learned peak (TODO #377).
	Mem, Top uint64
	// Commit is its job's commit charge (private bytes) at the last measure
	// where the system reports one (MeasureCommit, Windows); 0: unknown, its
	// Mem stands in (TODO #1378).
	Commit uint64
	// start runs the request once granted (the queued job starts).
	start func(Ticket)
	// front puts a ticket ahead of its class: its agent's run was stopped
	// by the memory rule and asked again soon after (Bump).
	front bool
	// Beside is a heavy run granted past MaxHeavy, beside the heavy runs
	// already going: it gets four jobs, they keep every core, and the
	// memory rule stops it first (TODO #195).
	Beside bool
	// Small is a run beside whose learned peak is small (SmallHeavyPeak):
	// it gets four jobs; a bigger one beside gets half the cores (TODO #308).
	Small bool
	// Lane is the lane a heavy run was granted in, in lanes mode: "merge",
	// "build A" or "build B" (TODO #996); empty otherwise.
	Lane string
	// Short is a short light run, granted outside the light places
	// (shortLocked, TODO #231).
	Short bool
	// told is a waiting quiet run the room was told is next (nextLocked).
	told bool
	// Optimistic is a grant the growth share let in: refused when counted
	// cautiously (TODO #972); the memory guard stops the newest of those first.
	Optimistic bool
	// passedSince is when a run first started ahead of this waiting long
	// one, passDelay what short runs passing it added to its predicted start
	// (sjf.go, TODO #977).
	passedSince time.Time
	passDelay   time.Duration
	// quietFrom is when a quiet run's wait counts from when a pause came
	// after its ask (pause.go, Iris n1 on TODO #1308).
	quietFrom time.Time
	// capTop is the top when the live cap first applied to this run, and
	// uncapped says its top passed the cap since (liveCapLocked, TODO #939).
	capTop   uint64
	uncapped bool
}

// Waited is how long the ticket waited for its grant; zero while queued.
func (t Ticket) Waited() time.Duration {
	if t.Granted.IsZero() || t.Asked.IsZero() {
		return 0
	}
	return max(0, t.Granted.Sub(t.Asked))
}

// Event is what the queue saw on its own: a grant to a waiting ticket,
// memory low for long enough that a job must be stopped ("low"; the server
// picks which: the hungriest agent job that is not the lead's merge check), a quiet
// run given up after QuietWait ("expired", Why saying what still ran), or one
// that waited QuietPass and is now next ("next", Why saying what still runs).
type Event struct {
	Kind   string // "granted", "low", "expired", "next" or "lanes" (a step down or its end, TODO #983)
	Ticket Ticket
	Why    string
}

// bumpFor is how long a stopped run's agent keeps its place at the front.
const bumpFor = 10 * time.Minute

// Queue is the server's slot queue.
type Queue struct {
	mu    sync.Mutex
	rules Rules
	now   func() time.Time
	last  Sample
	have  bool
	// cpus are the last samples' CPU readings, the newest last (recentCPULocked).
	cpus    []float64
	tickets map[int]*Ticket
	nextID  int
	granted time.Time // the latest heavy grant, for GrantGap
	low     time.Time // since when every sample was under KillFree
	// bumped are the agents whose run the memory rule stopped, and when:
	// their next ask goes first.
	bumped map[string]time.Time
	// unclaimed are the builds running outside the queue, which count as
	// heavy runs against its limits (SetUnclaimed).
	unclaimed int
	// peaks are the commands' learned peaks (Learn), the newest last;
	// peakOrder is the order they were first learned, to keep maxPeakKeys.
	peaks     map[string][]uint64
	peakOrder []string
	// times are the commands' learned run times (Ran), the newest last,
	// under the same keys (TODO #202).
	times map[string][]time.Duration
	// wtTimes are the run times per worktree and command (worktreeKey), the
	// newest last; wtTimeOrder the order first learned (TODO #894).
	wtTimes     map[string][]time.Duration
	wtTimeOrder []string
	// suspect holds a run per worktreeKey that ended far sooner than its
	// runs there, until another agrees (WentTheDistance, TODO #962).
	suspect map[string]time.Duration
	// cautiousTry counts growth in full while a grant is tried again to see
	// whether only the share let it in (Ticket.Optimistic, TODO #972).
	cautiousTry bool
	// laneLows are the low-memory episodes in lanes mode in the last
	// StepDownWithin, and stepDownUntil when the step down ends (stepdown.go,
	// TODO #983).
	laneLows      []time.Time
	stepDownUntil time.Time
	// frozen are the runs frozen for memory (freeze.go, TODO #973).
	frozen map[int]*frozenRun
	// heavyKeys are the commands learned from heavy runs, and wtHeavy each
	// worktree's last heavy runs' peaks (wtOrder: the order first learned),
	// for the estimate of a heavy command with no learned peak
	// (estimateLocked, TODO #768).
	heavyKeys map[string]bool
	wtHeavy   map[string][]uint64
	wtOrder   []string
	// kindPeaks and kindTimes are each command kind's heavy peaks and run
	// times, per worktree and per -wt folder (kind.go, TODO #894);
	// kindOrder the order first learned.
	kindPeaks map[string][]uint64
	kindTimes map[string][]time.Duration
	kindOrder []string
	// peaksFile keeps them across restarts (KeepPeaks); saving makes one
	// Learn and its write at a time, so an older one never lands last.
	peaksFile string
	protect   func(string) error
	saving    sync.Mutex
	// quietTurns are when each agent last asked a quiet run (TakeQuietTurn).
	quietTurns map[string]time.Time
	// quietEnded is when the last agent's (not the lead's) quiet run ended,
	// and whose it was, for QuietGap (TODO #730).
	quietEnded   time.Time
	quietEndedBy string
	// held is the lead's hold before a server restart: nothing is granted
	// until it is released (Hold, TODO #206). heldFor is another reason,
	// such as the user's stop for the day (HoldFor, TODO #373).
	held    bool
	heldFor string
	// paused is the lead's (or the helper's) pause: only the runs pass
	// names start, and quiet runs (pause.go, TODO #1308).
	paused   bool
	pausedBy string
	pausedAt time.Time
	pass     Pass
	// pauseUntil ends the pause by itself (ResumeIfDue); zero: never.
	pauseUntil time.Time
	// commitPeaks are each command's last runs' commit peaks by peakKey
	// (commit.go, TODO #1378).
	commitPeaks map[string][]uint64
}

// heldWhy is what a run waits for while the queue is held.
const heldWhy = "held for a server restart: it starts when the lead releases the hold; after a restart, ask again"

// Hold holds the queue for a server restart (on) or releases it: while held
// nothing is granted, the runs going go on, and on release the queued ones
// start in their order (Mike #4984, TODO #206).
func (q *Queue) Hold(on bool) { q.HoldFor(on, "") }

// HoldFor is Hold for another reason than a restart, said to the runs that
// wait as "held <why>" (empty: a restart's).
func (q *Queue) HoldFor(on bool, why string) {
	q.mu.Lock()
	q.held, q.heldFor = on, why
	var granted []Ticket
	if !on {
		granted = q.grantLocked()
	}
	q.mu.Unlock()
	q.run(granted)
}

// Held reports whether the queue is held, and how many runs go on.
func (q *Queue) Held() (running int, held bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	heavy, light := q.countsLocked()
	for _, t := range q.tickets {
		if t.State == Granted && (t.Class == Quiet || t.Short) {
			heavy++
		}
	}
	return heavy + light, q.held
}

// HeldFor is the reason HoldFor gave the hold; empty for a restart's, or
// when the queue is not held.
func (q *Queue) HeldFor() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.held {
		return ""
	}
	return q.heldFor
}

// TakeQuietTurn says why agent may not ask a quiet run now, empty when it
// may, and then counts the ask: a quiet run holds the whole machine, so an
// agent asks one an hour at most (QuietEvery), and the agents together one
// at a time, QuietGap after the last one ended; the lead any time (Zeus,
// Apollo F18; TODO #121, #730).
func (q *Queue) TakeQuietTurn(agent string, lead bool) string {
	if lead {
		return ""
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if at, ok := q.quietTurns[agent]; ok && q.rules.QuietEvery > 0 {
		if next := at.Add(q.rules.QuietEvery); q.now().Before(next) {
			return fmt.Sprintf("a quiet run holds the whole machine, so an agent asks one every %s at most: yours was asked at %s, the next may be at %s (the lead's any time)",
				q.rules.QuietEvery, at.Format("15:04"), next.Format("15:04"))
		}
	}
	if why := q.teamQuietLocked(); why != "" {
		return why
	}
	q.quietTurns[agent] = q.now()
	return ""
}

// teamQuietLocked says why no agent may ask a quiet run now (QuietGap): an
// agent's quiet run waits or runs, or the last one ended under QuietGap ago.
// Empty when one may (TODO #730).
func (q *Queue) teamQuietLocked() string {
	gap := q.rules.QuietGap
	if gap <= 0 {
		return ""
	}
	for _, t := range q.tickets {
		if t.Class == Quiet && !t.ByLead {
			doing := "waits for the machine"
			if t.State == Granted {
				doing = "runs"
			}
			return fmt.Sprintf("%s %s: the agents' quiet runs go one at a time, the next %s after it ends (the lead's any time)", quietName(t), doing, gap)
		}
	}
	if next := q.nextQuietLocked(); !next.IsZero() {
		return fmt.Sprintf("a quiet run holds the whole machine, so the agents ask one every %s at most, counted from the last one's end: %s's ended at %s, the next may be asked at %s (the lead's any time)",
			gap, who(q.quietEndedBy), q.quietEnded.Format("15:04"), next.Format("15:04"))
	}
	return ""
}

// nextQuietLocked is when the next agent's quiet run may be asked, QuietGap
// after the last one ended; zero when it may be now.
func (q *Queue) nextQuietLocked() time.Time {
	if q.rules.QuietGap <= 0 || q.quietEnded.IsZero() {
		return time.Time{}
	}
	if next := q.quietEnded.Add(q.rules.QuietGap); q.now().Before(next) {
		return next
	}
	return time.Time{}
}

// NextQuietAt is when the next agent's quiet run may be asked (QuietGap);
// zero when it may be now. The room hears it when one ends (TODO #730).
func (q *Queue) NextQuietAt() time.Time {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.nextQuietLocked()
}

// Unclaimed is how many builds run outside the queue (SetUnclaimed).
func (q *Queue) Unclaimed() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.unclaimed
}

// SetUnclaimed counts the builds running outside the queue (a cargo started
// by hand): the machine carries them all the same, so each holds a heavy
// slot's place (Circe).
func (q *Queue) SetUnclaimed(n int) {
	q.mu.Lock()
	q.unclaimed = max(0, n)
	q.mu.Unlock()
}

// NewQueue makes a queue under rules.
func NewQueue(rules Rules, now func() time.Time) *Queue {
	if now == nil {
		now = time.Now
	}
	return &Queue{rules: rules, now: now, tickets: map[int]*Ticket{}, bumped: map[string]time.Time{}, peaks: map[string][]uint64{},
		times: map[string][]time.Duration{}, wtTimes: map[string][]time.Duration{}, quietTurns: map[string]time.Time{}, heavyKeys: map[string]bool{},
		wtHeavy: map[string][]uint64{}, kindPeaks: map[string][]uint64{}, kindTimes: map[string][]time.Duration{}}
}

// Bump puts agent's next ask (within ten minutes) at the front of its class:
// its run was stopped by the memory rule, and is not restarted for it.
func (q *Queue) Bump(agent string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.bumped[agent] = q.now()
}

// Ask queues r. start is called (outside the lock) once the ticket is
// granted, at once when the slot is free now. The ticket says where it is,
// and why it waits.
func (q *Queue) Ask(r Request, start func(Ticket)) (Ticket, string) {
	q.mu.Lock()
	q.nextID++
	t := &Ticket{Request: r, ID: q.nextID, State: Queued, Asked: q.now(), start: start}
	if at, ok := q.bumped[r.Agent]; ok {
		delete(q.bumped, r.Agent)
		t.front = q.now().Sub(at) < bumpFor
	}
	q.tickets[t.ID] = t
	granted := q.grantLocked()
	why := ""
	if t.State == Queued {
		why = q.whyLocked(t)
	}
	out := *t
	q.mu.Unlock()
	q.run(granted)
	return out, why
}

// Cancel takes a queued ticket back and grants what now fits. A ticket
// granted meanwhile (a job's end or a sample can grant it any moment) is
// left to its job: false, with the ticket as it is now (TODO #119).
func (q *Queue) Cancel(id int) (Ticket, bool) {
	q.mu.Lock()
	t, ok := q.tickets[id]
	if !ok || t.State != Queued {
		var now Ticket
		if ok {
			now = *t
		}
		q.mu.Unlock()
		return now, false
	}
	delete(q.tickets, id)
	granted := q.grantLocked()
	out := *t
	q.mu.Unlock()
	q.run(granted)
	return out, true
}

// Attach records the job a granted ticket runs.
func (q *Queue) Attach(id int, jobID string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if t, ok := q.tickets[id]; ok {
		t.JobID = jobID
	}
}

// Release frees a granted ticket (its job ended) or cancels a queued one,
// and grants what now fits. False when there is no such ticket.
func (q *Queue) Release(id int) bool {
	q.mu.Lock()
	t, ok := q.tickets[id]
	if ok {
		if t.State == Granted && t.Class == Quiet && !t.ByLead {
			q.quietEnded, q.quietEndedBy = q.now(), t.Agent // QuietGap counts from here (TODO #730)
		}
		delete(q.tickets, id)
	}
	var granted []Ticket
	if ok {
		granted = q.grantLocked()
	}
	q.mu.Unlock()
	q.run(granted)
	return ok
}

// Observe takes a fresh sample of the machine: it grants what now fits, and
// says when memory has been low for KillFor, not back in between ("low"),
// which starts the period over. It returns what it saw.
func (q *Queue) Observe(s Sample) []Event {
	q.mu.Lock()
	q.last, q.have = s, true
	if s.CPU >= 0 {
		q.cpus = append(q.cpus, s.CPU)
		if len(q.cpus) > cpuSamples {
			q.cpus = q.cpus[len(q.cpus)-cpuSamples:]
		}
	}
	var events []Event
	r := q.rules
	low := (r.KillFree > 0 && s.Free < r.KillFree) || (r.KillCommit > 0 && s.Commit >= r.KillCommit)
	switch {
	case low:
		if q.low.IsZero() {
			q.low = s.At
		}
		if s.At.Sub(q.low) >= r.killFor() {
			q.low = time.Time{} // the next stop needs a full period again
			events = append(events, Event{Kind: "low", Why: r.lowWhy()})
			if why := q.noteLowLocked(s.At); why != "" {
				events = append(events, Event{Kind: "lanes", Why: why}) // TODO #983
			}
		}
	case s.Free >= max(r.KillRecover, r.KillFree) && (r.KillCommit == 0 || s.Commit < r.KillCommit-5):
		q.low = time.Time{} // well back: a sample just over the line is not
	}
	if why := q.reopenLocked(); why != "" {
		events = append(events, Event{Kind: "lanes", Why: why})
	}
	events = append(events, q.frozenEventsLocked(s)...)
	events = append(events, q.expireLocked()...)
	granted := q.grantLocked()
	events = append(events, q.nextLocked()...)
	q.mu.Unlock()
	for _, t := range granted {
		events = append(events, Event{Kind: "granted", Ticket: t})
	}
	q.run(granted)
	return events
}

// run starts granted tickets' jobs.
func (q *Queue) run(granted []Ticket) {
	for _, t := range granted {
		if t.start != nil {
			t.start(t)
		}
	}
}

// waitingLocked lists the queued tickets in grant order: the lead's and the
// bumped ones first, then by ask time, the seeds last.
func (q *Queue) waitingLocked() []*Ticket {
	var out []*Ticket
	for _, t := range q.tickets {
		if t.State == Queued {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := out[i].Seed, out[j].Seed; a != b {
			return b // a seed after every agent's run (TODO #207)
		}
		if a, b := out[i].Lead, out[j].Lead; a != b {
			return a // the lead's check before a bumped or re-queued run too (Iris on TODO #972)
		}
		if a, b := out[i].front, out[j].front; a != b {
			return a
		}
		if out[i].Class == Heavy && out[j].Class == Heavy && !out[i].Lead && !out[j].Lead {
			// Shortest first, with aging (TODO #894, #977: sjf.go).
			if c := q.heavyBeforeLocked(out[i], out[j]); c != 0 {
				return c < 0
			}
		}
		if !out[i].Asked.Equal(out[j].Asked) {
			return out[i].Asked.Before(out[j].Asked)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// grantLocked grants the waiting tickets that fit, in order; a class's later
// tickets never pass its first one, but for a small heavy run beside a
// bigger one (passesLocked).
// A waiting quiet run holds back the heavy runs after it, so the machine
// empties for it; light ones pass it until it can start (TODO #112), for
// QuietPass at most: then only short ones do (quietNextLocked, TODO #710).
func (q *Queue) grantLocked() []Ticket {
	r := q.rules
	var granted []Ticket
	blocked := map[Class]bool{}
	quietAhead, quietNext, leadWaits, drain := false, false, false, false
	var head *Ticket      // the first heavy run waiting, which a short may pass (TODO #977)
	var heavies []*Ticket // the heavy runs waiting, in order
	for _, t := range q.waitingLocked() {
		aheadOfIt := heavies // the heavy runs waiting before t
		if t.Class == Heavy {
			if head == nil {
				head = t
			}
			heavies = append(heavies, t)
		}
		if quietAhead && t.Class != Light {
			continue
		}
		// A big light run waiting for the merge checks' room holds back no
		// smaller one after it (TODO #1375).
		if t.Class == Light && r.Lanes() && !q.held && q.mergeReserveRefusalLocked(t) != "" {
			continue
		}
		// A run the pause holds back holds back none after it (TODO #1308).
		if !q.held && q.pausedOutLocked(t) {
			if t.Class == Heavy {
				heavies = heavies[:len(heavies)-1]
				if head == t {
					head = nil
				}
			}
			continue
		}
		// A short heavy run passes the heavy queue as a short light run does
		// the light one, but not the lead's merge check (TODO #894).
		short := q.shortLocked(t) || (!r.Lanes() && q.shortHeavyLocked(t) && !leadWaits)
		if quietNext && (!short || drain) {
			continue
		}
		lane := q.laneOf(t)
		// In lanes mode a build lane's runs go strictly in their order: the
		// order is shortest first with aging already (TODO #980).
		passes := !r.Lanes() && (q.passesLocked(t) || q.backfillLocked(t))
		passDelay, shortPass := time.Duration(0), false
		if blocked[lane] && t.Class == Heavy && !r.Lanes() && !short && !leadWaits && !quietAhead && !passes {
			passDelay, shortPass = q.shortPassLocked(t, head)
		}
		if blocked[lane] && !short && !shortPass && (t.Class != Heavy || leadWaits || quietAhead || !passes) {
			continue
		}
		if q.refusalLocked(t) != "" {
			if short {
				continue // it waits for memory; the light runs after it need not
			}
			blocked[lane] = true
			quietAhead = quietAhead || t.Class == Quiet
			if !quietNext && q.quietNextLocked(t) {
				// Only short runs left before it: no new one starts, or a
				// stream of them would keep it waiting (TODO #730).
				quietNext = true
				heavy, light := q.countsLocked()
				drain = heavy+light == 0
			}
			leadWaits = leadWaits || (t.Class == Heavy && t.Lead && !r.Lanes()) // its own lane in lanes mode
			continue
		}
		if q.optimisticLocked() {
			// Would it have been refused with the growth counted in full?
			// Then optimism let it in (TODO #972).
			q.cautiousTry = true
			t.Optimistic = q.refusalLocked(t) != ""
			q.cautiousTry = false
		}
		if t.Class == Heavy {
			heavy, _ := q.countsLocked()
			t.Beside = heavy+q.unclaimed >= q.rules.MaxHeavy
			t.Small = t.Beside && q.smallLocked(t)
			if r.Lanes() {
				t.Beside, t.Small = q.laneBesideLocked(t), false // half the cores (TODO #980)
				t.Lane = q.laneNameLocked(t)                     // for the room's line (TODO #996)
			}
			t.HalfJobs = t.Beside && t.JobsFollow // TODO #963
		}
		t.State, t.Granted, t.Short = Granted, q.now(), short
		if t.Class == Heavy {
			q.granted = t.Granted
			if shortPass && head != nil {
				head.passDelay += passDelay
			}
			for _, w := range aheadOfIt {
				if w.State == Queued && w.passedSince.IsZero() && !q.shortTierLocked(w) {
					w.passedSince = t.Granted // something started ahead of it (TODO #977)
				}
			}
		}
		granted = append(granted, *t)
	}
	return granted
}

// lightPeakLocked is what a light run is known to take: its kinds' or its
// command's learned runs (besideLocked), never its declaration, which would
// loosen the queue on the file alone (Iris on #960); false with none.
func (q *Queue) lightPeakLocked(r Request) (uint64, bool) {
	return q.besideLocked(r)
}

// smallLocked reports whether t's command is a small heavy run: its learned
// peak at most SmallHeavyPeak (TODO #195).
func (q *Queue) smallLocked(t *Ticket) bool {
	peak, ok := q.ownBesideLocked(t.Request)
	return q.rules.SmallHeavyPeak > 0 && ok && peak <= q.rules.SmallHeavyPeak
}

// passesLocked reports whether the heavy run t may pass the heavy runs
// waiting ahead of it: a small one, to run beside a bigger one going now.
// Beside a small one it does not, so a big one waiting ahead waits for one
// small run at most, never for a chain of them (TODO #195).
func (q *Queue) passesLocked(t *Ticket) bool {
	if t.Seed || !q.smallLocked(t) {
		return false
	}
	for _, g := range q.tickets {
		if g.State == Granted && g.Class == Heavy && !q.smallLocked(g) {
			return true
		}
	}
	return false
}

// besideHintLocked says what a heavy run needs to run beside the heavy
// ones going, for one that is not small; empty without the rule.
func (q *Queue) besideHintLocked(t *Ticket) string {
	limit := q.rules.SmallHeavyPeak
	if limit == 0 {
		return ""
	}
	if peak, ok := q.besideLocked(t.Request); ok {
		return fmt.Sprintf("; one beside it must peak at %d MB or less: this command peaked at %d MB", limit/MB, peak/MB)
	}
	return fmt.Sprintf("; one beside it must peak at %d MB or less: this command has no learned peak yet", limit/MB)
}

// counts are the granted tickets per class.
func (q *Queue) countsLocked() (heavy, light int) {
	for _, t := range q.tickets {
		if t.State != Granted {
			continue
		}
		switch {
		case t.Class == Heavy:
			heavy++
		case t.Class == Light && !t.Short:
			light++
		}
	}
	return heavy, light
}

// shortsLocked is how many short runs are granted: they take no light place
// (countsLocked), but a quiet run waits for them (TODO #730).
func (q *Queue) shortsLocked() int {
	n := 0
	for _, t := range q.tickets {
		if t.State == Granted && t.Short {
			n++
		}
	}
	return n
}

// shortLocked reports whether t is a short light run: its command's
// learned run time and peak within ShortRun and ShortPeak (TODO #231).
func (q *Queue) shortLocked(t *Ticket) bool {
	r := q.rules
	if t.Class != Light || r.ShortRun <= 0 || r.ShortPeak == 0 {
		return false
	}
	took, timed := q.tookLocked(t.Request)
	peak, peaked := q.peakLocked(t.Request)
	return timed && peaked && took <= r.ShortRun && peak <= r.ShortPeak
}

// cpuSamples is how many samples the recent CPU is the mean of: about half
// a minute at one sample every 8 s, so one busy moment holds nothing.
const cpuSamples = 4

// recentCPULocked is the mean CPU of the last cpuSamples samples that read
// it; false when none did.
func (q *Queue) recentCPULocked() (float64, bool) {
	if len(q.cpus) == 0 {
		return 0, false
	}
	sum := 0.0
	for _, c := range q.cpus {
		sum += c
	}
	return sum / float64(len(q.cpus)), true
}

// extraLightLocked says why t cannot run as a light run past PlainLight:
// t at its learned peak (UnknownLightPeak with none) and the running heavy
// and light runs at theirs must leave LightFree free (TODO #231). Empty
// when it can.
func (q *Queue) extraLightLocked(t *Ticket, light int) string {
	r := q.rules
	if !q.have {
		return fmt.Sprintf("%d light runs hold the slots (more run as memory allows, once it is measured)", light)
	}
	if q.unclaimed > 0 {
		return fmt.Sprintf("%d light runs hold the slots; more wait while builds outside the queue run (no learned peak)", light)
	}
	if busy := q.busyCPULocked(); busy != "" {
		return fmt.Sprintf("%d light runs hold the slots; more wait while %s", light, busy)
	}
	own, ok := q.besideLocked(t.Request)
	if !ok {
		own = r.UnknownLightPeak
	}
	more := own + q.peaksFor(t, own, r.LightFree)
	if free := q.last.Free; more+r.LightFree > free {
		return fmt.Sprintf("%d light runs hold the slots; one more would take %d MB at the peaks (%d of it its own), leaving under %d of %d MB free", light, more/MB, own/MB, r.LightFree/MB, free/MB)
	}
	return ""
}

// heavyBusyCPULocked is busyCPULocked for a heavy run past the first place,
// by HeavyCPU (0: never busy).
func (q *Queue) heavyBusyCPULocked() string {
	r := q.rules
	if cpu, ok := q.recentCPULocked(); ok && r.HeavyCPU > 0 && cpu >= r.HeavyCPU {
		return fmt.Sprintf("the CPU is busy (%.0f%% over the last samples, %.0f%% or more holds a second heavy run)", cpu, r.HeavyCPU)
	}
	return ""
}

// SetHeavyCPU sets HeavyCPU on the running queue (the server's live config,
// TODO #939); the waiting runs are looked at again on the next sample.
func (q *Queue) SetHeavyCPU(percent float64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if math.IsNaN(percent) {
		percent = 0
	}
	q.rules.HeavyCPU = min(max(percent, 0), 100) // Hestia, Iris on d656bbc
}

// busyCPULocked says the CPU is busy, for a run past a class's plain places:
// the recent CPU at LightCPU or more; empty when it is not, or unread.
func (q *Queue) busyCPULocked() string {
	r := q.rules
	if cpu, ok := q.recentCPULocked(); ok && r.LightCPU > 0 && cpu >= r.LightCPU {
		return fmt.Sprintf("the CPU is busy (%.0f%% over the last samples, %.0f%% or more holds them)", cpu, r.LightCPU)
	}
	return ""
}

// toPeaksLocked is how much more the granted runs may take before they reach
// their learned peaks; one with none counts at unknownPeakLocked, a quiet run
// nothing (TODO #231, #250, #377); past the largest at share (TODO #972).
func (q *Queue) toPeaksLocked(share, largest float64) uint64 {
	var full uint64
	var shared []uint64
	for _, g := range q.tickets {
		if g.State != Granted || g.Class == Quiet {
			continue
		}
		if peak := q.runningCountLocked(g); peak > g.Mem {
			if q.fullGrowth(g) {
				full += peak - g.Mem
			} else {
				shared = append(shared, peak-g.Mem)
			}
		}
	}
	return growthSum(full, shared, share, largest)
}

// secondHeavyLocked says why t cannot take the heavy place past MaxHeavy by
// SecondHeavyLeft: it at its learned peak (UnknownHeavyPeak with none), the
// running runs at theirs (toPeaksLocked) and each build outside the queue at
// UnknownHeavyPeak must leave SecondHeavyLeft free (Zeus, TODO #308). Empty
// when it can.
func (q *Queue) secondHeavyLocked(t *Ticket) string {
	r := q.rules
	own, how, src := q.besideWhyLocked(besideReq(t.Request), true)
	ok := src != besideNone
	known := "its own"
	left := r.SecondHeavyLeft
	if src == besideFolder || src == besideDeclared {
		known = "its own, estimated from " + how // a declared stand-in keeps SecondHeavyLeft (TODO #966)
	}
	if (src == besideWorktree || src == besideFolder) && !freshBuild(t.Command) && r.OwnHeavyLeft > 0 {
		// Learned runs of its kinds, here or in its folder: the smaller margin
		// (Iris on #939; the folder's too since Mike #29544, TODO #963).
		left = min(left, r.OwnHeavyLeft)
	}
	if !ok {
		own, known = r.UnknownHeavyPeak, "its own, with no learned peak yet"
		if est, how, estimated := q.estimateLocked(t.Request); estimated {
			own, known = est, "its own, estimated from "+how
		}
	}
	more := own + q.peaksFor(t, own+uint64(q.unclaimed)*r.UnknownHeavyPeak, left) + uint64(q.unclaimed)*r.UnknownHeavyPeak
	if free := q.last.Free; more+left > free {
		return fmt.Sprintf("a second would take %d MB more at the peaks (%d of it %s), leaving under %d of %d MB free", more/MB, own/MB, known, left/MB, free/MB)
	}
	return ""
}

// refusalLocked says why t cannot be granted now; empty when it can.
func (q *Queue) refusalLocked(t *Ticket) string {
	r := q.rules
	c := t.Class
	if q.held && q.heldFor != "" {
		return "held " + q.heldFor
	}
	if q.held {
		return heldWhy
	}
	if q.pausedOutLocked(t) {
		return q.pauseWhyLocked()
	}
	if why := q.frozenWhyLocked(t); why != "" {
		return why // TODO #973
	}
	heavy, light := q.countsLocked()
	// past is a heavy run one past MaxHeavy whose learned peak fits beside
	// the runs going: the peaks are its need, not HeavyFree (TODO #195).
	past := false
	if p := q.quietRunLocked(); p != nil {
		left := ""
		if r.QuietFor > 0 {
			if l := r.QuietFor - q.now().Sub(p.Granted); l > 0 {
				left = fmt.Sprintf(" (at most %s more)", l.Round(time.Second))
			}
		}
		return fmt.Sprintf("%s holds the machine: nothing starts until it ends%s", quietName(p), left)
	}
	if c == Heavy && r.Lanes() {
		// Its lane first: the grant gap only matters once one is free (TODO #996).
		if why := q.laneRefusalLocked(t); why != "" {
			return why
		}
	}
	if c == Heavy && !q.granted.IsZero() && r.GrantGap > 0 {
		if wait := r.GrantGap - q.now().Sub(q.granted); wait > 0 {
			return fmt.Sprintf("the last heavy grant was %s ago; the next waits %s for its memory to show", q.now().Sub(q.granted).Round(time.Second), wait.Round(time.Second))
		}
	}
	lanes := c == Heavy && r.Lanes()
	if lanes {
		// Its lane, then the floors: no peak or estimate (TODO #980).
		if why := q.laneRefusalLocked(t); why != "" {
			return why
		}
		if why := q.laneFloorLocked(); why != "" {
			return why
		}
		if why := q.mergeReserveRefusalLocked(t); why != "" {
			return why // TODO #1375
		}
		past = true // need nothing more of free memory
	}
	switch {
	case lanes:
	case c == Heavy:
		held := ""
		if q.unclaimed > 0 {
			heavy += q.unclaimed
			held = fmt.Sprintf(" (%d of them unclaimed builds outside the queue)", q.unclaimed)
		}
		// Beside the first heavy runs only, not past one already beside (Iris on #894).
		shortBeside := heavy == r.MaxHeavy && q.have && q.shortHeavyLocked(t) && !q.shortHeavyRunningLocked()
		if shortBeside {
			// A short heavy run beside the ones going, one at a time, when the
			// learned peaks fit; a busy CPU does not hold it (TODO #894).
			if why := q.secondHeavyLocked(t); why != "" {
				return holdTheSlots(heavy, r.MaxHeavy) + held + "; a short one beside waits: " + why
			}
			past = true
		} else if heavy >= r.heavyPlaces() || (heavy >= r.MaxHeavy && (!q.have || t.Seed)) {
			return holdTheSlots(heavy, r.MaxHeavy) + held // a seed never beside (TODO #207)
		} else if heavy > r.MaxHeavy {
			// Past the two places, as memory allows (TODO #939); the peaks'
			// room is the second place's count below.
			if why := q.moreHeavyLocked(t); why != "" {
				return holdTheSlots(heavy, r.MaxHeavy) + held + "; " + why
			}
		}
		if heavy >= r.MaxHeavy && !shortBeside {
			// One past the limit: with room to spare (ThirdHeavyFree), or a
			// small run (SmallHeavyPeak); either at the learned peaks.
			// Or any run whose peak fits by SecondHeavyLeft (TODO #308).
			small := (r.ThirdHeavyFree > 0 && q.last.Free >= r.ThirdHeavyFree) || q.smallLocked(t)
			why := ""
			if small {
				why = q.thirdHeavyLocked(t)
			}
			switch {
			case r.SecondHeavyLeft == 0 && !small:
				return holdTheSlots(heavy, r.MaxHeavy) + held + q.besideHintLocked(t)
			case r.SecondHeavyLeft > 0 && (!small || why != ""):
				// A small run the learned peaks hold back (one running has
				// none) may still fit by the second place's count; its why
				// stays the small rule's. The second place waits while the
				// CPU is busy (Zeus on TODO #308); a small run by the small
				// rule does not: the first run keeps every core busy
				// (Orpheus F8, TODO #366).
				second := q.secondHeavyLocked(t)
				if busy := q.heavyBusyCPULocked(); busy != "" {
					second = "one beside waits while " + busy
				}
				if second == "" {
					why = ""
				} else if !small {
					why = second
				}
			}
			if why != "" {
				return holdTheSlots(heavy, r.MaxHeavy) + held + "; " + why
			}
			past = true
		}
	case c == Quiet:
		// Builds outside the queue do not hold it back: the queue cannot
		// end them, and some never end (cargo watch, an editor's check);
		// its start says they run (TODO #112). A short run does: it takes no
		// place, but it runs all the same (Apollo N1 on #710, TODO #730).
		if shorts := q.shortsLocked(); heavy+light+shorts > 0 {
			why := "a quiet run waits for every run to end: still running " + running(heavy, light, shorts)
			if q.quietNextLocked(t) {
				why += "; it is next: no new run but a short one starts before it, and no short one either once only short ones run"
			}
			return why
		}
	default:
		if q.shortLocked(t) {
			break // a short run takes no place (TODO #231)
		}
		if light >= r.MaxLight {
			return fmt.Sprintf("%d light runs hold the slots", light)
		}
		if r.PlainLight > 0 && light >= r.PlainLight {
			if why := q.extraLightLocked(t, light); why != "" {
				return why
			}
		}
	}
	if !q.have {
		return "" // no sample (yet): the class limits alone
	}
	s := q.last
	need := r.LightFree
	var growth uint64
	switch {
	case c == Heavy && past:
		need = 0
	case c == Heavy:
		need = r.HeavyFree
	case c == Light && r.Lanes():
		// No heavy growth in lanes mode; its own learned peak must leave
		// LaneFree, LightFree at most (Iris on TODO #980). A big one also
		// leaves the merge checks their room (Iris n1 on TODO #1375).
		if why := q.mergeReserveRefusalLocked(t); why != "" {
			return why
		}
		if own, ok := q.lightPeakLocked(t.Request); ok {
			need = min(need, own+max(r.LightLeft, r.LaneFree))
		}
	case c == Light:
		// A light run must not take what the running heavy runs are about
		// to (Circe, TODO #109); one with no learned peak counts nothing.
		growth, _ = q.growthLocked(Heavy, q.shareFor(t))
		// Its own learned peak and LightLeft, not LightFree whatever it
		// takes (Zeus on TODO #960).
		if own, ok := q.lightPeakLocked(t.Request); ok {
			need = min(need, own+r.LightLeft)
		}
	}
	switch {
	case s.Free < need+growth && growth > 0:
		return fmt.Sprintf("free memory is %d MB, a light run needs %d and the running heavy runs may still take %d", s.Free/MB, need/MB, growth/MB)
	case s.Free < need:
		return fmt.Sprintf("free memory is %d MB, a %s run needs %d", s.Free/MB, c, need/MB)
	case r.MaxCommit > 0 && s.Commit >= r.MaxCommit:
		return fmt.Sprintf("commit charge is %.0f%%, at or over %.0f%%", s.Commit, r.MaxCommit)
	case r.HoldDisk > 0 && s.SystemDisk.Total > 0 && s.SystemDisk.Free < r.HoldDisk:
		return fmt.Sprintf("%s has %.1f GB free, under %d GB: delete merged worktrees' target folders", s.SystemDisk.Name, float64(s.SystemDisk.Free)/GB, r.HoldDisk/GB)
	}
	return ""
}

// whyLocked says why t waits: the run ahead of it, or the machine; and
// whether shorter runs passed it (TODO #977).
func (q *Queue) whyLocked(t *Ticket) string {
	return q.whyWaitsLocked(t) + q.passedNoteLocked(t)
}

func (q *Queue) whyWaitsLocked(t *Ticket) string {
	if !q.held && q.pausedOutLocked(t) {
		return q.pauseWhyLocked()
	}
	ahead, leadAhead := 0, false
	for _, w := range q.waitingLocked() {
		if w.ID == t.ID {
			break
		}
		if q.pausedOutLocked(w) {
			continue // paused: not ahead of a run the pause lets through
		}
		if q.quietNextLocked(w) && !q.shortLocked(t) {
			return fmt.Sprintf("%s is next: it has waited %s for every run to end, so no new run but a short one starts before it; this one starts once it has run or is given up",
				quietName(w), q.now().Sub(w.Asked).Round(time.Second))
		}
		if w.Class == Quiet && t.Class == Heavy {
			return quietName(w) + " waits ahead for every run to end; a heavy run asked after it starts once it has run or is given up"
		}
		if q.laneOf(w) == q.laneOf(t) {
			ahead++
			leadAhead = leadAhead || w.Lead
		}
	}
	// A small heavy run passes the ones ahead to run beside a bigger one:
	// what holds it then is the machine.
	passes := (t.Class == Heavy && !q.rules.Lanes() && !leadAhead && (q.passesLocked(t) || q.shortHeavyLocked(t) || q.backfillLocked(t))) ||
		q.shortLocked(t)
	if ahead > 0 && !passes {
		return fmt.Sprintf("%d %s run(s) ahead in the queue", ahead, t.Class)
	}
	return q.refusalLocked(t)
}

// quietNextLocked reports whether t is a quiet run that has waited
// QuietPass: it is next, and no run but a short one starts before it (TODO
// #710). A short run takes no place, so it never held one back.
func (q *Queue) quietNextLocked(t *Ticket) bool {
	return t.Class == Quiet && t.State == Queued && q.rules.QuietPass > 0 && q.now().Sub(t.Asked) >= q.rules.QuietPass
}

// nextLocked tells once of each waiting quiet run that it is next
// (quietNextLocked), with what still runs.
func (q *Queue) nextLocked() []Event {
	var out []Event
	for _, t := range q.waitingLocked() {
		if t.told || !q.quietNextLocked(t) {
			continue
		}
		t.told = true
		heavy, light := q.countsLocked()
		shorts := q.shortsLocked()
		why := "nothing runs"
		if heavy+light+shorts > 0 {
			why = "still running " + running(heavy, light, shorts)
		}
		out = append(out, Event{Kind: "next", Ticket: *t, Why: why})
	}
	return out
}

// quietRunLocked is the granted quiet run, nil when none.
func (q *Queue) quietRunLocked() *Ticket {
	for _, t := range q.tickets {
		if t.State == Granted && t.Class == Quiet {
			return t
		}
	}
	return nil
}

// quietName names a quiet run for the others' replies.
func quietName(t *Ticket) string {
	name := who(t.Agent) + "'s quiet run"
	if t.Item != "" {
		name += " for " + t.Item
	}
	return name
}

// who is an agent's name on one short line.
func who(agent string) string {
	name := strings.Join(strings.Fields(agent), " ")
	if r := []rune(name); len(r) > 40 {
		name = string(r[:40])
	}
	return name
}

// running says what still runs: "1 heavy and 1 light", "2 light and 1 short",
// "1 heavy, 1 light and 1 short".
func running(heavy, light, short int) string {
	var parts []string
	for _, p := range []struct {
		n    int
		name string
	}{{heavy, "heavy"}, {light, "light"}, {short, "short"}} {
		if p.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", p.n, p.name))
		}
	}
	switch len(parts) {
	case 0:
		return "nothing"
	case 1:
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

// expireLocked gives up the quiet runs that waited QuietWait for the
// machine to empty: the runs ahead of them may be long, and the heavy runs
// asked after them wait behind them (Dionysus F17, TODO #112).
func (q *Queue) expireLocked() []Event {
	if q.rules.QuietWait <= 0 {
		return nil
	}
	var out []Event
	for _, t := range q.waitingLocked() {
		if t.Class != Quiet || q.now().Sub(q.quietWaitFromLocked(t)) < q.rules.QuietWait {
			continue
		}
		why := q.whyLocked(t)
		delete(q.tickets, t.ID)
		out = append(out, Event{Kind: "expired", Ticket: *t, Why: why})
	}
	return out
}

// holdTheSlots says n heavy runs hold the max heavy slots: "1 heavy run
// holds the slot", not "1 heavy runs hold the slots" (Dionysus on TODO #155).
func holdTheSlots(n, max int) string {
	runs, slots := "runs hold", "slots"
	if n == 1 {
		runs = "run holds"
	}
	if max == 1 {
		slots = "slot"
	}
	return fmt.Sprintf("%d heavy %s the %s", n, runs, slots)
}

// lowWhy says what the stop rule saw, for the room.
func (r Rules) lowWhy() string {
	why := fmt.Sprintf("free memory under %d MB", r.KillFree/MB)
	if r.KillCommit > 0 {
		why += fmt.Sprintf(" or commit at %.0f%% or more", r.KillCommit)
	}
	return why + fmt.Sprintf(" for %s, and not back over %d MB free in between", r.killFor(), max(r.KillRecover, r.KillFree)/MB)
}

// maxPeakKeys is how many commands' peaks are kept; peakRuns how many of a
// command's last runs its learned peak is the median of (the most until
// TODO #894).
const (
	maxPeakKeys = 256
	peakRuns    = 3
)

// peakKey names r's command for its learned peak: its worktree's parent
// folder (neiro-wt) and the words that say what it builds (peakWords), the
// worktree's own folder taken out, so the same build in two worktrees of a
// repository, or written another way, is one (Circe, TODO #109).
func peakKey(r Request) string {
	cmd := r.Command
	wt := strings.TrimSpace(r.Worktree)
	if wt != "" {
		cmd = strings.ReplaceAll(cmd, wt, "<worktree>")
		cmd = strings.ReplaceAll(cmd, strings.ReplaceAll(wt, "/", "\\"), "<worktree>")
	}
	return parentOf(wt) + "\t" + strings.Join(peakWords(cmd), " ")
}

// notABuild are the programs whose steps say nothing of a command's memory;
// wrappers are words before the program (export A=b, env A=b cargo ...).
var (
	notABuild = map[string]bool{"cd": true, "pushd": true, "popd": true, "echo": true, "printf": true,
		"export": true, "set": true, "unset": true, "true": true, "false": true, ":": true, "sleep": true,
		"tail": true, "head": true, "grep": true, "tee": true, "rm": true, "mkdir": true, "cat": true,
		"wc": true, "sort": true, "uniq": true, "ls": true, "pwd": true, "date": true, "test": true,
		"[": true, "exit": true, "trap": true, "source": true, ".": true, "sed": true, "awk": true,
		"cut": true, "tr": true, "cp": true, "mv": true, "touch": true,
		// Helpers a $(...) runs for a value (Hestia on #939): no build.
		"cygpath": true, "realpath": true, "readlink": true, "basename": true, "dirname": true, "nproc": true,
		"find": true, "which": true, "where": true, "type": true, "uname": true, "hostname": true,
		"whoami": true, "id": true, "seq": true, "expr": true, "jq": true}
	wrappers = map[string]bool{"export": true, "env": true, "time": true, "nice": true, "command": true, "exec": true,
		"timeout": true, "nohup": true, "stdbuf": true, "xargs": true} // the last four: Iris on #939
)

// peakWords are the words of a command that say what it builds: each
// step's program and arguments, sorted and without repeats. Left out is what
// does not change its memory: variables (export A=b, A=b cargo), steps such
// as cd, echo or rm, output filters (| tail), redirections, job counts
// (-j 4) and bare numbers.
func peakWords(cmd string) []string {
	seen := map[string]bool{}
	for _, step := range buildSteps(cmd) {
		for _, w := range step {
			seen[w] = true
		}
	}
	words := make([]string, 0, len(seen))
	for w := range seen {
		words = append(words, w)
	}
	sort.Strings(words)
	return words
}

// isRedirection is a redirection whose file is the next word: >, >>, 2>,
// &>, <; not 2>&1, which names no file.
func isRedirection(w string) bool {
	op := strings.Trim(w, "0123456789&")
	return (op == ">" || op == ">>" || op == "<") && !strings.Contains(w, ">&")
}

// isAssignment is a shell variable's assignment: NAME=value.
func isAssignment(w string) bool {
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

// isJobCount is a job count flag: -j, -j4, --jobs, --jobs=4.
func isJobCount(w string) bool {
	if w == "-j" || w == "--jobs" || strings.HasPrefix(w, "--jobs=") {
		return true
	}
	rest, ok := strings.CutPrefix(w, "-j")
	// -j8, or -j$J / -j$(nproc): a count all the same (TODO #939)
	return ok && rest != "" && (strings.Trim(rest, "0123456789") == "" || strings.HasPrefix(rest, "$"))
}

// Learn records the peak memory a run of r's command reached. A run that
// ended by itself measured it; a stopped or failed one only shows the peak
// is at least that, so it counts only when higher than what was learned.
// The learned peak is the median of the last runs (TODO #109, #894).
func (q *Queue) Learn(r Request, peak uint64, whole bool) {
	if peak == 0 {
		return
	}
	q.saving.Lock()
	defer q.saving.Unlock()
	q.mu.Lock()
	key := peakKey(r)
	runs, known := q.peaks[key]
	if !whole && known && peak <= slices.Max(runs) {
		q.mu.Unlock()
		return
	}
	if !q.knownLocked(key) {
		q.peakOrder = append(q.peakOrder, key)
	}
	q.peaks[key] = lastRuns(append(runs, peak))
	q.learnHeavyLocked(r, key, peak)
	q.learnKindLocked(r, peak, whole)
	q.trimPeaksLocked()
	file, protect, saved := q.peaksFile, q.protect, q.savedPeaksLocked()
	q.mu.Unlock()
	if file != "" {
		writePeaks(file, saved, protect)
	}
}

// knownLocked reports whether key has a learned peak or run time, so is in
// peakOrder.
func (q *Queue) knownLocked(key string) bool {
	_, peak := q.peaks[key]
	_, took := q.times[key]
	return peak || took
}

// Ran records how long a run of r's command took, from its start to its own
// end with exit 0 (a stopped or failed one says nothing of it); a queued
// slot's expected start is reckoned from these (TODO #202).
func (q *Queue) Ran(r Request, took time.Duration) {
	if took <= 0 {
		return
	}
	q.saving.Lock()
	defer q.saving.Unlock()
	q.mu.Lock()
	key := peakKey(r)
	if !q.knownLocked(key) {
		q.peakOrder = append(q.peakOrder, key)
	}
	q.times[key] = lastTimes(append(q.times[key], took))
	q.ranHereLocked(r, took)
	q.ranKindLocked(r, took)
	q.trimPeaksLocked()
	file, protect, saved := q.peaksFile, q.protect, q.savedPeaksLocked()
	q.mu.Unlock()
	if file != "" {
		writePeaks(file, saved, protect)
	}
}

// lastTimes keeps the last peakRuns run times.
func lastTimes(times []time.Duration) []time.Duration {
	if len(times) > peakRuns {
		times = times[len(times)-peakRuns:]
	}
	return times
}

// Took is the learned run time of r's command: the median of its last
// runs that ended with exit 0; false when none did (TODO #202).
func (q *Queue) Took(r Request) (time.Duration, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.tookLocked(r)
}

func (q *Queue) tookLocked(r Request) (time.Duration, bool) {
	times := slices.Clone(q.times[peakKey(r)])
	if len(times) == 0 {
		return 0, false
	}
	slices.Sort(times)
	return times[len(times)/2], true
}

// Expect says when the queued ticket id is expected to start, from the
// learned run times: "expected in about 12 min"; "no estimate yet" when a
// run it waits for has none; empty when it waits for the machine, not a
// slot (its why says what), or is not queued (Zeus #4812, TODO #202).
func (q *Queue) Expect(id int) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	t, ok := q.tickets[id]
	if !ok || t.State != Queued || q.held || q.pausedOutLocked(t) {
		return ""
	}
	if (t.Class == Heavy && (q.passesLocked(t) || q.shortHeavyLocked(t))) || q.shortLocked(t) {
		return "" // a small or short one goes as memory allows, not for a place (Dionysus)
	}
	start, known := q.startLocked(t)
	switch {
	case !known:
		return "no estimate yet"
	case start <= 0:
		return ""
	}
	return "expected in about " + aboutMinutes(start)
}

// startLocked is how long from now the queued t waits for a place in its
// class: the runs going end at their learned times (at least a minute from
// now while they run), and each run ahead of it takes its own; false when
// one of them has no learned time. A quiet run waits for every run.
func (q *Queue) startLocked(t *Ticket) (time.Duration, bool) {
	places := q.rules.MaxLight
	if p := q.rules.PlainLight; p > 0 && p < places {
		places = p // the places past it open as memory allows: no promise
	}
	// In lanes mode a heavy run waits for its own lane's runs only (TODO #985).
	laned := q.rules.Lanes() && t.Class == Heavy
	sameLane := func(x *Ticket) bool { return !laned || q.laneOf(x) == q.laneOf(t) }
	switch t.Class {
	case Heavy:
		places = q.rules.MaxHeavy
		if laned {
			places = 1
			if !inMergeLane(t) {
				places = q.buildLanesLocked()
			}
		}
		if q.unclaimed > 0 && (!laned || !inMergeLane(t)) {
			return 0, false // builds outside the queue have no learned time
		}
	case Quiet:
		places = 1
	}
	now := q.now()
	var ends []time.Duration
	for _, g := range q.tickets {
		if g.State != Granted || (t.Class != Quiet && g.Class != t.Class) || !sameLane(g) {
			continue
		}
		if g.Seed && !t.Seed && t.Class == Heavy {
			continue // a seed yields to an agent's heavy run (Dionysus)
		}
		took, ok := q.tookLocked(g.Request)
		if !ok {
			return 0, false
		}
		ends = append(ends, max(took-now.Sub(g.Granted), time.Minute))
	}
	if t.Class == Quiet && len(ends) > 0 {
		ends = []time.Duration{slices.Max(ends)}
	}
	var clock time.Duration
	admit := func() time.Duration {
		slices.Sort(ends)
		for len(ends) >= max(places, 1) {
			clock = max(clock, ends[0])
			ends = ends[1:]
		}
		return clock
	}
	for _, w := range q.waitingLocked() {
		if w.ID == t.ID {
			break
		}
		if w.Class == Quiet && (t.Class == Heavy || q.quietNextLocked(w)) {
			return 0, false // it waits behind a quiet run, for every run
		}
		if w.Class != t.Class || !sameLane(w) {
			continue
		}
		took, ok := q.tookLocked(w.Request)
		if !ok {
			return 0, false
		}
		ends = append(ends, admit()+took)
	}
	return admit(), true
}

// aboutMinutes is a wait in whole minutes, rounded up: "1 min", "12 min",
// "1 h 5 min".
func aboutMinutes(d time.Duration) string {
	m := int((d + time.Minute - 1) / time.Minute)
	switch {
	case m < 60:
		return fmt.Sprintf("%d min", m)
	case m%60 == 0:
		return fmt.Sprintf("%d h", m/60)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

func lastRuns(runs []uint64) []uint64 {
	if len(runs) > peakRuns {
		runs = runs[len(runs)-peakRuns:]
	}
	return runs
}

// trimPeaksLocked keeps the newest maxPeakKeys commands.
func (q *Queue) trimPeaksLocked() {
	for len(q.peakOrder) > maxPeakKeys {
		delete(q.peaks, q.peakOrder[0])
		delete(q.times, q.peakOrder[0])
		delete(q.heavyKeys, q.peakOrder[0])
		delete(q.commitPeaks, q.peakOrder[0])
		q.peakOrder = q.peakOrder[1:]
	}
}

// savedPeaks is the peaks file: each command's key and its last runs'
// peaks in bytes, oldest first, the commands in the order first learned.
type savedPeaks struct {
	Peaks []savedPeak `json:"peaks"`
	// Worktrees are each worktree's last heavy runs' peaks (TODO #768).
	Worktrees []savedWorktree `json:"worktrees,omitempty"`
	// WorktreeTimes are the run times per worktree and command, in seconds,
	// oldest first (TODO #894).
	WorktreeTimes []savedTimes `json:"worktree_times,omitempty"`
	// Kinds are each command kind's peaks and times (TODO #894).
	Kinds []savedKind `json:"kinds,omitempty"`
}

type savedTimes struct {
	Key   string  `json:"key"`
	Times []int64 `json:"times"`
}

type savedWorktree struct {
	Worktree string   `json:"worktree"`
	Heavy    []uint64 `json:"heavy"`
}

type savedPeak struct {
	Key  string   `json:"key"`
	Runs []uint64 `json:"runs"`
	// Times are its last runs' times in seconds, oldest first (TODO #202).
	Times []int64 `json:"times,omitempty"`
	// Heavy: learned from a heavy run (TODO #768).
	Heavy bool `json:"heavy,omitempty"`
	// Commit are its last runs' commit peaks in bytes, where learned
	// (TODO #1378); an older file has none.
	Commit []uint64 `json:"commit,omitempty"`
}

func (q *Queue) savedPeaksLocked() savedPeaks {
	var saved savedPeaks
	for _, key := range q.peakOrder {
		p := savedPeak{Key: key, Runs: append([]uint64{}, q.peaks[key]...), Heavy: q.heavyKeys[key], Commit: append([]uint64(nil), q.commitPeaks[key]...)}
		for _, took := range q.times[key] {
			p.Times = append(p.Times, int64(took/time.Second))
		}
		saved.Peaks = append(saved.Peaks, p)
	}
	for _, wt := range q.wtOrder {
		saved.Worktrees = append(saved.Worktrees, savedWorktree{Worktree: wt, Heavy: append([]uint64{}, q.wtHeavy[wt]...)})
	}
	for _, key := range q.wtTimeOrder {
		st := savedTimes{Key: key}
		for _, took := range q.wtTimes[key] {
			st.Times = append(st.Times, int64(took/time.Second))
		}
		saved.WorktreeTimes = append(saved.WorktreeTimes, st)
	}
	saved.Kinds = q.savedKindsLocked()
	return saved
}

// writePeaks replaces file with saved, through a temporary file so a crash
// leaves the old one whole, which protect (nil: none) makes the user's own
// first. It is best effort: a failed write only loses what a restart would
// have kept.
func writePeaks(file string, saved savedPeaks, protect func(string) error) {
	data, err := json.MarshalIndent(saved, "", " ")
	if err != nil {
		return
	}
	tmp := file + ".tmp"
	if os.WriteFile(tmp, data, 0o600) != nil {
		return
	}
	if (protect != nil && protect(tmp) != nil) || os.Rename(tmp, file) != nil {
		_ = os.Remove(tmp)
	}
}

// KeepPeaks keeps the learned peaks in file: what it holds now is read, and
// it is written again after each Learn, so a restart does not forget them
// (Circe, TODO #109). A missing file is an empty one. protect (nil: none)
// makes each new copy the user's own, as the chat's secrets are (Apollo
// F18, TODO #121).
func (q *Queue) KeepPeaks(file string, protect func(string) error) error {
	q.saving.Lock()
	defer q.saving.Unlock()
	q.mu.Lock()
	q.peaksFile, q.protect = file, protect
	q.mu.Unlock()
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var saved savedPeaks
	if err := json.Unmarshal(data, &saved); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, p := range saved.Peaks {
		if len(p.Runs) == 0 && len(p.Times) == 0 {
			continue
		}
		if !q.knownLocked(p.Key) {
			q.peakOrder = append(q.peakOrder, p.Key)
		}
		if len(p.Runs) > 0 {
			q.peaks[p.Key] = lastRuns(p.Runs)
			if p.Heavy {
				q.heavyKeys[p.Key] = true
			}
		}
		if len(p.Commit) > 0 {
			q.setCommitPeaksLocked(p.Key, lastRuns(p.Commit))
		}
		var times []time.Duration
		for _, s := range p.Times {
			if s > 0 {
				times = append(times, time.Duration(s)*time.Second)
			}
		}
		if len(times) > 0 {
			q.times[p.Key] = lastTimes(times)
		}
	}
	for _, w := range saved.Worktrees {
		for _, peak := range w.Heavy {
			q.addWorktreeHeavyLocked(w.Worktree, peak)
		}
	}
	for _, st := range saved.WorktreeTimes {
		var times []time.Duration
		for _, s := range st.Times {
			if s > 0 {
				times = append(times, time.Duration(s)*time.Second)
			}
		}
		if len(times) == 0 || st.Key == "" {
			continue
		}
		if _, ok := q.wtTimes[st.Key]; !ok {
			q.wtTimeOrder = append(q.wtTimeOrder, st.Key)
		}
		q.wtTimes[st.Key] = lastTimes(times)
	}
	q.loadKindsLocked(saved.Kinds)
	if len(saved.Kinds) == 0 {
		q.bootstrapKindsLocked()
	}
	q.trimPeaksLocked()
	return nil
}

// Peak is the learned peak of r's command; false when none of its runs in
// a slot has ended (since the peaks file was started).
func (q *Queue) Peak(r Request) (uint64, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.peakLocked(r)
}

func (q *Queue) peakLocked(r Request) (uint64, bool) {
	runs := q.peaks[peakKey(r)]
	if len(runs) == 0 {
		return 0, false
	}
	// The median of the last runs, not the most: one cold build must not set
	// the count for the incremental ones after it (Zeus #26393, TODO #894).
	return median(runs), true
}

// Measure records the memory a granted ticket's job holds now.
func (q *Queue) Measure(id int, mem uint64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if t, ok := q.tickets[id]; ok {
		t.Mem, t.Top = mem, max(t.Top, mem)
	}
}

// unknownSettle is how long a run with no learned peak runs before its own
// measures say what it may reach; unknownFloor the least it then counts at
// (TODO #377).
const (
	unknownSettle = 2 * time.Minute
	unknownFloor  = 2000 * MB
)

// unknownPeakLocked is what a granted run with no learned peak counts at:
// its class's unknown peak (UnknownHeavyPeak, UnknownLightPeak) for its
// first unknownSettle or until measured, then the most it has held so far and a quarter more,
// unknownFloor at least, never over the class's: a new 1 GB command no
// longer counts at 8 GB while it runs (Circe #8202, Zeus on TODO #377).
func (q *Queue) unknownPeakLocked(g *Ticket) uint64 {
	limit := q.rules.UnknownLightPeak
	if g.Class == Heavy {
		limit = q.rules.UnknownHeavyPeak
		if est, _, ok := q.estimateLocked(g.Request); ok {
			return min(limit, max(est, g.Top+g.Top/4)) // TODO #768
		}
	}
	if g.Top == 0 || g.Granted.IsZero() || q.now().Sub(g.Granted) < unknownSettle {
		return limit // not measured yet, or too soon to tell
	}
	return min(limit, max(g.Top+g.Top/4, unknownFloor))
}

// growthLocked is how much more the granted runs of class c may take
// before they reach their learned peaks; unknown is the first of them with
// no learned peak and no stand-in (standInLocked), nil when none.
func (q *Queue) growthLocked(c Class, share float64) (more uint64, unknown *Ticket) {
	var full uint64
	var shared []uint64
	for _, g := range q.tickets {
		if g.State != Granted || g.Class != c {
			continue
		}
		peak, ok := q.besideLocked(g.Request)
		if !ok {
			peak, ok = q.standInLocked(g)
		}
		if !ok {
			if unknown == nil || g.ID < unknown.ID {
				unknown = g
			}
			continue
		}
		if peak > g.Mem {
			if q.fullGrowth(g) {
				full += peak - g.Mem
			} else {
				shared = append(shared, peak-g.Mem)
			}
		}
	}
	return growthSum(full, shared, share, 1), unknown
}

// thirdHeavyLocked says why t cannot run beside the heavy runs going, one
// past MaxHeavy: the running heavy and light runs, which may still grow to
// their learned peaks, and t at its own must leave ThirdHeavyLeft free
// (Zeus, Circe; TODO #109, #195). A command with no learned peak, or a
// build outside the queue, is unknown, and unknown is no.
func (q *Queue) thirdHeavyLocked(t *Ticket) string {
	if q.unclaimed > 0 {
		return "one beside waits: the builds outside the queue have no learned peak"
	}
	own, ok := q.besideLocked(besideReq(t.Request))
	if !ok {
		return "one beside waits: this command has no learned peak yet (none of its runs in a slot has ended)"
	}
	more := own
	for _, c := range []Class{Heavy, Light} {
		grow, unknown := q.growthLocked(c, 1) // the third: cautious (TODO #972)
		if unknown != nil {
			return fmt.Sprintf("one beside waits: %s's running %s has no learned peak yet", who(unknown.Agent), strings.TrimSpace(string(c)+" run "+itemOf(unknown)))
		}
		more += grow
	}
	if free := q.last.Free; more+q.rules.ThirdHeavyLeft > free {
		return fmt.Sprintf("one beside would take %d MB more at their peaks (%d of it its own), leaving under %d of %d MB free", more/MB, own/MB, q.rules.ThirdHeavyLeft/MB, free/MB)
	}
	return ""
}

func itemOf(t *Ticket) string {
	if t.Item == "" {
		return ""
	}
	return "for " + t.Item
}

// Tickets lists the queue: granted first (oldest grant first), then the
// waiting ones in grant order.
func (q *Queue) Tickets() []Ticket {
	q.mu.Lock()
	defer q.mu.Unlock()
	var held []Ticket
	for _, t := range q.tickets {
		if t.State == Granted {
			held = append(held, *t)
		}
	}
	sort.Slice(held, func(i, j int) bool { return held[i].Granted.Before(held[j].Granted) })
	for _, t := range q.waitingLocked() {
		held = append(held, *t)
	}
	return held
}

// Ticket finds one ticket.
func (q *Queue) Ticket(id int) (Ticket, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t, ok := q.tickets[id]
	if !ok {
		return Ticket{}, false
	}
	return *t, true
}

// Why says why a queued ticket waits now; empty when it does not.
func (q *Queue) Why(id int) string {
	q.mu.Lock()
	defer q.mu.Unlock()
	t, ok := q.tickets[id]
	if !ok || t.State != Queued {
		return ""
	}
	return q.whyLocked(t)
}

// WhyWhen is Why with Expect after it, for the agent's reply, job_status
// and the page (TODO #202).
func (q *Queue) WhyWhen(id int) string {
	why := q.Why(id)
	if when := q.Expect(id); when != "" {
		why += "; " + when
	}
	if predicted := q.Predicted(id); predicted != "" && why != "" {
		why += "; " + predicted // TODO #894
	}
	return why
}

// Rules are the queue's limits.
func (q *Queue) Rules() Rules {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.rules
}

// Last is the latest sample, false before the first.
func (q *Queue) Last() (Sample, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.last, q.have
}
