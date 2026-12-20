package slots

import (
	"slices"
	"strings"
)

// Half the jobs beside (Mike #29544, TODO #963): a heavy run granted beside
// another gets half the build jobs (the server's CMAKE_BUILD_PARALLEL_LEVEL,
// SLOT_JOBS, CARGO_BUILD_JOBS, GOFLAGS -p), so it peaks lower; its peaks are
// learned apart, under its kind's half key, and a run that would go beside
// counts at them once learned. Only a command whose every build step takes
// the slot's count and that sets none of its own (Request.JobsFollow; Iris,
// Hestia on the plan): a chain with a step that picks its own (make
// tidy-changed's run-clang-tidy, a test binary) would teach a half peak
// that is really that step's full one.

// halfSuffix marks a kind's key for its runs at half the jobs.
const halfSuffix = " /2"

// followKinds are the kinds known to take the slot's job count: a prefix of
// the kind ("build.cmd" for build.cmd release); zig only with -j$SLOT_JOBS.
var followKinds = []string{"build.cmd", "cmake", "go build", "go test", "go vet", "go install", "cargo"}

// FollowsSlotJobs reports whether every build step of cmd takes the job
// count the slot gives it (followKinds) or is a light one by its name (git,
// a formatter, make format); a step whose program is a variable or a
// subshell ($B/kiri-tests-ui.exe, "$CF") is not known, so cmd is not
// (Hestia m1 on dc93b2c). The server adds that it sets no count of its own.
func FollowsSlotJobs(cmd string) bool {
	steps := buildSteps(cmd)
	follows := false
	for _, step := range steps {
		kind := stepKind(step)
		if kind == "" {
			if strings.ContainsAny(step[0], "$()`") {
				return false
			}
			continue // a light step
		}
		if strings.HasPrefix(kind, "zig") && strings.Contains(cmd, "$SLOT_JOBS") {
			follows = true
			continue
		}
		if !slices.ContainsFunc(followKinds, func(p string) bool { return kind == p || strings.HasPrefix(kind, p+" ") }) {
			return false
		}
		follows = true
	}
	return follows
}

// besideReq is r as it would run beside another heavy run: at half the
// jobs when its command takes the slot's count.
func besideReq(r Request) Request {
	r.HalfJobs = r.JobsFollow
	return r
}

// halfKeys are a kind's half keys for r: in its worktree and its folder.
func halfKeys(r Request, kind string) (here, folder string) {
	here, folder = kindKeys(r, kind)
	if here == "" {
		return "", ""
	}
	return here + halfSuffix, folder + halfSuffix
}

// halfCountLocked is what r counts at by its kinds' half runs: per kind the
// most of its worktree's half runs, else its folder's; false unless every
// kind has some (then the full count stands: an unlearned half count is the
// full one, never less careful).
func (q *Queue) halfCountLocked(r Request) (uint64, bool) {
	kinds := kindsOf(r.Command)
	if !r.HalfJobs || len(kinds) == 0 {
		return 0, false
	}
	var most uint64
	for _, kind := range kinds {
		here, folder := halfKeys(r, kind)
		runs := q.kindPeaks[here]
		if len(runs) == 0 || freshBuild(r.Command) {
			runs = q.kindPeaks[folder]
		}
		if here == "" || len(runs) == 0 {
			return 0, false
		}
		most = max(most, max(slices.Max(runs), kindFloor))
	}
	return most, true
}
