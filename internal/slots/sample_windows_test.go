//go:build windows

package slots

import (
	"slices"
	"testing"
	"time"
)

// Only the drives the server's folders are on are read, the system drive on
// every sample and the others once a minute: a USB disk counts as fixed,
// and reading every drive every 8 s kept it from sleeping (Demeter F2,
// TODO #88).
func TestOnlyTheServersDrivesAreRead(t *testing.T) {
	if got := driveNames([]string{`D:\Music`, `c:\work`, `d:\x`, `\\host\share\x`, `E:\`}, "C:"); !slices.Equal(got, []string{"D:", "E:"}) {
		t.Errorf("driveNames = %q; want D: and E: once each, no share, no system drive", got)
	}
	asked := 0
	s := NewSystemSampler(func() []string { asked++; return []string{`C:\x`} })
	now := time.Now()
	s.otherDisks(now)
	s.otherDisks(now.Add(10 * time.Second))
	if asked != 1 {
		t.Errorf("the other drives were read %d times in 10 s; once a minute", asked)
	}
	s.otherDisks(now.Add(61 * time.Second))
	if asked != 2 {
		t.Errorf("after a minute the other drives were read %d times; want again", asked)
	}
}
