//go:build windows

package split

import (
	"math/bits"
	"syscall"

	"golang.org/x/sys/windows"
)

const ipUnicastInterface = 31

// bindInterface sets IP_UNICAST_IF (network byte order) or IPV6_UNICAST_IF
// (host byte order) before the socket is bound to an explicit source address.
// It mirrors the engine's socket control so both tools pin egress the same way.
func bindInterface(index int, ipv6 bool) func(string, string, syscall.RawConn) error {
	return func(_, _ string, raw syscall.RawConn) error {
		var controlErr error
		err := raw.Control(func(handle uintptr) {
			level, value := windows.IPPROTO_IPV6, index
			if !ipv6 {
				level = windows.IPPROTO_IP
				value = int(bits.ReverseBytes32(uint32(index)))
			}
			controlErr = windows.SetsockoptInt(windows.Handle(handle), level, ipUnicastInterface, value)
		})
		if err != nil {
			return err
		}
		return controlErr
	}
}
