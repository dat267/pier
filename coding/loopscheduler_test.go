package coding

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// `/loop` accepts a leading interval token, a trailing "every" clause, or
// neither, in which case the whole input is the prompt and the loop self-paces.
func TestParseLoopInput(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		interval time.Duration
		prompt   string
	}{
		{"leading minutes", "5m /babysit-prs", 5 * time.Minute, "/babysit-prs"},
		{"leading hours", "2h check the deploy", 2 * time.Hour, "check the deploy"},
		{"leading seconds", "30s run the tests", 30 * time.Second, "run the tests"},
		{"leading days", "1d rotate the logs", 24 * time.Hour, "rotate the logs"},
		{"trailing short", "check the deploy every 20m", 20 * time.Minute, "check the deploy"},
		{"trailing word", "run tests every 5 minutes", 5 * time.Minute, "run tests"},
		{"trailing singular", "run tests every 1 minute", time.Minute, "run tests"},
		{"trailing hours", "sync every 2 hours", 2 * time.Hour, "sync"},
		{"no interval", "check the deploy", 0, "check the deploy"},
		{"every is not a time", "check every PR", 0, "check every PR"},
		{"every with bad unit", "check every 5 parsecs", 0, "check every 5 parsecs"},
		{"interval alone is the prompt", "5m", 0, "5m"},
		{"leading interval wins", "5m check every 20m", 5 * time.Minute, "check every 20m"},
		{"extra spacing", "  5m   check  the  deploy  ", 5 * time.Minute, "check  the  deploy"},
		{"empty", "", 0, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			interval, prompt := ParseLoopInput(test.input)
			if interval != test.interval {
				t.Fatalf("interval = %v, want %v", interval, test.interval)
			}
			if prompt != test.prompt {
				t.Fatalf("prompt = %q, want %q", prompt, test.prompt)
			}
		})
	}
}

// The interval token multiplies an integer by a unit, and go's int64
// multiplication wraps silently. "999999999999h" therefore became a positive
// 2,003,763 hours instead of 114 million, and "10000000d" became negative, so
// /loop start armed a loop that fired far sooner than the user asked (or was
// rejected as a sub-minute interval). A token whose duration does not fit is not
// an interval: the input is then the whole prompt, exactly as for any other
// unrecognised token.
func TestParseLoopIntervalRejectsADurationThatOverflows(t *testing.T) {
	for _, test := range []struct {
		token string
		want  time.Duration
		ok    bool
	}{
		{"1d", 24 * time.Hour, true},
		{"106751d", 106751 * 24 * time.Hour, true},
		{"2562047h", 2562047 * time.Hour, true},
		{"9223372036s", 9223372036 * time.Second, true},
		{"106752d", 0, false},
		{"2562048h", 0, false},
		{"9223372037s", 0, false},
		{"999999999999h", 0, false},
		{"2000000d", 0, false},
		{"10000000d", 0, false},
	} {
		t.Run(test.token, func(t *testing.T) {
			got, ok := ParseLoopInterval(test.token)
			if ok != test.ok || got != test.want {
				t.Fatalf("ParseLoopInterval(%q) = %v, %v; want %v, %v", test.token, got, ok, test.want, test.ok)
			}
		})
	}
	// A trailing "every" clause goes through the same parser, so it refuses too,
	// and the input stays a prompt rather than arming a wrapped interval.
	for _, input := range []string{"sync every 2562048h", "sync every 2000000 days"} {
		if interval, prompt := ParseLoopInput(input); interval != 0 || prompt != input {
			t.Fatalf("ParseLoopInput(%q) = %v, %q; want no interval and the whole prompt", input, interval, prompt)
		}
	}
}

