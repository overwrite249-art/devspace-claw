package slots

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// A command's kind (TODO #894, Zeus #25924): its main build step, the
// script it runs and the script's arguments (build.cmd release), else the
// first step's program and arguments (make tidy-changed, kiri-tests-ui).
// Agents write each command line anew (a clang-format of some files first,
// a different grep after), so the line's own key (peakKey) is mostly new and
// its peak unknown; its kind is not. The kind's peaks and run times are
// learned per worktree and per -wt folder, and estimate a heavy command with
// no learned peak before anything else: this worktree's runs of the kind,
// else the folder's (their median), and only then the older levels, whose
// last is the median, never the most, of the folder's heavy commands (the
// most is the train's check: nothing fit beside it, and seven builds of
// seconds waited 20 min, Hestia on #894).

const (
	// kindRuns is how many runs of a kind a worktree keeps, kindFolderRuns
	// how many its -wt folder keeps (a median of them), maxKindKeys how
	// many kinds are kept in all.
	kindRuns       = 3
	kindFolderRuns = 9
	maxKindKeys    = 512
	// kindFloor is the least a kind's own runs in a worktree count at: an
	// incremental build there peaks low, and the memory rule stops one
	// that grows past what is free.
	kindFloor = 1000 * MB
	// maxKindArgs is how many of the script's arguments name its kind.
	maxKindArgs = 3
)

// lightSteps are programs whose step says nothing of a build's memory
// beside it (a formatter, git); a step through a variable ("$CF") or a
// subshell's opening word is not known either.
var lightSteps = map[string]bool{"git": true, "clang-format": true, "gofmt": true, "goimports": true}

