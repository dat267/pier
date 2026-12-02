package coding

import (
	"os"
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
			if strings.TrimSpace(prompt) != test.prompt {
				t.Fatalf("prompt = %q, want %q", prompt, test.prompt)
			}
		})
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

	if _, err := scheduler.SetWakeup(0, LoopSelfPacedPrompt("check the deploy")); err != nil {
		t.Fatalf("SetWakeup: %v", err)
	}
	// The first run fires, and the job stays armed at its interval.
	scheduler.fireDue()
	if len(fired) != 1 {
		t.Fatalf("fired = %v, want the first run", fired)
	}
	jobs := scheduler.Jobs()
	if len(jobs) != 1 || !jobs[0].SelfPaced {
		t.Fatalf("jobs after the first run = %+v, want one self-paced job", jobs)
	}
	if got := jobs[0].NextFire.Sub(now); got != LoopDefaultWakeupDelay {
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

	// stop clears the loop and nothing re-arms it.
	scheduler.RemoveAll()
	clock = now.Add(time.Hour)
	scheduler.fireDue()
	if len(fired) != 2 {
		t.Fatalf("a stopped loop fired: %v", fired)
	}
	if jobs := scheduler.Jobs(); len(jobs) != 0 {
		t.Fatalf("jobs after stop = %+v", jobs)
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

	if _, err := scheduler.SetWakeup(0, LoopSelfPacedPrompt("check the deploy")); err != nil {
		t.Fatalf("SetWakeup: %v", err)
	}
	scheduler.fireDue()
	if len(fired) != 1 {
		t.Fatalf("fired = %v, want the first run", fired)
	}
	jobs := scheduler.Jobs()
	if len(jobs) != 1 {
		t.Fatalf("jobs = %+v, want the re-armed loop", jobs)
	}
	if got := jobs[0].NextFire.Sub(clock); got < LoopDefaultWakeupDelay {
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
		{90 * time.Minute, "Every 1 hour"},
		{24 * time.Hour, "Every 1 hour"},
	} {
		job, err := scheduler.Add(test.interval, "tick", 0)
		if err != nil {
			t.Fatalf("Add(%v): %v", test.interval, err)
		}
		if job.Interval != test.interval {
			t.Fatalf("Add(%v) stored %v", test.interval, job.Interval)
		}
		if !job.NextFire.Equal(now.Add(test.interval)) {
			t.Fatalf("Add(%v) fires at %v, want %v", test.interval, job.NextFire, now.Add(test.interval))
		}
		scheduler.RemoveAll()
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
	if got := scheduler.Jobs(); len(got) != 1 {
		t.Fatalf("jobs = %d, want 1", len(got))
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
	if got := scheduler.Jobs(); len(got) != 1 || !got[0].NextFire.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("the job did not re-arm: %+v", got)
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
	if len(fired) != 2 {
		t.Fatalf("fired = %v, want two", fired)
	}
	if got := scheduler.Jobs(); len(got) != 1 {
		t.Fatalf("recurring job left %d jobs, want 1", len(got))
	}
}

// Remove cancels a job, and an unknown id reports false.
func TestLoopSchedulerRemove(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	job, err := scheduler.Add(24*time.Hour, "morning", 0)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if !scheduler.Remove(job.ID) {
		t.Fatal("Remove reported the job missing")
	}
	if scheduler.Remove(job.ID) {
		t.Fatal("Remove reported a removed job as present")
	}
	if got := scheduler.Jobs(); len(got) != 0 {
		t.Fatalf("jobs = %d, want 0", len(got))
	}
}

// /loop finish lets the iteration that is already running reach its end and stops
// the loop after it, so a user who asks for it does not lose a turn's work. A
// job with no run in flight has no iteration to finish and goes at once.
func TestLoopSchedulerFinishAfterTheRunningIteration(t *testing.T) {
	now := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	clock := now
	var fired []string
	scheduler := NewLoopScheduler(func() time.Time { return clock }, func(prompt string) {
		fired = append(fired, prompt)
	})
	defer scheduler.Stop()

	// Not yet fired: nothing to finish, so it ends now.
	pending, err := scheduler.Add(time.Minute, "poll", 0)
	if err != nil {
		t.Fatal(err)
	}
	if deferred, ok := scheduler.Finish(pending.ID); !ok || deferred {
		t.Fatalf("Finish on an unfired job = (%v, %v), want (false, true)", deferred, ok)
	}
	if got := scheduler.Jobs(); len(got) != 0 {
		t.Fatalf("an unfired job survived Finish: %+v", got)
	}

	// Fired: the run is in flight, so the job waits for it to settle.
	running, err := scheduler.Add(time.Minute, "poll", 0)
	if err != nil {
		t.Fatal(err)
	}
	clock = now.Add(time.Minute)
	scheduler.fireDue()
	if len(fired) != 1 {
		t.Fatalf("fired = %v, want the running iteration", fired)
	}
	if deferred, ok := scheduler.Finish(running.ID); !ok || !deferred {
		t.Fatalf("Finish on a running job = (%v, %v), want (true, true)", deferred, ok)
	}
	jobs := scheduler.Jobs()
	if len(jobs) != 1 || !jobs[0].Finishing {
		t.Fatalf("jobs after Finish = %+v, want the finishing job still listed", jobs)
	}
	// The finishing job fires nothing more, even once its interval passes.
	clock = clock.Add(time.Hour)
	scheduler.fireDue()
	if len(fired) != 1 {
		t.Fatalf("a finishing loop fired again: %v", fired)
	}
	// The run settles, which is what removes it.
	scheduler.EndRun()
	if got := scheduler.Jobs(); len(got) != 0 {
		t.Fatalf("jobs after the last run settled = %+v", got)
	}
	if deferred, ok := scheduler.Finish(running.ID); ok || deferred {
		t.Fatal("Finish reported a removed job as present")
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

// The cap refuses a job past the limit instead of growing without bound.
func TestLoopSchedulerCap(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	for i := 0; i < loopMaxJobs; i++ {
		if _, err := scheduler.Add(24*time.Hour, "x", 0); err != nil {
			t.Fatalf("Add %d: %v", i, err)
		}
	}
	if _, err := scheduler.Add(24*time.Hour, "x", 0); err == nil {
		t.Fatalf("the %dth job was accepted past a cap of %d", loopMaxJobs+1, loopMaxJobs)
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
	if got := scheduler.Jobs(); len(got) != 0 {
		t.Fatalf("jobs after Stop = %d, want 0", len(got))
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
	if got := scheduler.Jobs(); len(got) != 0 {
		t.Fatalf("jobs = %d after the maximum age, want 0", len(got))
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
	if jobs := fresh.Jobs(); len(jobs) != 0 {
		fresh.Stop()
		t.Fatalf("a new scheduler found %d jobs, so jobs outlive the process", len(jobs))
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
		scheduler.RemoveAll()
		job, err := scheduler.Add(time.Duration(days)*24*time.Hour, "water the plants", 0)
		if err != nil {
			t.Fatalf("Add(%d days): %v", days, err)
		}
		var runs []time.Time
		for range 5 {
			next := scheduler.Jobs()[0].NextFire
			runs = append(runs, next)
			clock = next
			scheduler.fireDue()
		}
		clock = time.Date(2026, time.November, 25, 10, 0, 0, 0, time.Local)
		_ = job
		for index := 1; index < len(runs); index++ {
			if want := runs[index-1].Add(time.Duration(days) * 24 * time.Hour); runs[index] != want {
				t.Fatalf("%d days: runs %v, gap %d ends at %v, want %v", days, runs, index, runs[index], want)
			}
		}
	}
}

// D537: a fire the host could not deliver because the agent was busy goes back
// under its own id. It does not replace the self-paced wakeup the way SetWakeup
// would, a job already present is not duplicated, and a postponed wakeup is
// still the one the loop tool's stop clears.
func TestLoopSchedulerPostpone(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	var fired []LoopJob
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	scheduler.SetFire(func(job LoopJob) { fired = append(fired, job) })
	once, err := scheduler.Add(2*time.Minute, "one-shot from loop schedule", 0)
	if err != nil {
		t.Fatal(err)
	}
	wakeup, err := scheduler.SetWakeup(10*time.Minute, "the loop's wakeup")
	if err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Minute)
	scheduler.fireDue()
	if len(fired) != 1 || fired[0].ID != once.ID {
		t.Fatalf("fired %+v, want the one-shot job", fired)
	}
	// An interval job stays scheduled after its fire, so Postpone pushes back the
	// one already there rather than adding a second.
	if !scheduler.Postpone(fired[0], 5*time.Second) {
		t.Fatal("Postpone refused the fired job")
	}
	if !scheduler.Postpone(fired[0], 5*time.Second) {
		t.Fatal("Postpone refused a second push-back")
	}
	jobs := scheduler.Jobs()
	if len(jobs) != 2 || jobs[0].ID != once.ID || !jobs[0].NextFire.Equal(clock.Add(5*time.Second)) {
		t.Fatalf("jobs after postponing = %+v", jobs)
	}
	_ = wakeup
	clock = clock.Add(5 * time.Second)
	scheduler.fireDue()
	if len(fired) != 2 || fired[1].ID != once.ID {
		t.Fatalf("the postponed job did not fire again: %+v", fired)
	}
	// A postponed wakeup keeps its id, so stop still clears it and leaves the
	// interval job alone.
	clock = clock.Add(10 * time.Minute)
	scheduler.fireDue()
	if !scheduler.Postpone(fired[len(fired)-1], 5*time.Second) || !scheduler.Remove(wakeup.ID) || scheduler.Count() != 1 {
		t.Fatalf("a postponed wakeup was not cleared by stop: %+v", scheduler.Jobs())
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
	jobs := scheduler.Jobs()
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d, want 1", len(jobs))
	}
	if !jobs[0].NextFire.After(clock) {
		t.Fatalf("NextFire = %v, want after %v", jobs[0].NextFire, clock)
	}
}