// D568: a self-paced /loop must not depend on the run remembering to arm the
// next one. Before this the wakeup was a plain one-shot: it fired once, left no
// job behind, and a run that ended without re-arming silently
// ended the loop, which is indistinguishable from a single /goal prompt. The job
// now re-arms itself at its own interval, so the loop repeats until stop clears
// it.
func TestSelfPacedWakeupReArmsItself(t *testing.T) {
	now := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	clock := now
	var fired []string
	scheduler := NewLoopScheduler(func() time.Time { return clock }, func(prompt string) {
		fired = append(fired, prompt)
	})
	defer scheduler.Stop()

	if _, err := scheduler.SetSelfPaced(0, LoopSelfPacedPrompt("check the deploy")); err != nil {
		t.Fatalf("SetSelfPaced: %v", err)
	}
	// The first run fires, and the loop stays armed at its interval.
	scheduler.fireDue()
	if len(fired) != 1 {
		t.Fatalf("fired = %v, want the first run", fired)
	}
	job, armed := scheduler.Job()
	if !armed || !job.SelfPaced {
		t.Fatalf("loop after the first run = %+v (%v), want one self-paced loop", job, armed)
	}
	if got := job.NextFire.Sub(now); got != LoopDefaultWakeupDelay {
		t.Fatalf("next fire = %v ahead, want the %v re-arm floor", got, LoopDefaultWakeupDelay)
	}

	// A run that never re-arms still repeats, one re-arm floor later.
	clock = now.Add(LoopDefaultWakeupDelay - time.Second)
	scheduler.fireDue()
	if len(fired) != 1 {
		t.Fatalf("fired before the interval elapsed: %v", fired)
	}
	clock = now.Add(LoopDefaultWakeupDelay)
	scheduler.fireDue()
	if len(fired) != 2 {
		t.Fatalf("fired = %d runs, want the loop to repeat without a wakeup call", len(fired))
	}

	// finish clears the loop and nothing re-arms it.
	scheduler.Clear()
	clock = now.Add(time.Hour)
	scheduler.fireDue()
	if len(fired) != 2 {
		t.Fatalf("a finished loop fired: %v", fired)
	}
	if job, armed := scheduler.Job(); armed {
		t.Fatalf("loop after finish = %+v", job)
	}
}

// D568: a self-paced loop is armed with delay 0 so its first run starts at once.
// Re-arming at that same delay made the job due on every scheduler pass: the
// timer found a zero wait, fired, re-armed at zero again, and spun, enqueuing a
// prompt per pass. The re-arm interval has a floor.
func TestSelfPacedWakeupReArmsWithAFloor(t *testing.T) {
	now := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	clock := now
	var fired []string
	scheduler := NewLoopScheduler(func() time.Time { return clock }, func(prompt string) {
		fired = append(fired, prompt)
	})
	defer scheduler.Stop()

	if _, err := scheduler.SetSelfPaced(0, LoopSelfPacedPrompt("check the deploy")); err != nil {
		t.Fatalf("SetSelfPaced: %v", err)
	}
	scheduler.fireDue()
	if len(fired) != 1 {
		t.Fatalf("fired = %v, want the first run", fired)
	}
	job, armed := scheduler.Job()
	if !armed {
		t.Fatal("the loop was not re-armed")
	}
	if got := job.NextFire.Sub(clock); got < LoopDefaultWakeupDelay {
		t.Fatalf("re-armed %v ahead, want at least %v", got, LoopDefaultWakeupDelay)
	}
	// It must not fire again on the next pass.
	scheduler.fireDue()
	if len(fired) != 1 {
		t.Fatalf("fired again immediately: %v", fired)
	}
}

// A scheduled prompt repeats at exactly the interval it was given: no cron step
// rounds it to a divisor of an hour any more, and a sub-minute interval is
// refused rather than silently promoted.
func TestLoopSchedulerAddUsesTheInterval(t *testing.T) {
	now := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return now }, nil)
	defer scheduler.Stop()
	for _, test := range []struct {
		interval time.Duration
		want     string
	}{
		{time.Minute, "Every 1 minute"},
		{5 * time.Minute, "Every 5 minutes"},
		{7 * time.Minute, "Every 7 minutes"},
		{45 * time.Minute, "Every 45 minutes"},
		{90 * time.Minute, "Every 90 minutes"},
		{24 * time.Hour, "Every 24 hours"},
	} {
		job, err := scheduler.Add(test.interval, "tick", 0)
		if err != nil {
			t.Fatalf("Add(%v): %v", test.interval, err)
		}
		if job.Interval != test.interval {
			t.Fatalf("Add(%v) stored %v", test.interval, job.Interval)
		}
		if job.HumanSchedule != test.want {
			t.Fatalf("Add(%v) schedule = %q, want %q", test.interval, job.HumanSchedule, test.want)
		}
		if !job.NextFire.Equal(now.Add(test.interval)) {
			t.Fatalf("Add(%v) fires at %v, want %v", test.interval, job.NextFire, now.Add(test.interval))
		}
		scheduler.Clear()
	}
	for _, bad := range []time.Duration{0, -time.Minute, 30 * time.Second} {
		if _, err := scheduler.Add(bad, "tick", 0); err == nil {
			t.Fatalf("Add(%v) was accepted, want an error", bad)
		}
	}
}

