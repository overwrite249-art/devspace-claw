//go:build !linux && !windows

package slots

import "errors"

// ListProcesses cannot read the process table here.
func ListProcesses() ([]Proc, error) {
	return nil, errors.New("the process table is not read on this system")
}
