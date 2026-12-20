package slots

import (
	"fmt"
	"path"
	"strings"
	"unicode"
)

// The estimate of a heavy command with no learned peak (TODO #768). Without
// one it counts at UnknownHeavyPeak (8000 MB), so a new command line of a
// build that peaks at 2.8 GB held the second heavy place shut with 9 GB free
// (Mike #18029). In order, the first that has an answer (after the
// command's kind, kind.go, TODO #894):
//  1. every build step runs a script (.cmd, .bat, .sh, .ps1, .py) with a
//     learned peak under any command: the most of them, of this worktree's
//     -wt folder's commands if any, else of another's (the reason names it);
//  2. this worktree's last heavy runs: the most of their peaks;
//  3. the -wt folder's heavy commands: the median of their learned peaks
//     (the most until TODO #894);
//  4. none: UnknownHeavyPeak, as before.
// A bare program (infinity-gen.exe, cargo) is no script: its arguments say
// what it takes, so it goes on to 2 (Iris on TODO #768). The memory rule
// still stops a run that grows past what is free.

// scriptExts are the file endings of a script, whose name says what it runs.
var scriptExts = []string{".cmd", ".bat", ".sh", ".ps1", ".py"}

// interpreters run the script named after their flags: bash x.sh,
// cmd //c x.cmd, python -B x.py, powershell -File x.ps1.
var interpreters = map[string]bool{"bash": true, "sh": true, "cmd": true, "python": true, "python3": true, "py": true,
	"pwsh": true, "powershell": true}

// scriptOf is the lower-case file name of the script a build step runs: its
// program, or an interpreter's first word past its flags; empty when it runs
// none (not a script named in an argument: git commit -m 'zones.cmd', Iris
// L1 on TODO #768).
func scriptOf(step []string) string {
	if len(step) == 0 {
		return ""
	}
	prog := baseName(step[0])
	if isScript(prog) {
		return prog
	}
	if !interpreters[strings.TrimSuffix(prog, ".exe")] {
		return ""
	}
	for _, w := range step[1:] {
		if strings.HasPrefix(w, "-") || isCmdSwitch(w) {
			continue
		}
		if base := baseName(w); isScript(base) {
			return base
		}
		return ""
	}
	return ""
}

func baseName(w string) string { return strings.ToLower(path.Base(strings.ReplaceAll(w, "\\", "/"))) }

func isScript(base string) bool {
	for _, ext := range scriptExts {
		if len(base) > len(ext) && strings.HasSuffix(base, ext) {
			return true
		}
	}
	return false
}

// isCmdSwitch is a cmd switch: /c, or //c as Git Bash passes it.
func isCmdSwitch(w string) bool {
	s := strings.TrimLeft(w, "/")
	return len(s) == 1 && len(w) > 1 && unicode.IsLetter(rune(s[0]))
}

// parentOf is a worktree's -wt folder: neiro-wt for neiro-wt/build-speed.
func parentOf(wt string) string {
	wt = strings.TrimSpace(wt)
	if i := strings.IndexAny(wt, "/\\"); i >= 0 {
		return wt[:i]
	}
	return wt
}

// learnHeavyLocked records a heavy run's peak for the estimates: its
// command is a heavy one, and its worktree's last heavy runs get it.
func (q *Queue) learnHeavyLocked(r Request, key string, peak uint64) {
	if r.Class != Heavy {
		return
	}
	q.heavyKeys[key] = true
	q.addWorktreeHeavyLocked(r.Worktree, peak)
}

// addWorktreeHeavyLocked adds a heavy run's peak to wt's last runs, keeping
// the newest maxPeakKeys worktrees.
func (q *Queue) addWorktreeHeavyLocked(wt string, peak uint64) {
	wt = strings.TrimSpace(wt)
	if wt == "" || peak == 0 {
		return
	}
	if _, ok := q.wtHeavy[wt]; !ok {
		q.wtOrder = append(q.wtOrder, wt)
	}
	q.wtHeavy[wt] = lastRuns(append(q.wtHeavy[wt], peak))
	for len(q.wtOrder) > maxPeakKeys {
		delete(q.wtHeavy, q.wtOrder[0])
		q.wtOrder = q.wtOrder[1:]
	}
}

// estimateLocked is what a heavy request with no learned peak may take, and
// what says so (for the reason text); false for a light one, or when
// nothing does.
func (q *Queue) estimateLocked(r Request) (uint64, string, bool) {
	if r.Class != Heavy {
		return 0, "", false
	}
	wt := strings.TrimSpace(r.Worktree)
	parent := parentOf(wt)
	kindPeak, kindHow, allKinds, byKind := q.kindEstimateLocked(r) // TODO #894: kind.go
	if byKind && allKinds {
		return kindPeak, kindHow, true
	}
	// A declaration (TODO #960) at the most of it and what else answers.
	if peak, how, ok := q.declaredLocked(r); ok {
		if byKind && kindPeak > peak {
			peak, how = kindPeak, kindHow
		}
		if older, olderHow, ok := q.olderEstimateLocked(r, wt, parent); ok && older > peak {
			peak, how = older, olderHow
		}
		return peak, how, true
	}
	if !byKind {
		return q.olderEstimateLocked(r, wt, parent)
	}
	// Some steps' kinds are known, others not: the most of both.
	if peak, how, ok := q.olderEstimateLocked(r, wt, parent); ok && peak > kindPeak {
		return peak, how, true
	}
	return kindPeak, kindHow, true
}

