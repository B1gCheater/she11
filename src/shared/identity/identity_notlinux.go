//go:build !windows && !linux

package identity

// unameFingerprint is unavailable on this platform. The pseudo identity still
// includes hostname and UID so it is at least distinct per install.
func unameFingerprint() string { return "" }
