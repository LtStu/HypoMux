//go:build !windows

package split

import (
	"time"
)

type unsupportedPriorityOps struct{}

// DefaultPriorityOps returns a stub that reports the platform limitation.
func DefaultPriorityOps() PriorityOps { return unsupportedPriorityOps{} }

func (unsupportedPriorityOps) SetMetric(int, int, bool) error { return ErrUnsupportedPlatform }

func (unsupportedPriorityOps) ReadMinimizeConnections() (uint32, bool, error) {
	return 0, false, ErrUnsupportedPlatform
}

func (unsupportedPriorityOps) WriteMinimizeConnections(uint32) error { return ErrUnsupportedPlatform }

func (unsupportedPriorityOps) DeleteMinimizeConnections() error { return ErrUnsupportedPlatform }

func (unsupportedPriorityOps) Now() time.Time { return time.Now() }
