//go:build linux

package identity

import (
	"strings"
	"syscall"
)

// unameFingerprint is the Go-native replacement for reading
// /proc/sys/kernel/osrelease, which Android denies to apps. The uname(2)
// syscall is unrestricted and returns the same fields without spawning a
// command (Termux does not necessarily ship an uname binary).
func unameFingerprint() string {
	var u syscall.Utsname
	if err := syscall.Uname(&u); err != nil {
		return ""
	}
	return strings.Join([]string{
		cstring(u.Sysname[:]),
		cstring(u.Release[:]),
		cstring(u.Version[:]),
		cstring(u.Machine[:]),
	}, "|")
}

func cstring(ca []int8) string {
	b := make([]byte, 0, len(ca))
	for _, c := range ca {
		if c == 0 {
			break
		}
		b = append(b, byte(c))
	}
	return string(b)
}
