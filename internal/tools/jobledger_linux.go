//go:build linux

package tools

import (
	"os"
	"strconv"
	"strings"
)

// processStart is when pid started, in clock ticks since boot (the 22nd
// field of /proc/<pid>/stat): with the pid, it names one process however
// often pids are reused. False when the process is gone.
func processStart(pid int) (string, bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false
	}
	// The command name, in parentheses, may hold spaces: the fields count
	// from after its last ")".
	text := string(data)
	end := strings.LastIndexByte(text, ')')
	if end < 0 {
		return "", false
	}
	fields := strings.Fields(text[end+1:])
	// Field 3 (the state) is fields[0]; field 22 (starttime) is fields[19].
	if len(fields) < 20 {
		return "", false
	}
	return fields[19], true
}