// A scheduled job fires once its minute arrives and stays scheduled: there are no
// one-off jobs.
func TestLoopSchedulerFiresAndDeletes(t *testing.T) {
	now := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	clock := now
	var fired []string
	scheduler := NewLoopScheduler(func() time.Time { return clock }, func(prompt string) {
		fired = append(fired, prompt)
	})
	defer scheduler.Stop()

	job, err := scheduler.Add(time.Minute, "tick", 0)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if job.HumanSchedule != "Every 1 minute" {
		t.Fatalf("human schedule = %q, want the plain phrase", job.HumanSchedule)
	}
	if _, ok := scheduler.Job(); !ok {
		t.Fatal("the loop was not armed")
	}

	// Not yet due: the next match is the following minute.
	scheduler.fireDue()
	if len(fired) != 0 {
		t.Fatalf("fired %v before the minute arrived", fired)
	}

	clock = now.Add(time.Minute)
	scheduler.fireDue()
	if len(fired) != 1 || fired[0] != "tick" {
		t.Fatalf("fired = %v, want one tick", fired)
	}
	if got, ok := scheduler.Job(); !ok || !got.NextFire.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("the loop did not re-arm: %+v (%v)", got, ok)
	}
}

// A recurring job stays scheduled and fires again on the next match.
func TestLoopSchedulerRecurringStays(t *testing.T) {
	now := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	clock := now
	var fired []string
	scheduler := NewLoopScheduler(func() time.Time { return clock }, func(prompt string) {
		fired = append(fired, prompt)
	})
	defer scheduler.Stop()

	if _, err := scheduler.Add(5*time.Minute, "poll", 0); err != nil {
		t.Fatalf("Add: %v", err)
	}
	for _, at := range []time.Time{now.Add(5 * time.Minute), now.Add(10 * time.Minute)} {
		clock = at
		scheduler.fireDue()
	}
	if want := []string{"poll", "poll"}; !slices.Equal(fired, want) {
		t.Fatalf("fired = %v, want %v", fired, want)
	}
	if _, ok := scheduler.Job(); !ok {
		t.Fatal("the loop stopped repeating")
	}
}

// One loop runs at a time: a second schedule retunes the loop the user already
// has going instead of arming a second one (D573), and Clear is how it ends.
func TestLoopSchedulerRemove(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	if _, err := scheduler.Add(24*time.Hour, "morning", 0); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := scheduler.Add(time.Hour, "afternoon", 0); err != nil {
		t.Fatalf("retuning the armed loop was refused: %v", err)
	}
	job, ok := scheduler.Job()
	if !ok || job.Prompt != "afternoon" || job.Interval != time.Hour {
		t.Fatalf("loop = %+v (%v), want the retuned one", job, ok)
	}
	scheduler.Clear()
	if _, ok := scheduler.Job(); ok {
		t.Fatal("Clear left a loop armed")
	}
	if _, err := scheduler.Add(time.Hour, "afternoon", 0); err != nil {
		t.Fatalf("a loop could not start after Clear: %v", err)
	}
}

