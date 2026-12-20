//go:build replay

package slots

// A replay of a day's heavy runs through the queue (TODO #939): go test
// -tags replay -run TestReplay ./internal/slots/ with REPLAY_RUNS naming a JSON
// list of runs (at = start, waited, took in seconds, wt, cmd, peakMB). The
// machine is the 14 GB one at FREE_MB free with nothing running, each running
// heavy run holding its peak, the CPU 10% + 20% a heavy run; the queue learns
// in a first pass and is measured in a second.

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"testing"
	"time"
)

type replayRun struct {
	At     string   `json:"at"`
	Agent  string   `json:"agent"`
	Item   string   `json:"item"`
	Waited float64  `json:"waited"`
	Took   *float64 `json:"took"`
	Wt     string   `json:"wt"`
	Cmd    string   `json:"cmd"`
	PeakMB *float64 `json:"peakMB"`
}

type replayed struct {
	waits      []time.Duration
	most       int
	heavyTime  time.Duration // heavy run time summed
	lastFinish time.Time
	// REPLAY_BACKFILL: queued heavy runs behind the head that fit (samples),
	// of them backfill-able, of them with no prediction.
	blockedFits, backfills, unpredicted int
	why                                 []string
	low                                 int // samples under 1 GB free (TODO #972)
}

