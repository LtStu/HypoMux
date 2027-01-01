//go:build !windows

package split

import "syscall"

func detachedProcAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{} }