// olderEstimateLocked is the estimate's levels before kinds (TODO #768).
func (q *Queue) olderEstimateLocked(r Request, wt, parent string) (uint64, string, bool) {
	if peak, how, ok := q.scriptEstimateLocked(r.Command, parent); ok {
		return max(peak, unknownFloor), how, true
	}
	note := ""
	if runs := q.wtHeavy[wt]; wt != "" && len(runs) > 0 {
		if peak := countedMax(runs); peak > 0 {
			return max(peak, unknownFloor), fmt.Sprintf("this worktree's last heavy runs (%d MB)", peak/MB), true
		}
		note = fmt.Sprintf("; this worktree's runs peak under %d MB", unknownFloor/MB)
	}
	if parent == "" {
		return 0, "", false
	}
	// The median, not the most: the most is the folder's biggest build (a
	// train's whole check), which nothing fits beside (TODO #894).
	var peaks []uint64
	for _, key := range q.peakOrder {
		if from, _, _ := strings.Cut(key, "\t"); from == parent && q.heavyKeys[key] {
			if p := countedMax(q.peaks[key]); p > 0 {
				peaks = append(peaks, p)
			}
		}
	}
	if len(peaks) == 0 {
		return 0, "", false
	}
	mid := median(peaks)
	return max(mid, unknownFloor), fmt.Sprintf("the median of %s's heavy commands (%d MB%s)", parent, mid/MB, note), true
}

// countedMax is the most of peaks that count for an estimate: a run that
// peaked under unknownFloor did next to nothing (a probe, a git status), so
// it says nothing of what a build there takes, and the estimate looks
// further (Circe F1, TODO #771); 0 when none counts.
func countedMax(peaks []uint64) uint64 {
	var most uint64
	for _, p := range peaks {
		if p >= unknownFloor {
			most = max(most, p)
		}
	}
	return most
}

// scriptEstimateLocked is level 1: every build step of cmd runs a script
// with a learned peak; the most of them.
func (q *Queue) scriptEstimateLocked(cmd, parent string) (uint64, string, bool) {
	steps := buildSteps(cmd)
	if len(steps) == 0 {
		return 0, "", false
	}
	var most uint64
	var how string
	for _, step := range steps {
		script := scriptOf(step)
		if script == "" {
			return 0, "", false
		}
		peak, from, smallHere, ok := q.scriptPeakLocked(script, parent)
		if !ok {
			return 0, "", false
		}
		if peak > most {
			most = peak
			switch {
			case from == parent:
				how = fmt.Sprintf("%s's learned peak (%d MB)", script, peak/MB)
			case smallHere:
				how = fmt.Sprintf("%s's learned peak in %s (%d MB; its runs here peak under %d MB)", script, from, peak/MB, unknownFloor/MB)
			default:
				how = fmt.Sprintf("%s's learned peak in %s (%d MB)", script, from, peak/MB)
			}
		}
	}
	return most, how, true
}

// scriptPeakLocked is the most any command running script peaked at: of
// parent's commands if one did, else of another -wt folder's (from); of the
// heavy commands if any runs it, else of the light ones, whose runs can read
// low (Iris L2 on TODO #768). Peaks under unknownFloor do not count
// (countedMax); smallHere says parent had only such runs of it.
func (q *Queue) scriptPeakLocked(script, parent string) (peak uint64, from string, smallHere, ok bool) {
	peak, from, smallHeavy, ok := q.scriptPeakOfLocked(script, parent, true)
	if ok {
		return peak, from, smallHeavy, true
	}
	peak, from, smallLight, ok := q.scriptPeakOfLocked(script, parent, false)
	return peak, from, smallHeavy || smallLight, ok
}

func (q *Queue) scriptPeakOfLocked(script, parent string, heavy bool) (peak uint64, from string, smallHere, ok bool) {
	var same, other uint64
	var otherFrom string
	for _, key := range q.peakOrder {
		runs := q.peaks[key]
		if len(runs) == 0 || q.heavyKeys[key] != heavy {
			continue
		}
		kp, words, _ := strings.Cut(key, "\t")
		if !runsScript(words, script) {
			continue
		}
		p := countedMax(runs)
		switch {
		case p == 0:
			smallHere = smallHere || kp == parent
		case kp == parent:
			same = max(same, p)
		case p > other:
			other, otherFrom = p, kp
		}
	}
	if same > 0 {
		return same, parent, false, true
	}
	if other > 0 {
		return other, otherFrom, smallHere, true
	}
	return 0, "", smallHere, false
}

// runsScript reports whether a peak key's words name script. The key's
// words are sorted, so its steps are gone: any word counts.
func runsScript(words, script string) bool {
	for _, w := range strings.Fields(words) {
		if baseName(w) == script {
			return true
		}
	}
	return false
}