// kindsOf are cmd's kinds: each build step's, in order, without repeats;
// the light ones left out (lightSteps).
func kindsOf(cmd string) []string {
	var kinds []string
	for _, step := range buildSteps(cmd) {
		kind := stepKind(step)
		if kind != "" && !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

// kindOf is cmd's first kind (its main step), empty when it has none.
func kindOf(cmd string) string {
	if kinds := kindsOf(cmd); len(kinds) > 0 {
		return kinds[0]
	}
	return ""
}

// stepKind is one build step's kind: the script it runs and the script's
// arguments, else its program and arguments; empty for a light step.
func stepKind(step []string) string {
	if len(step) == 0 {
		return ""
	}
	if script := scriptOf(step); script != "" {
		i := slices.IndexFunc(step, func(w string) bool { return baseName(w) == script })
		return kindWords(script, step[i+1:])
	}
	prog := strings.TrimSuffix(baseName(step[0]), ".exe")
	if lightSteps[prog] || strings.ContainsAny(prog, "$()") {
		return ""
	}
	kind := kindWords(prog, step[1:])
	if lightKinds[kind] {
		return ""
	}
	return kind
}

// lightKinds are steps that format or check the format: nothing of a
// build's memory, and a chain's peak must not land on them (format-check
// was estimated at 4985 MB from the builds it was chained with, Zeus F3 on
// TODO #939).
var lightKinds = map[string]bool{"make format": true, "make format-check": true, "make fmt": true}

// kindWords are a program and the arguments that say what it does: words,
// not flags, files or paths (release, debug, tidy-changed, check), at most
// maxKindArgs.
func kindWords(prog string, args []string) string {
	words := []string{prog}
	for _, a := range args {
		if len(words) > maxKindArgs {
			break
		}
		if a == "" || strings.HasPrefix(a, "-") || isCmdSwitch(a) || strings.ContainsAny(a, "/\\.=$'\"()*?") {
			continue
		}
		words = append(words, strings.ToLower(a))
	}
	return strings.Join(words, " ")
}

// kindKeys are a kind's keys for r: in its worktree and in its -wt folder;
// empty with no worktree.
func kindKeys(r Request, kind string) (here, folder string) {
	wt := strings.TrimSpace(r.Worktree)
	if kind == "" || wt == "" {
		return "", ""
	}
	return "wt " + wt + "\t" + kind, "folder " + parentOf(wt) + "\t" + kind
}

// rememberKindLocked keeps key among the newest maxKindKeys.
func (q *Queue) rememberKindLocked(key string) {
	_, peak := q.kindPeaks[key]
	_, took := q.kindTimes[key]
	if !peak && !took {
		q.kindOrder = append(q.kindOrder, key)
	}
	for len(q.kindOrder) > maxKindKeys {
		delete(q.kindPeaks, q.kindOrder[0])
		delete(q.kindTimes, q.kindOrder[0])
		q.kindOrder = q.kindOrder[1:]
	}
}

// learnKindLocked records a heavy run's peak under its heaviest kind, and,
// for a whole run (whole: it ended by itself and went the distance), under
// each other kind of it that has no runs yet as their first: a chain's peak
// is a ceiling for every step of it, and a kind that only runs in chains
// (make tidy-changed, the test binaries) would otherwise never learn and its
// declaration count forever (Hestia #30262, TODO #971).
func (q *Queue) learnKindLocked(r Request, peak uint64, whole bool) {
	if (r.Class != Heavy && !r.AskedHeavy) || peak == 0 {
		return
	}
	// A chain's peak is its heaviest step's (which one reached it is not
	// known): the kind with the biggest runs so far, here or in the folder,
	// else the first; the others keep their own (Zeus F3 on TODO #939: every
	// step got it, and a format-check inherited a build's 5 GB).
	kinds := kindsOf(r.Command)
	if len(kinds) == 0 {
		return
	}
	kind, most := kinds[0], uint64(0)
	for _, k := range kinds {
		here, folder := kindKeys(r, k)
		for _, runs := range [][]uint64{q.kindPeaks[here], q.kindPeaks[folder]} {
			if len(runs) > 0 && slices.Max(runs) > most {
				kind, most = k, slices.Max(runs)
			}
		}
	}
	here, folder := kindKeys(r, kind)
	if r.HalfJobs {
		here, folder = halfKeys(r, kind) // a run at half the jobs, apart (half.go, TODO #963)
	}
	if here == "" {
		return
	}
	q.rememberKindLocked(here)
	q.kindPeaks[here] = lastN(append(q.kindPeaks[here], peak), kindRuns)
	q.rememberKindLocked(folder)
	q.kindPeaks[folder] = lastN(append(q.kindPeaks[folder], peak), kindFolderRuns)
	if !whole {
		return // a stopped, failed or held run's peak is only a floor: no ceiling for the others
	}
	for _, k := range kinds {
		h, f := kindKeys(r, k)
		if r.HalfJobs {
			h, f = halfKeys(r, k)
		}
		if k == kind || len(q.kindPeaks[h]) > 0 || len(q.kindPeaks[f]) > 0 {
			continue
		}
		q.rememberKindLocked(h)
		q.kindPeaks[h] = []uint64{peak}
		q.rememberKindLocked(f)
		q.kindPeaks[f] = []uint64{peak}
	}
}

// ranKindLocked records a run's time under its kinds when it has one
// (several steps' times are not told apart).
func (q *Queue) ranKindLocked(r Request, took time.Duration) {
	kinds := kindsOf(r.Command)
	if len(kinds) != 1 || took <= 0 {
		return
	}
	here, folder := kindKeys(r, kinds[0])
	if here == "" {
		return
	}
	q.rememberKindLocked(here)
	q.kindTimes[here] = lastN(append(q.kindTimes[here], took), kindRuns)
	q.rememberKindLocked(folder)
	q.kindTimes[folder] = lastN(append(q.kindTimes[folder], took), kindFolderRuns)
}

func lastN[T any](runs []T, n int) []T {
	if len(runs) > n {
		runs = runs[len(runs)-n:]
	}
	return runs
}

func median[T int64 | uint64 | time.Duration](runs []T) T {
	sorted := slices.Clone(runs)
	slices.Sort(sorted)
	return sorted[len(sorted)/2]
}

// kindPeakLocked is one kind's peak for r: the median of its worktree's runs
// of it (kindFloor at least), else the median of its folder's that peaked
// at unknownFloor or more (a probe elsewhere says nothing of a build here).
func (q *Queue) kindPeakLocked(r Request, kind string) (uint64, string, bool) {
	here, folder := kindKeys(r, kind)
	if here == "" {
		return 0, "", false
	}
	if runs := q.kindPeaks[here]; len(runs) > 0 {
		peak := median(runs) // one cold build must not set it (Zeus #26393)
		return max(peak, kindFloor), fmt.Sprintf("%s's last runs here (%d MB)", kind, peak/MB), true
	}
	counted := slices.DeleteFunc(slices.Clone(q.kindPeaks[folder]), func(p uint64) bool { return p < unknownFloor })
	if len(counted) > 0 {
		peak := median(counted)
		return peak, fmt.Sprintf("%s's runs in %s (median %d MB)", kind, parentOf(r.Worktree), peak/MB), true
	}
	return 0, "", false
}

// kindEstimateLocked is a heavy request's peak by its kinds: the most of
// every build step's kind (Iris on 69945bf: a build then its tests peaks in
// the tests); all says every step's kind is known, else the caller takes the
// older levels too. False when no kind is known.
func (q *Queue) kindEstimateLocked(r Request) (peak uint64, how string, all, ok bool) {
	all = true
	for _, kind := range kindsOf(r.Command) {
		p, h, known := q.kindPeakLocked(r, kind)
		if !known {
			all = false
			continue
		}
		if !ok || p > peak {
			peak, how = p, h
		}
		ok = true
	}
	return peak, how, all, ok
}

// kindPredictLocked is how long r runs by its kind (a one-kind command):
// the median of its worktree's runs of it, else of its folder's.
func (q *Queue) kindPredictLocked(r Request, folderToo bool) (time.Duration, string, bool) {
	kinds := kindsOf(r.Command)
	if len(kinds) != 1 {
		return 0, "", false
	}
	here, folder := kindKeys(r, kinds[0])
	if times := q.kindTimes[here]; here != "" && len(times) > 0 {
		return median(times), fmt.Sprintf("%s's last %d run(s) here", kinds[0], len(times)), true
	}
	if times := q.kindTimes[folder]; folderToo && folder != "" && len(times) > 0 {
		return median(times), fmt.Sprintf("%s's last %d run(s) in %s", kinds[0], len(times), parentOf(r.Worktree)), true
	}
	return 0, "", false
}

// bootstrapKindsLocked fills the folders' kinds from the commands' learned
// peaks and times when the peaks file has no kinds yet (the first start with
// kind.go): a key's words are sorted, so only a key that runs a script gives
// its kind (the script and its other plain words: ./build.cmd release); the
// worktrees' kinds start empty.
func (q *Queue) bootstrapKindsLocked() {
	for _, key := range q.peakOrder {
		parent, words, _ := strings.Cut(key, "\t")
		fields := strings.Fields(words)
		i := slices.IndexFunc(fields, func(w string) bool { return isScript(baseName(w)) })
		if parent == "" || i < 0 {
			continue
		}
		folder := "folder " + parent + "\t" + kindWords(baseName(fields[i]), slices.Delete(slices.Clone(fields), i, i+1))
		if q.heavyKeys[key] && len(q.peaks[key]) > 0 {
			q.rememberKindLocked(folder)
			q.kindPeaks[folder] = lastN(append(q.kindPeaks[folder], q.peaks[key]...), kindFolderRuns)
		}
		if times := q.times[key]; len(times) > 0 {
			q.rememberKindLocked(folder)
			q.kindTimes[folder] = lastN(append(q.kindTimes[folder], times...), kindFolderRuns)
		}
	}
}

// savedKind is a kind's peaks (bytes) and times (seconds) in the peaks file.
type savedKind struct {
	Key   string   `json:"key"`
	Peaks []uint64 `json:"peaks,omitempty"`
	Times []int64  `json:"times,omitempty"`
}

func (q *Queue) savedKindsLocked() []savedKind {
	out := make([]savedKind, 0, len(q.kindOrder))
	for _, k := range q.kindOrder {
		s := savedKind{Key: k, Peaks: append([]uint64{}, q.kindPeaks[k]...)}
		for _, t := range q.kindTimes[k] {
			s.Times = append(s.Times, int64(t/time.Second))
		}
		out = append(out, s)
	}
	return out
}

func (q *Queue) loadKindsLocked(saved []savedKind) {
	for _, s := range saved {
		if s.Key == "" || (len(s.Peaks) == 0 && len(s.Times) == 0) {
			continue
		}
		q.rememberKindLocked(s.Key)
		keep := kindRuns
		if strings.HasPrefix(s.Key, "folder ") {
			keep = kindFolderRuns
		}
		if len(s.Peaks) > 0 {
			q.kindPeaks[s.Key] = lastN(slices.Clone(s.Peaks), keep)
		}
		var times []time.Duration
		for _, t := range s.Times {
			if t > 0 {
				times = append(times, time.Duration(t)*time.Second)
			}
		}
		if len(times) > 0 {
			q.kindTimes[s.Key] = lastN(times, keep)
		}
	}
}
