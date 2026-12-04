//go:build !windows

package identity

import (
	"os"
)

// MachineSecret returns a stable per-machine secret, readable without admin.
// Cascade: /etc/machine-id -> /var/lib/dbus/machine-id -> pseudo identity.
// The pseudo identity uses uname(2) dimensions plus the process UID, because
// Android exposes no machine-id and hides serials/MACs from apps.
func MachineSecret() ([]byte, error) {
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
			return append([]byte("linux:"), b...), nil
		}
	}
	hn, _ := os.Hostname()
	return PseudoSecret(unameFingerprint(), hn, os.Getuid()), nil
}