// D577: pause holds the loop with its prompt and schedule, and resume re-arms it
// one interval from the moment of resuming, so a long pause does not fire a
// catch-up run. Neither cuts short a run already in flight: the pause belongs to
// the loop's clock, not to a turn.
func TestLoopSchedulerPauseAndResume(t *testing.T) {
	now := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	clock := now
	var fired []string
	scheduler := NewLoopScheduler(func() time.Time { return clock }, func(prompt string) {
		fired = append(fired, prompt)
	})
	defer scheduler.Stop()

	if scheduler.Pause() || scheduler.Resume() {
		t.Fatal("pause or resume reported a loop when none was armed")
	}
	if _, err := scheduler.Add(time.Minute, "poll", 0); err != nil {
		t.Fatal(err)
	}
	if scheduler.Resume() {
		t.Fatal("resume reported a running loop as paused")
	}
	if !scheduler.Active() {
		t.Fatal("a running loop is not active")
	}
	if !scheduler.Pause() {
		t.Fatal("pause refused a running loop")
	}
	if scheduler.Active() {
		t.Fatal("a paused loop is still active")
	}
	if scheduler.Pause() {
		t.Fatal("pause accepted an already paused loop")
	}
	job, armed := scheduler.Job()
	if !armed || !job.Paused || job.Prompt != "poll" {
		t.Fatalf("loop after pause = %+v (%v), want it held with its prompt", job, armed)
	}

	// A paused loop fires nothing, however far the clock moves.
	clock = now.Add(time.Hour)
	scheduler.FireDueForTest()
	if len(fired) != 0 {
		t.Fatalf("a paused loop fired %v", fired)
	}

	// Resume re-arms from now, not from when the interval lapsed.
	if !scheduler.Resume() {
		t.Fatal("resume refused a paused loop")
	}
	job, armed = scheduler.Job()
	if !armed || job.Paused || !job.NextFire.Equal(clock.Add(time.Minute)) {
		t.Fatalf("loop after resume = %+v (%v), want it due one minute later", job, armed)
	}
	if !scheduler.Active() {
		t.Fatal("a resumed loop is not active")
	}
	clock = clock.Add(time.Minute)
	scheduler.FireDueForTest()
	if len(fired) != 1 || fired[0] != "poll" {
		t.Fatalf("fired = %v, want the resumed run once", fired)
	}

	// Starting a loop replaces a paused one: the new schedule runs.
	if !scheduler.Pause() {
		t.Fatal("pause refused the running loop")
	}
	if _, err := scheduler.Add(time.Hour, "other", 0); err != nil {
		t.Fatal(err)
	}
	job, armed = scheduler.Job()
	if !armed || job.Paused || job.Prompt != "other" || job.Interval != time.Hour {
		t.Fatalf("loop after a start over a paused one = %+v (%v)", job, armed)
	}
}

// A refused schedule is an error rather than a silent no-op.
func TestLoopSchedulerRejectsBadSchedules(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()

	if _, err := scheduler.Add(30*time.Second, "x", 0); err == nil {
		t.Fatal("a sub-minute interval was accepted")
	}
	if _, err := scheduler.Add(0, "x", 0); err == nil {
		t.Fatal("a zero interval was accepted")
	}
	if _, err := scheduler.Add(time.Minute, "x", 0); err != nil {
		t.Fatalf("a valid schedule was refused: %v", err)
	}
}

// A session runs one loop, so there is no cap to reach: an attempt while one is
// armed retunes it rather than being refused by a limit of N (D573).
func TestLoopSchedulerCap(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	if _, err := scheduler.Add(24*time.Hour, "x", 0); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := scheduler.Add(time.Minute, "y", 0); err != nil {
		t.Fatalf("a retune was refused: %v", err)
	}
	if count := scheduler.Count(); count != 1 {
		t.Fatalf("count = %d, want 1", count)
	}
}

// D573: the agent retunes the loop it started instead of asking the user to
// finish it and start again. Add on an armed loop replaces the interval and the
// prompt, keeps the one slot and re-arms from now; the old cadence and prompt are
// gone. A loop the user is finishing is left alone: an override cannot undo the
// finish and leave a loop the user ended running.
func TestLoopSchedulerRetunesTheRunningLoop(t *testing.T) {
	now := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	clock := now
	var fired []string
	scheduler := NewLoopScheduler(func() time.Time { return clock }, func(prompt string) {
		fired = append(fired, prompt)
	})
	defer scheduler.Stop()
	if _, err := scheduler.Add(2*time.Hour, "maintenance, every 2 hours", 0); err != nil {
		t.Fatalf("Add: %v", err)
	}
	clock = now.Add(10 * time.Minute)
	if _, err := scheduler.Add(time.Minute, "maintenance, every minute", 0); err != nil {
		t.Fatalf("retuning the armed loop was refused: %v", err)
	}
	job, armed := scheduler.Job()
	if !armed || job.Interval != time.Minute || job.Prompt != "maintenance, every minute" {
		t.Fatalf("loop = %+v (%v), want one every minute with the new prompt", job, armed)
	}
	if !job.NextFire.Equal(clock.Add(time.Minute)) || !job.CreatedAt.Equal(clock) {
		t.Fatalf("retune left next=%v created=%v, want it re-armed from now", job.NextFire, job.CreatedAt)
	}

	// The new cadence is the one that fires, once, with the new prompt.
	clock = clock.Add(time.Minute)
	scheduler.fireDue()
	if len(fired) != 1 || fired[0] != "maintenance, every minute" {
		t.Fatalf("fired = %v, want the new prompt once", fired)
	}

	// A sub-minute retune is still refused, and a valid one replaces a paused
	// loop rather than leaving it paused.
	if !scheduler.Pause() {
		t.Fatal("pause refused the running loop")
	}
	if _, err := scheduler.Add(time.Second*30, "again", 0); err == nil {
		t.Fatal("a sub-minute retune was accepted")
	}
	if job, armed := scheduler.Job(); !armed || !job.Paused || job.Prompt != "maintenance, every minute" {
		t.Fatalf("loop = %+v (%v), want it still paused with its prompt", job, armed)
	}
	if _, err := scheduler.Add(time.Minute, "again", 0); err != nil {
		t.Fatalf("a retune over a paused loop was refused: %v", err)
	}
	if job, armed := scheduler.Job(); !armed || job.Paused || job.Prompt != "again" {
		t.Fatalf("loop = %+v (%v), want the new one running", job, armed)
	}
}

