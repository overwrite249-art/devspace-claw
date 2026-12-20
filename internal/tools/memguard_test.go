package tools

import (
	"path/filepath"
	"strings"
	"testing"

	"mcp_coder/internal/slots"
)

// A re-run must not write outside its folder (Hestia on #972).
func TestARerunsRedirectsStayInItsFolder(t *testing.T) {
	root := t.TempDir()
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"./build.cmd release > build/r.log 2>&1", true},
		{"make check >> build/check.log 2>/dev/null", true},
		{"go test ./... > " + filepath.ToSlash(filepath.Join(root, "x.log")), true},
		{"go test ./... > ../other/x.log", false},
		{"go test ./... > build/../../kiri/x.log", false},
		{"go test ./... > /c/Windows/x.log", false},
		{"go test ./... > \"$OUT\"", false},
		{"go test ./... > nul", true},
	} {
		if got := redirectsInside(c.cmd, root); got != c.want {
			t.Errorf("redirectsInside(%q) = %v, want %v", c.cmd, got, c.want)
		}
	}
}

// In lanes mode the guard picks the newest build-lane run that may run
// again, never one that may not while there is one (Iris #30808, TODO #980).
func TestTheLanesGuardPicksTheNewestRerunnableBuild(t *testing.T) {
	q, _ := withSlots(t)
	q.SetMode(slots.ModeLanes)
	older := slotBash(t, "Athena", "./build.cmd probe-980 > build/p.log 2>&1; sleep 20", "heavy")
	newer := slotBash(t, "Boreas", "make dist ZIP=1; sleep 20", "heavy")
	for _, id := range []string{older.JobID, newer.JobID} {
		if k, ok := backgroundJobs.lookup(id); ok {
			t.Cleanup(func() { k.kill(); <-k.done })
		} else {
			t.Fatalf("no job %s (both lanes should run them)", id)
		}
	}
	victim, forCheck := pickVictim(q, nil)
	if victim == nil || victim.id != older.JobID || forCheck {
		got := ""
		if victim != nil {
			got = victim.id
		}
		t.Fatalf("victim %q, want the rerunnable %s, not the newer make dist %s", got, older.JobID, newer.JobID)
	}
}

// In lanes mode the room's grant line names the lane (TODO #996).
func TestTheGrantLineNamesTheLane(t *testing.T) {
	for _, c := range []struct {
		ticket slots.Ticket
		want   string
	}{
		{slots.Ticket{Lane: "merge"}, " in the merge lane, with every core ("},
		{slots.Ticket{Lane: "build B", Beside: true}, " in build lane B, with half the cores ("},
		{slots.Ticket{Lane: "build A"}, " in build lane A, with every core ("},
		{slots.Ticket{Beside: true}, " beside the running heavy run, with "},
	} {
		if got := besideNote(c.ticket); !strings.HasPrefix(got, c.want) {
			t.Errorf("besideNote(%+v) = %q, want it to start %q", c.ticket.Lane, got, c.want)
		}
	}
}

// A stopped command that may run twice is asked again, at most twice in the
// window; one that may not, never (TODO #972).
func TestAStoppedRerunnableRunIsAskedAgainTwiceAtMost(t *testing.T) {
	_, said := withSlots(t)
	first := slotBash(t, "Athena", "./build.cmd probe-972 > build/p.log 2>&1", "heavy")
	j, ok := backgroundJobs.lookup(first.JobID)
	if !ok {
		t.Fatalf("no job %s", first.JobID)
	}
	j.kill()
	<-j.done
	var again []string
	for range 3 {
		again = append(again, requeueStopped(j))
	}
	if again[0] == "" || again[1] == "" || again[2] != "" {
		t.Errorf("re-queued as %q: want two, then none", again)
	}
	for _, id := range again[:2] {
		if k, ok := backgroundJobs.lookup(id); ok {
			k.kill()
			<-k.done
		}
	}
	dist := slotBash(t, "Athena", "make dist ZIP=1", "heavy")
	if k, ok := backgroundJobs.lookup(dist.JobID); ok {
		k.kill()
		<-k.done
		if id := requeueStopped(k); id != "" {
			t.Errorf("make dist re-queued as %s", id)
		}
	}
	_ = said
	_ = strings.TrimSpace
}
