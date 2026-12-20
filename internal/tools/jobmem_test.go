package tools

import (
	"runtime"
	"testing"
	"time"
)

// TestTreeMemorySumsTheTreeAndSkipsReusedPids: the shell and its descendants
// count; a process listing the shell as parent while older than it does not
// (the pid was reused), nor do its children; an unreadable root is unknown.
func TestTreeMemorySumsTheTreeAndSkipsReusedPids(t *testing.T) {
	procs := map[int]struct {
		start int64
		bytes uint64
	}{
		10: {100, 1}, // the shell
		11: {110, 10},
		12: {120, 100}, // grandchild through 11
		13: {50, 1000}, // "child" of 10, older than it: a reused pid
		14: {130, 10000},
	}
	children := map[int][]int{10: {11, 13}, 11: {12}, 13: {14}}
	query := func(pid int) (int64, uint64, bool) {
		p, ok := procs[pid]
		return p.start, p.bytes, ok
	}
	for _, tc := range []struct {
		name string
		root int
		want uint64
		ok   bool
	}{
		{"whole tree", 10, 111, true},
		{"subtree", 11, 110, true},
		{"gone root", 99, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := treeMemory(tc.root, children, query)
			if got != tc.want || ok != tc.ok {
				t.Errorf("treeMemory(%d) = %d, %v; want %d, %v", tc.root, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestMembersMemorySumsTheJobObjectsProcesses: every member counts once,
// the shell among them, whatever its parent links; one gone since the list
// was read is left out; an unreadable shell is unknown (TODO #229).
func TestMembersMemorySumsTheJobObjectsProcesses(t *testing.T) {
	sizes := map[int]uint64{10: 1, 12: 100, 13: 1000}
	query := func(pid int) (int64, uint64, bool) { n, ok := sizes[pid]; return 0, n, ok }
	if got, ok := membersMemory(10, []int{10, 12, 13, 14}, query); !ok || got != 1101 {
		t.Errorf("membersMemory = %d, %v; want 1101, true", got, ok)
	}
	if _, ok := membersMemory(99, []int{12}, query); ok {
		t.Error("a gone shell was measured")
	}
}

func TestParseProcStat(t *testing.T) {
	// Field 5 (pgrp) is 4242, field 24 (rss) is 777; the name holds ") (".
	line := "4243 (go) (build) S 4242 4242 4242 0 -1 4194560 1 2 3 4 5 6 7 8 20 0 9 0 123 456789 777 18446744073709551615"
	group, rss, ok := parseProcStat(line)
	if !ok || group != 4242 || rss != 777 {
		t.Errorf("parseProcStat = %d, %d, %v; want 4242, 777, true", group, rss, ok)
	}
	for _, bad := range []string{"", "1 (x) S 1 2", "1 no-parens"} {
		if _, _, ok := parseProcStat(bad); ok {
			t.Errorf("parseProcStat(%q) accepted a short line", bad)
		}
	}
}

func TestFormatBytesAndShortFolder(t *testing.T) {
	for in, want := range map[uint64]string{1: "1 KB", 5 << 10: "5 KB", 300 << 20: "300 MB", 3 << 29: "1.5 GB"} {
		if got := formatBytes(in); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		`C:\Users\me\devspace-wt\job-owner`: "devspace-wt/job-owner",
		"/home/me/wt/a":                     "wt/a",
		"a":                                 "a",
		"":                                  "",
	} {
		if got := shortFolder(in); got != want {
			t.Errorf("shortFolder(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestRunningJobReportsItsMemory: where memory can be read, a running job's
// listing and status carry it, with its owner and folder.
func TestRunningJobReportsItsMemory(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("memory is not measured on " + runtime.GOOS)
	}
	j := startJobAs(t, "Builder", "sleep 20")
	var bytes uint64
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if bytes = j.summary(true).MemoryBytes; bytes > 0 {
			break
		}
	}
	if bytes == 0 {
		t.Fatal("a running job reports no memory")
	}
	if bytes > 64<<30 {
		t.Errorf("%d bytes for a sleep is not a working set", bytes)
	}
}
