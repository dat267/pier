//go:build linux || android

package coding

import (
	"syscall"
	"testing"
)

// Node's signal table (os.constants.signals, the reverse lookup libuv uses for
// `child.signalCode`) names signal 16 SIGSTKFLT and signal 30 SIGPWR on Linux.
// Both constants exist only on linux/android, so the shared //go:build unix map
// cannot name them and they fell back to Go's prose ("stack fault", "power
// failure"), which then reached the rpc-client exit report
// `Agent process exited (code=null signal=...)`. D684.
func TestProcessSignalNameUsesNodeNamesOnLinux(t *testing.T) {
	for _, tc := range []struct {
		signal syscall.Signal
		want   string
	}{
		{syscall.SIGSTKFLT, "SIGSTKFLT"},
		{syscall.SIGPWR, "SIGPWR"},
	} {
		if got := ProcessSignalName(tc.signal); got != tc.want {
			t.Errorf("ProcessSignalName(%d) = %q, want %q", int(tc.signal), got, tc.want)
		}
	}
}
