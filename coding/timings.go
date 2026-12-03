package coding

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

// Port of core/timings.ts: central startup timing instrumentation, enabled with
// PI_TIMING=1, captured once at initialization like upstream.
// SetTimingsEnabled remains a test override. `cmd` marks boot phases with Time
// and prints the table before entering the run loop, as upstream's main.ts does.

// TimingNamespace groups timings ("main" and "extensions" upstream).
type TimingNamespace string

const (
	// TimingMain is the default namespace.
	TimingMain TimingNamespace = "main"
	// TimingExtensions is the extension-loading namespace.
	TimingExtensions TimingNamespace = "extensions"
)

// timingEntry is one labeled measurement.
type timingEntry struct {
	Label string
	Ms    int64
}

type timingState struct {
	timings  []timingEntry
	lastTime time.Time
}

var (
	timingsMu               sync.Mutex
	timingNamespaces        = map[TimingNamespace]*timingState{}
	timingOrder             []TimingNamespace
	timingOut               io.Writer = os.Stderr
	timingNow                         = time.Now
	timingsEnabledVar                 = ""
	timingsEnabledAtStartup           = os.Getenv("PI_TIMING") == "1"
)

// SetTimingsOutput overrides the timings writer (defaults to stderr).
func SetTimingsOutput(writer io.Writer) {
	timingsMu.Lock()
	timingOut = writer
	timingsMu.Unlock()
}

// SetTimingsEnabled overrides the startup PI_TIMING flag; nil restores the
// value captured at package initialization.
func SetTimingsEnabled(enabled *bool) {
	timingsMu.Lock()
	if enabled == nil {
		timingsEnabledVar = ""
	} else if *enabled {
		timingsEnabledVar = "1"
	} else {
		timingsEnabledVar = "0"
	}
	timingsMu.Unlock()
}

func timingsEnabled() bool {
	timingsMu.Lock()
	override := timingsEnabledVar
	timingsMu.Unlock()
	if override != "" {
		return override == "1"
	}
	return timingsEnabledAtStartup
}

// ResetTimings starts a fresh timing namespace.
func ResetTimings(namespace TimingNamespace) {
	if !timingsEnabled() {
		return
	}
	timingsMu.Lock()
	// A Map.set on an existing key keeps its insertion position, so only a
	// first reset appends to the print order (upstream printTimings iterates
	// the namespace Map).
	if _, exists := timingNamespaces[namespace]; !exists {
		timingOrder = append(timingOrder, namespace)
	}
	timingNamespaces[namespace] = &timingState{lastTime: timingNow()}
	timingsMu.Unlock()
}

// Time records the elapsed time since the namespace's previous mark.
func Time(label string, namespace TimingNamespace) {
	if !timingsEnabled() {
		return
	}
	now := timingNow()
	timingsMu.Lock()
	state, ok := timingNamespaces[namespace]
	if !ok {
		state = &timingState{lastTime: now}
		timingNamespaces[namespace] = state
		timingOrder = append(timingOrder, namespace)
	}
	// Date.now() is an integer millisecond, and the reference stores and compares
	// those integers. Truncating the difference of two unrounded times instead
	// loses the extra millisecond whenever the endpoints straddle a boundary
	// (D686).
	state.timings = append(state.timings, timingEntry{
		Label: label,
		Ms:    now.Truncate(time.Millisecond).Sub(state.lastTime.Truncate(time.Millisecond)).Milliseconds(),
	})
	state.lastTime = now
	timingsMu.Unlock()
}

// PrintTimings writes every recorded namespace to the timings writer.
func PrintTimings() {
	if !timingsEnabled() {
		return
	}
	timingsMu.Lock()
	// Insertion order, as the reference's Map iteration: main is reset first at
	// startup, so it prints before extensions.
	namespaces := append([]TimingNamespace{}, timingOrder...)
	snapshots := make([]timingState, 0, len(namespaces))
	for _, namespace := range namespaces {
		state := timingNamespaces[namespace]
		snapshots = append(snapshots, timingState{timings: append([]timingEntry{}, state.timings...)})
	}
	// printTimings reads the Map and writes inline, which is safe in JavaScript
	// because it is single-threaded. Two Go callers printing at once would write
	// one io.Writer concurrently, so the write stays inside the lock; the only
	// caller it can block is another PrintTimings.
	defer timingsMu.Unlock()
	for index, namespace := range namespaces {
		printTimingGroup(timingOut, fmt.Sprintf("Startup Timings: %s", namespace), snapshots[index].timings)
	}
}

// printTimingGroup renders one namespace exactly as upstream does.
func printTimingGroup(writer io.Writer, title string, timings []timingEntry) {
	var printable []timingEntry
	for _, timing := range timings {
		if timing.Ms >= 0 {
			printable = append(printable, timing)
		}
	}
	if len(printable) == 0 {
		return
	}
	_, _ = fmt.Fprintf(writer, "\n--- %s ---\n", title)
	total := int64(0)
	for _, timing := range printable {
		_, _ = fmt.Fprintf(writer, "  %s: %dms\n", timing.Label, timing.Ms)
		total += timing.Ms
	}
	_, _ = fmt.Fprintf(writer, "  TOTAL: %dms\n", total)
	_, _ = fmt.Fprintf(writer, "%s\n\n", strings.Repeat("-", len(title)+8))
}

// AreExperimentalFeaturesEnabled reports PI_EXPERIMENTAL=1
// (core/experimental.ts).
func AreExperimentalFeaturesEnabled() bool {
	return os.Getenv("PI_EXPERIMENTAL") == "1"
}