// Stop drops the jobs, so a closed session holds nothing.
func TestLoopSchedulerStopDropsJobs(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	scheduler.Start()
	if _, err := scheduler.Add(24*time.Hour, "x", 0); err != nil {
		t.Fatalf("Add: %v", err)
	}
	scheduler.Stop()
	if _, armed := scheduler.Job(); armed {
		t.Fatal("Stop left a loop armed")
	}
	if _, err := scheduler.Add(24*time.Hour, "x", 0); err == nil {
		t.Fatal("Add after Stop was accepted")
	}
}

// A job's maximum age ends a recurring schedule.
func TestLoopSchedulerMaxAge(t *testing.T) {
	now := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	clock := now
	var fired int
	scheduler := NewLoopScheduler(func() time.Time { return clock }, func(string) { fired++ })
	defer scheduler.Stop()
	if _, err := scheduler.Add(time.Minute, "tick", time.Minute); err != nil {
		t.Fatalf("Add: %v", err)
	}
	clock = now.Add(time.Minute)
	scheduler.fireDue()
	if fired != 1 {
		t.Fatalf("fired %d times, want 1", fired)
	}
	// Past the maximum age the job is gone rather than rescheduled forever.
	clock = now.Add(2 * time.Minute)
	scheduler.fireDue()
	if fired != 1 {
		t.Fatalf("fired %d times past the maximum age, want 1", fired)
	}
	if job, armed := scheduler.Job(); armed {
		t.Fatalf("loop = %+v after the maximum age, want none", job)
	}
}

// A job is in-memory only: adding one writes nothing, and a fresh scheduler
// (what the next process gets) knows nothing about it. The only trace a loop
// leaves after the TUI closes is the prompts it fired, which are ordinary input
// and so part of the transcript.
func TestLoopSchedulerPersistsNothing(t *testing.T) {
	manager, dir := newTestSession(t)
	scheduler := NewLoopScheduler(nil, nil)
	defer scheduler.Stop()
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, StreamFn: stubStreamFn, ConvertToLlm: ConvertToLlm,
		Model:         &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000},
		Tools:         []agent.AgentTool{testTool("read")},
		LoopScheduler: scheduler,
		LoopMaxAge:    LoopRecurringMaxAge,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()

	before := sessionFileContents(t, manager)
	if _, err := scheduler.Add(5*time.Minute, "poll the deploy", 0); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if after := sessionFileContents(t, manager); after != before {
		t.Fatalf("scheduling changed the session file:\n before %q\n after  %q", before, after)
	}
	// What the next process starts with.
	fresh := NewLoopScheduler(nil, nil)
	if _, armed := fresh.Job(); armed {
		fresh.Stop()
		t.Fatal("a new scheduler found a loop, so loops outlive the process")
	}
	fresh.Stop()

	// A fired prompt is the one durable trace: it goes through ordinary input,
	// so the transcript keeps it like a typed message.
	if err := session.PromptText(t.Context(), "poll the deploy"); err != nil {
		t.Fatalf("prompt: %v", err)
	}
	if got := sessionFileContents(t, manager); !strings.Contains(got, "poll the deploy") {
		t.Fatalf("a fired prompt did not reach the transcript:\n%s", got)
	}
}

// sessionFileContents reads the session file, or "" when none exists yet.
func sessionFileContents(t *testing.T, manager *SessionManager) string {
	t.Helper()
	path := manager.GetSessionFile()
	if path == "" {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		t.Fatalf("read session file: %v", err)
	}
	return string(raw)
}

