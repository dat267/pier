//go:build linux

package coding

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// pi v1.4.0 utils/shell.ts runs `which`/`where` with `timeout: 5000` so a hung
// lookup is killed and treated as not found. The port must bound it too.
func TestFindExecutableOnPathTimesOut(t *testing.T) {
	stubDir := t.TempDir()
	stub := filepath.Join(stubDir, "which")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexec sleep 2\nprintf '/late/path\\n'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	previous := shellLookupTimeout
	shellLookupTimeout = 100 * time.Millisecond
	t.Cleanup(func() { shellLookupTimeout = previous })

	start := time.Now()
	got := findExecutableOnPath("tool")
	elapsed := time.Since(start)
	if got != "" {
		t.Fatalf("which output after the timeout = %q, want no path", got)
	}
	if elapsed > time.Second {
		t.Fatalf("lookup took %v, want it bounded by the timeout", elapsed)
	}
}

// D733: the lookup's budget is enforced on the clock, not only by cancelling
// the direct child. `which` is a shell script on many systems, so it can exit at
// once and leave a descendant holding stdout; `Output` then waits for the pipe
// to close and the call outlives its timeout, exactly as D731 found for the tmux
// capability probe. utils/shell.ts:66 aborts at the 5 s spawnSync timeout
// whatever the child does.
func TestFindExecutableOnPathGivesUpWhenAGrandchildHoldsStdout(t *testing.T) {
	stubDir := t.TempDir()
	stub := filepath.Join(stubDir, "which")
	// The direct child exits immediately; the background grandchild inherits
	// stdout and keeps it open well past the budget.
	script := "#!/bin/sh\n( exec sleep 3 ) &\nexit 0\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	previous := shellLookupTimeout
	shellLookupTimeout = 250 * time.Millisecond
	t.Cleanup(func() { shellLookupTimeout = previous })

	start := time.Now()
	got := findExecutableOnPath("tool")
	elapsed := time.Since(start)
	if got != "" {
		t.Fatalf("lookup with a held stdout = %q, want no path", got)
	}
	if elapsed > time.Second {
		t.Fatalf("lookup took %v, want it bounded by the timeout", elapsed)
	}
}
