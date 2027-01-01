//go:build !windows

package split

import (
	"context"
	"net"
	"time"
)

// ListAdapters is unsupported outside Windows: the split chain relies on
// Windows interface metrics, the connection policy and IP_UNICAST_IF.
func ListAdapters() ([]Adapter, error) { return nil, ErrUnsupportedPlatform }

// IPv4Metric is unsupported outside Windows.
func IPv4Metric(int) (int, bool, error) { return 0, false, ErrUnsupportedPlatform }

// SetIPv4Metric is unsupported outside Windows.
func SetIPv4Metric(int, int, bool) error { return ErrUnsupportedPlatform }

// IsElevated always returns false outside Windows.
func IsElevated() bool { return false }

// InterfaceCounters is unsupported outside Windows.
func InterfaceCounters(int) (uint64, uint64, error) { return 0, 0, ErrUnsupportedPlatform }

func (p Pinner) pinnedDialer(time.Duration, bool, bool) (*net.Dialer, error) {
	return nil, ErrUnsupportedPlatform
}

// DialPinned is unsupported outside Windows.
func (p Pinner) DialPinned(context.Context, string, string) (net.Conn, error) {
	return nil, ErrUnsupportedPlatform
}