// A day interval stays even across a month end: no calendar arithmetic is
// involved, so a 3-day or 7-day prompt just adds its interval.
func TestLoopSchedulerDayIntervalCrossesMonthEnd(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.Local)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, func(string) {})
	defer scheduler.Stop()
	for _, days := range []int{3, 7} {
		scheduler.Clear()
		if _, err := scheduler.Add(time.Duration(days)*24*time.Hour, "water the plants", 0); err != nil {
			t.Fatalf("Add(%d days): %v", days, err)
		}
		var runs []time.Time
		for range 5 {
			armed, ok := scheduler.Job()
			if !ok {
				t.Fatalf("%d days: the loop was not armed", days)
			}
			next := armed.NextFire
			runs = append(runs, next)
			clock = next
			scheduler.fireDue()
		}
		clock = time.Date(2026, time.November, 25, 10, 0, 0, 0, time.Local)
		for index := 1; index < len(runs); index++ {
			if want := runs[index-1].Add(time.Duration(days) * 24 * time.Hour); runs[index] != want {
				t.Fatalf("%d days: runs %v, gap %d ends at %v, want %v", days, runs, index, runs[index], want)
			}
		}
	}
}

// D537: a fire the host could not deliver because the agent was busy goes back,
// due again shortly. The loop is one job, so Postpone retimes the armed loop
// rather than adding a copy, and a cleared loop is not revived.
func TestLoopSchedulerPostpone(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	var fired []LoopJob
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	scheduler.SetFire(func(job LoopJob) { fired = append(fired, job) })
	if _, err := scheduler.Add(2*time.Minute, "poll", 0); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Minute)
	scheduler.fireDue()
	if len(fired) != 1 || fired[0].Prompt != "poll" {
		t.Fatalf("fired %+v, want the loop's run", fired)
	}
	if !scheduler.Postpone(5 * time.Second) {
		t.Fatal("Postpone refused the fired loop")
	}
	if !scheduler.Postpone(5 * time.Second) {
		t.Fatal("Postpone refused a second push-back")
	}
	job, armed := scheduler.Job()
	if !armed || !job.NextFire.Equal(clock.Add(5*time.Second)) {
		t.Fatalf("loop after postponing = %+v (%v)", job, armed)
	}
	clock = clock.Add(5 * time.Second)
	scheduler.fireDue()
	if len(fired) != 2 || fired[1].Prompt != "poll" {
		t.Fatalf("the postponed loop did not fire again with its prompt: %+v", fired)
	}
	// A cleared loop is not revived by a late Postpone.
	scheduler.Clear()
	if scheduler.Postpone(5 * time.Second) {
		t.Fatal("Postpone revived a cleared loop")
	}
}

// A wake-up that arrives long after the job was due must not fire once per missed
// match. The scheduler advanced NextFire by a single match from the previous
// match, so a machine that slept (or a process whose timer could not run) walked
// forward one interval per pass while the clock stood still: every pass found the
// job still due, nextWait stayed 0, and the timer loop spun as fast as it could,
// enqueuing a prompt each turn. A 2-hour suspend of a 5-minute job enqueued 24
// prompts and would have enqueued more had the timer not advanced.
func TestLoopSchedulerSuspendDoesNotReplayMissedFires(t *testing.T) {
	now := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	clock := now
	var fired int
	scheduler := NewLoopScheduler(func() time.Time { return clock }, func(string) { fired++ })
	defer scheduler.Stop()
	if _, err := scheduler.Add(5*time.Minute, "check the build", 0); err != nil {
		t.Fatalf("Add: %v", err)
	}

	// Suspended from 10:00 to 12:00: 24 matches fell due while nothing could run.
	clock = now.Add(2 * time.Hour)
	scheduler.fireDue()
	if fired != 1 {
		t.Fatalf("one wake-up fired %d prompts, want 1", fired)
	}
	// The job is rescheduled past the current time, so the timer waits instead of
	// spinning on a job that is still due.
	if wait, ok := scheduler.nextWait(); !ok || wait <= 0 {
		t.Fatalf("nextWait = %v (ok %v), want a future wait: the job is still due", wait, ok)
	}
	job, armed := scheduler.Job()
	if !armed {
		t.Fatal("the loop was dropped instead of rescheduled")
	}
	if !job.NextFire.After(clock) {
		t.Fatalf("NextFire = %v, want after %v", job.NextFire, clock)
	}
}
