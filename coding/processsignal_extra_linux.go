//go:build linux || android

package coding

import "syscall"

// extraSignalNames holds the SIG<NAME> spellings Node knows that this platform's
// syscall package defines but that do not exist everywhere the port builds for
// (SIGSTKFLT and SIGPWR are Linux-only), so they cannot live in the shared
// processsignal_unix.go map (D684).
var extraSignalNames = map[syscall.Signal]string{
	syscall.SIGSTKFLT: "SIGSTKFLT",
	syscall.SIGPWR:    "SIGPWR",
}