func TestReplay(t *testing.T) {
	file := os.Getenv("REPLAY_RUNS")
	if file == "" {
		t.Skip("REPLAY_RUNS names the runs")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var runs []replayRun
	if err := json.Unmarshal(data, &runs); err != nil {
		t.Fatal(err)
	}
	var known []float64
	for _, r := range runs {
		if r.PeakMB != nil {
			known = append(known, *r.PeakMB)
		}
	}
	slices.Sort(known)
	fallback := known[len(known)/2]
	for _, v := range []struct {
		places   int
		leftMB   uint64
		gap      time.Duration
		backfill bool
		slack    time.Duration
	}{{3, 3000, 45 * time.Second, false, 0}, {3, 3000, 45 * time.Second, true, 0}, {3, 3000, 45 * time.Second, true, time.Minute},
		{3, 3000, 45 * time.Second, true, 3 * time.Minute}} {
		places := v.places
		rules := DefaultRules()
		rules.MaxHeavyByMemory = places
		rules.BackfillHeavy, rules.BackfillSlack = v.backfill, v.slack
		rules.SecondHeavyLeft, rules.ThirdHeavyLeft, rules.MoreHeavyGap = v.leftMB*MB, min(v.leftMB, 2000)*MB, v.gap
		// REPLAY_GROWTH / REPLAY_LARGEST: the optimistic shares (TODO #972);
		// REPLAY_RAMP: a run reaches its peak over its first 60 %.
		if s, err := strconv.ParseFloat(os.Getenv("REPLAY_GROWTH"), 64); err == nil {
			rules.GrowthShare = s
		}
		if s, err := strconv.ParseFloat(os.Getenv("REPLAY_LARGEST"), 64); err == nil {
			rules.LargestShare = s
		}
		// REPLAY_MODE: lanes or estimate (TODO #980).
		rules.Mode = os.Getenv("REPLAY_MODE")
		q := NewQueue(rules, time.Now)
		replay(t, q, runs, fallback, 0) // learn
		got := replay(t, q, runs, fallback, 24*time.Hour)
		w := got.waits
		sort.Slice(w, func(i, j int) bool { return w[i] < w[j] })
		var sum time.Duration
		for _, d := range w {
			sum += d
		}
		t.Logf("MaxHeavyByMemory %d, SecondHeavyLeft %d MB, gap %s, backfill %v slack %s: %d heavy runs, wait median %s p90 %s max %s total %s; at most %d at once; the last ends %s; samples under 1 GB free %d",
			places, v.leftMB, v.gap, v.backfill, v.slack, len(w), w[len(w)/2].Round(time.Second), w[len(w)*9/10].Round(time.Second), w[len(w)-1].Round(time.Second),
			sum.Round(time.Minute), got.most, got.lastFinish.Format("15:04:05"), got.low)
		if os.Getenv("REPLAY_BACKFILL") != "" {
			t.Logf("  behind the head and fitting: %d samples, backfill-able %d, unpredicted %d", got.blockedFits, got.backfills, got.unpredicted)
			for _, w := range got.why {
				t.Logf("    %s", w)
			}
		}
	}
	var real []time.Duration
	for _, r := range runs {
		real = append(real, time.Duration(r.Waited*float64(time.Second)))
	}
	sort.Slice(real, func(i, j int) bool { return real[i] < real[j] })
	t.Logf("as it ran: wait median %s p90 %s max %s", real[len(real)/2], real[len(real)*9/10], real[len(real)-1])
}

// lastTicket is the newest ticket of r's agent and worktree.
func lastTicket(q *Queue, r Request) (Ticket, bool) {
	var last Ticket
	ok := false
	for _, tk := range q.Tickets() {
		if tk.Agent == r.Agent && tk.Worktree == r.Worktree && (!ok || tk.ID > last.ID) {
			last, ok = tk, true
		}
	}
	return last, ok
}

func replay(t *testing.T, q *Queue, runs []replayRun, fallbackMB float64, shift time.Duration) replayed {
	t.Helper()
	type live struct {
		id       int
		r        Request
		end      time.Time
		peak     uint64
		took     time.Duration
		asked    time.Time
		granted  bool
		finished bool
		start    time.Time
	}
	ramp := os.Getenv("REPLAY_RAMP") != ""
	var jobs []*live
	var first time.Time
	for _, r := range runs {
		at, err := time.Parse(time.RFC3339Nano, r.At)
		if err != nil {
			t.Fatal(err)
		}
		asked := at.Add(shift - time.Duration(r.Waited*float64(time.Second)))
		took := 30 * time.Second
		if r.Took != nil {
			took = time.Duration(*r.Took * float64(time.Second))
		}
		peak := fallbackMB
		if r.PeakMB != nil {
			peak = *r.PeakMB
		}
		jobs = append(jobs, &live{r: Request{Agent: r.Agent, Class: Heavy, Item: r.Item, Worktree: r.Wt, Command: r.Cmd, Lead: r.Item == "merge"},
			asked: asked, took: took, peak: uint64(peak) * MB})
		if first.IsZero() || asked.Before(first) {
			first = asked
		}
	}
	sort.Slice(jobs, func(i, j int) bool { return jobs[i].asked.Before(jobs[j].asked) })
	now := first
	q.now = func() time.Time { return now }
	var out replayed
	next := 0
	seenWhy := map[string]bool{}
	for step := 0; step < 5000; step++ {
		running := 0
		var held uint64
		for _, j := range jobs {
			if j.granted && !j.finished {
				if !now.Before(j.end) {
					j.finished = true
					q.Release(j.id)
					q.Learn(j.r, j.peak, true)
					q.Ran(j.r, j.took)
					if j.end.After(out.lastFinish) {
						out.lastFinish = j.end
					}
					continue
				}
				running++
				mem := j.peak
				if f := float64(now.Sub(j.start)) / (0.6 * float64(j.took)); ramp && f < 1 {
					mem = uint64(float64(j.peak) * max(f, 0.1))
				}
				held += mem
				q.Measure(j.id, mem)
			}
		}
		out.most = max(out.most, running)
		free := uint64(8200) * MB
		if held+500*MB < free {
			free -= held
		} else {
			free = 500 * MB
		}
		if free < 1000*MB && shift > 0 {
			out.low++ // where the guard would have stopped a run
		}
		s := Sample{At: now, Free: free, Total: 14000 * MB, Commit: 40, CPU: float64(min(100, 10+20*running)),
			SystemDisk: Disk{Name: "C:", Free: 40 * GB, Total: 256 * GB}, CommitFree: 12000*MB - min(held, 12000*MB), CommitKnown: true}
		q.Observe(s)
		if os.Getenv("REPLAY_BACKFILL") != "" && shift > 0 && q.rules.BackfillHeavy {
			q.mu.Lock()
			waiting := q.waitingLocked()
			for i, w := range waiting {
				if i == 0 || w.Class != Heavy {
					continue
				}
				fits := q.refusalLocked(w) == ""
				_, _, predicted := q.predictLocked(w.Request)
				out.blockedFits += map[bool]int{true: 1}[fits]
				out.backfills += map[bool]int{true: 1}[fits && q.backfillLocked(w)]
				out.unpredicted += map[bool]int{true: 1}[fits && !predicted]
				if fits && predicted && !q.backfillLocked(w) && len(out.why) < 12 {
					took, _, _ := q.predictLocked(w.Request)
					start, ok := q.headStartLocked(waiting[0])
					running, overdue := 0, 0
					for _, g := range q.tickets {
						if g.State == Granted && g.Class == Heavy {
							running++
							if p, _, k := q.predictLocked(g.Request); k && !g.Granted.Add(p).After(q.now()) {
								overdue++
							}
						}
					}
					out.why = append(out.why, fmt.Sprintf("took %s, head start in %s (%v), running %d, overdue %d", took.Round(time.Second), start.Sub(q.now()).Round(time.Second), ok, running, overdue))
				}
			}
			q.mu.Unlock()
		}
		if running == 2 && shift > 0 && q.rules.MaxHeavyByMemory == 3 && q.rules.SecondHeavyLeft == 1500*MB && len(seenWhy) < 25 && os.Getenv("REPLAY_WHY") != "" {
			for _, tk := range q.Tickets() {
				if tk.State == Queued {
					why := q.Why(tk.ID)
					if !seenWhy[why] {
						seenWhy[why] = true
						t.Logf("free %d MB, %s waits: %s", free/MB, tk.Agent, why)
					}
					break
				}
			}
		}
		for next < len(jobs) && !jobs[next].asked.After(now) {
			j := jobs[next]
			next++
			q.Ask(j.r, func(tk Ticket) { // on a grant, wherever it comes from (Ask, Observe, Release)
				j.id = tk.ID
				if !j.granted {
					j.granted, j.end, j.start = true, now.Add(j.took), now
					out.waits = append(out.waits, now.Sub(j.asked))
				}
			})
			if tk, ok := lastTicket(q, j.r); ok {
				j.id = tk.ID
			}
		}
		done := next == len(jobs)
		for _, j := range jobs {
			done = done && j.finished
		}
		if done {
			return out
		}
		now = now.Add(8 * time.Second)
	}
	for _, j := range jobs {
		if !j.granted {
			t.Logf("never granted: %s %s: %s", j.r.Agent, j.r.Worktree, q.Why(j.id))
		}
	}
	t.Fatal(fmt.Sprintf("the replay didn't end; %d of %d asked", next, len(jobs)))
	return out
}
