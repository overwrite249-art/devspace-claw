package slots

import "slices"

// Commit peaks (Iris p1 on #1375, TODO #1378): Windows fails a run on its
// commit charge (error 1455, LLD's SystemResources) before RAM runs out, and
// a build's private bytes can pass its working set. Where the system reports
// a job's commit (Windows: the job object's peak, or its processes' private
// bytes), it is measured and learned beside the working set, and the merge
// checks' reserve is held against the commit limit with it; elsewhere the
// working-set counts stand in, as before.

// MeasureCommit records the commit charge a granted ticket's job holds now.
func (q *Queue) MeasureCommit(id int, commit uint64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if t, ok := q.tickets[id]; ok {
		t.Commit = commit
	}
}

// LearnCommit records the commit peak a run of r's command reached, as Learn
// does its working-set peak (a stopped or failed run's only a floor).
func (q *Queue) LearnCommit(r Request, peak uint64, whole bool) {
	if peak == 0 {
		return
	}
	q.saving.Lock()
	defer q.saving.Unlock()
	q.mu.Lock()
	key := peakKey(r)
	runs := q.commitPeaks[key]
	if !whole && len(runs) > 0 && peak <= slices.Max(runs) {
		q.mu.Unlock()
		return
	}
	if !q.knownLocked(key) {
		q.peakOrder = append(q.peakOrder, key)
	}
	q.setCommitPeaksLocked(key, lastRuns(append(runs, peak)))
	q.trimPeaksLocked()
	file, protect, saved := q.peaksFile, q.protect, q.savedPeaksLocked()
	q.mu.Unlock()
	if file != "" {
		writePeaks(file, saved, protect)
	}
}

func (q *Queue) setCommitPeaksLocked(key string, runs []uint64) {
	if q.commitPeaks == nil {
		q.commitPeaks = map[string][]uint64{}
	}
	q.commitPeaks[key] = runs
}

// CommitPeak is the most of r's command's learned commit peaks; false with
// none.
func (q *Queue) CommitPeak(r Request) (uint64, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.commitPeakLocked(r)
}

func (q *Queue) commitPeakLocked(r Request) (uint64, bool) {
	runs := q.commitPeaks[peakKey(r)]
	if len(runs) == 0 {
		return 0, false
	}
	return slices.Max(runs), true
}

// commitNow is what ticket g holds of the commit limit now: its measured
// commit, else its working set.
func commitNow(g *Ticket) uint64 {
	if g.Commit > 0 {
		return g.Commit
	}
	return g.Mem
}
