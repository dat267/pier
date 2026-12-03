//go:build !linux && !android

package coding

import "syscall"

// extraSignalNames is empty where SIGSTKFLT and SIGPWR do not exist (D684).
var extraSignalNames map[syscall.Signal]string
