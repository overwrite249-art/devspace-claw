//go:build !linux && !windows

package slots

import (
	"errors"
	"time"
)

// SystemSampler cannot read this system: the queue grants by the class
// limits alone.
type SystemSampler struct{}

// NewSystemSampler is a sampler that always fails here.
func NewSystemSampler(func() []string) *SystemSampler { return &SystemSampler{} }

// Sample reports that the machine cannot be read here.
func (*SystemSampler) Sample() (Sample, error) {
	return Sample{At: time.Now(), CPU: -1}, errors.New("memory and disk are not read on this system")
}
