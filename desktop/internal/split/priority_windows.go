//go:build windows

package split

import (
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/windows/registry"
)

const (
	minimizePolicyKey   = `SOFTWARE\Policies\Microsoft\Windows\WcmSvc\GroupPolicy`
	minimizePolicyValue = "fMinimizeConnections"
)

// WindowsPriorityOps performs the real registry and IP Helper writes.
type WindowsPriorityOps struct{}

// DefaultPriorityOps returns the platform implementation.
func DefaultPriorityOps() PriorityOps { return WindowsPriorityOps{} }

func (WindowsPriorityOps) SetMetric(ifIndex int, metric int, auto bool) error {
	return SetIPv4Metric(ifIndex, metric, auto)
}

func (WindowsPriorityOps) Now() time.Time { return time.Now() }

// ReadMinimizeConnections reads fMinimizeConnections. exists is false when
// the policy value has never been set.
func (WindowsPriorityOps) ReadMinimizeConnections() (value uint32, exists bool, err error) {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, minimizePolicyKey, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	defer key.Close()
	raw, _, err := key.GetIntegerValue(minimizePolicyValue)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return uint32(raw), true, nil
}

func (WindowsPriorityOps) WriteMinimizeConnections(value uint32) error {
	key, _, err := registry.CreateKey(registry.LOCAL_MACHINE, minimizePolicyKey, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("%w（需要管理员权限）", err)
	}
	defer key.Close()
	return key.SetDWordValue(minimizePolicyValue, value)
}

func (WindowsPriorityOps) DeleteMinimizeConnections() error {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, minimizePolicyKey, registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%w（需要管理员权限）", err)
	}
	defer key.Close()
	if err := key.DeleteValue(minimizePolicyValue); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return fmt.Errorf("%w（需要管理员权限）", err)
	}
	return nil
}
