// Package identity derives the stable machine fingerprint and client id
// WITHOUT admin privileges and WITHOUT writing to the disk. Systems without a
// machine-id (Android/Termux, some containers) fall back to a pseudo id built
// from uname(2) dimensions and the process UID.
package identity

import (
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"fmt"
	"strings"
)

// FingerprintHex returns hex(sha256(machineSecret)).
func FingerprintHex(secret []byte) string {
	s := sha256.Sum256(secret)
	return hex.EncodeToString(s[:])
}

// ClientID returns the 8-char human-friendly id:
// base32(sha256(secret))[:8], lowercase, no padding.
func ClientID(secret []byte) string {
	s := sha256.Sum256(secret)
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(s[:]))[:8]
}

// PseudoSecret builds the fallback used when the OS has no machine-id
// (Android/Termux, some containers). It is deliberately platform-neutral so
// every target can test it. uname should be a stable "sys|release|version|
// machine" string; uid separates app installs that share a firmware/kernel.
//
// This is a pseudo device id: identical devices with identical firmware AND
// the same app UID still collide. Persisting a random secret remains the only
// way to guarantee uniqueness without a privileged device API.
func PseudoSecret(uname, hostname string, uid int) []byte {
	return fmt.Appendf(nil, "she11-pseudo-v1:uname:%s|host:%s|uid:%d", uname, hostname, uid)
}
