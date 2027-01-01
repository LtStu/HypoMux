//go:build windows

package split

import (
	"syscall"

	"golang.org/x/sys/windows"
)

// detachedProcAttr starts the application in its own process group so closing
// the dashboard does not take the launched app down with it.
func detachedProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
}
