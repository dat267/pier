package interactive

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/coding"
)

// /loop with an interval arms a cron job on the session's scheduler, and the
// status names the schedule.
func TestLoopCommandArmsCronJob(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := coding.NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	var status, failure string
	wiring := &CommandWiring{
		LoopScheduler: scheduler,
		ShowStatus:    func(message string) { status = message },
		ShowError:     func(message string) { failure = message },
	}

	wiring.HandleLoopCommand("start 5m check the deploy")
	if failure != "" {
		t.Fatalf("unexpected error: %s", failure)
	}
	job, armed := scheduler.Job()
	if !armed {
		t.Fatal("the loop was not armed")
	}
	if job.Prompt != "check the deploy" || job.Interval != 5*time.Minute {
		t.Fatalf("loop = %+v", job)
	}
	if want := "Loop started (Every 5 minutes)."; status != want {
		t.Fatalf("status = %q, want %q", status, want)
	}
}

// Without an interval /loop runs the prompt now instead of scheduling it.
func TestLoopCommandSelfPacedRunsNow(t *testing.T) {
	scheduler := coding.NewLoopScheduler(nil, nil)
	defer scheduler.Stop()
	var submitted []string
	wiring := &CommandWiring{
		LoopScheduler: scheduler,
		OnLoopPrompt:  func(prompt string) { submitted = append(submitted, prompt) },
		ShowStatus:    func(string) {},
		ShowError:     func(message string) { t.Fatalf("unexpected error: %s", message) },
	}
	wiring.HandleLoopCommand("start check the deploy")
	// The model is told it is in a self-paced loop (D537), or it runs once.
	if len(submitted) != 1 || submitted[0] != coding.LoopSelfPacedPrompt("check the deploy") {
		t.Fatalf("submitted = %q, want the noted prompt run once", submitted)
	}
	// The loop arms its own job so it re-arms itself until it is finished (D568):
	// the first run goes through the prompt seam, and the job carries the next.
	job, armed := scheduler.Job()
	if !armed || !job.SelfPaced {
		t.Fatalf("loop = %+v (%v), want the self-paced loop armed", job, armed)
	}
}

// D568: /loop must run the first prompt exactly once. Starting an idle loop ran
// it through the prompt seam and also armed a zero-delay wakeup, which fired at
// once, so every `/loop ...` began with two identical runs (confirmed live
// against a stub provider: two completions in the same second). The armed job
// carries the next run, one interval later.
func TestLoopCommandSelfPacedRunsOnceThenReArms(t *testing.T) {
	now := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	var fired []string
	scheduler := coding.NewLoopScheduler(func() time.Time { return now }, func(prompt string) {
		fired = append(fired, prompt)
	})
	defer scheduler.Stop()
	var submitted []string
	wiring := &CommandWiring{
		LoopScheduler: scheduler,
		OnLoopPrompt:  func(prompt string) { submitted = append(submitted, prompt) },
		ShowStatus:    func(string) {},
		ShowError:     func(message string) { t.Fatalf("unexpected error: %s", message) },
	}
	wiring.HandleLoopCommand("start count this run")
	if len(submitted) != 1 {
		t.Fatalf("submitted %d prompts, want the first run once", len(submitted))
	}
	job, armed := scheduler.Job()
	if !armed || !job.SelfPaced {
		t.Fatalf("loop = %+v (%v), want the self-paced loop armed", job, armed)
	}
	// The armed job is the next run, not a duplicate of the first.
	if got := job.NextFire.Sub(now); got != coding.LoopDefaultWakeupDelay {
		t.Fatalf("next run in %v, want %v", got, coding.LoopDefaultWakeupDelay)
	}
	// A zero-delay job would fire on the very next scheduler pass, which is the
	// duplicate run this guards against.
	scheduler.FireDueForTest()
	if len(fired) != 0 {
		t.Fatalf("the loop fired again at once: %q", fired)
	}
}

// A start with no prompt and an out-of-range interval are reported, not ignored.
func TestLoopCommandRejectsBadInput(t *testing.T) {
	scheduler := coding.NewLoopScheduler(nil, nil)
	defer scheduler.Stop()
	var failure string
	wiring := &CommandWiring{
		LoopScheduler: scheduler,
		ShowStatus:    func(string) {},
		ShowError:     func(message string) { failure = message },
	}

	failure = ""
	wiring.HandleLoopCommand("start")
	if failure == "" {
		t.Fatal("a start with no prompt was accepted")
	}

	// A sub-minute interval has no meaning for a prompt schedule.
	failure = ""
	wiring.HandleLoopCommand("start 30s too fast")
	if failure == "" {
		t.Fatal("a sub-minute interval was accepted")
	}
	if job, armed := scheduler.Job(); armed {
		t.Fatalf("a refused /loop started a loop: %+v", job)
	}
}

// A disabled loop feature says so, for the self-paced form too, instead of
// running a prompt the user turned off.
func TestLoopCommandReportsDisabledFeature(t *testing.T) {
	scheduler := coding.NewLoopScheduler(nil, nil)
	defer scheduler.Stop()
	var failure string
	var submitted []string
	wiring := &CommandWiring{
		LoopScheduler:      scheduler,
		OnLoopPrompt:       func(prompt string) { submitted = append(submitted, prompt) },
		LoopFeatureEnabled: func() bool { return false },
		ShowStatus:         func(string) {},
		ShowError:          func(message string) { failure = message },
	}
	for _, args := range []string{"start 5m check the deploy", "start check the deploy", "status"} {
		failure, submitted = "", nil
		wiring.HandleLoopCommand(args)
		if failure == "" {
			t.Fatalf("a disabled feature accepted %q", args)
		}
		if len(submitted) != 0 {
			t.Fatalf("a disabled feature ran %v", submitted)
		}
		if job, armed := scheduler.Job(); armed {
			t.Fatalf("a disabled feature started a loop: %+v", job)
		}
	}
}

// D577: the user drives the loop from the command without asking the agent.
// `start` arms or replaces it, `pause` holds it with its prompt intact, `resume`
// re-arms it and `status` describes it. A prompt is only read after `start`, so a
// prompt that begins with a subcommand's word still runs.
func TestLoopCommandStartsPausesResumesAndShows(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := coding.NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	var status, failure string
	var submitted []string
	wiring := &CommandWiring{
		LoopScheduler: scheduler,
		OnLoopPrompt:  func(prompt string) { submitted = append(submitted, prompt) },
		ShowStatus:    func(message string) { status = message },
		ShowError:     func(message string) { failure = message },
	}

	// A bare /loop takes no parameter: it reports the loop, like a bare /goal.
	wiring.HandleLoopCommand("")
	if status != "No loop is running." {
		t.Fatalf("a bare /loop with no loop = %q", status)
	}
	wiring.HandleLoopCommand("status")
	if status != "No loop is running." {
		t.Fatalf("status with no loop = %q", status)
	}
	wiring.HandleLoopCommand("start 5m check the deploy")
	if failure != "" {
		t.Fatalf("unexpected error: %s", failure)
	}
	// One loop runs at a time, so a second start retunes the loop the user
	// already has going instead of arming another (D573).
	failure = ""
	wiring.HandleLoopCommand("start 1h summarize the logs")
	if failure != "" {
		t.Fatalf("retuning the loop failed: %s", failure)
	}
	// Replacing the running loop says the same thing a first start does: the
	// schedule now armed is the one the user asked for (D581).
	if status != "Loop started (Every 1 hour)." {
		t.Fatalf("replace status = %q", status)
	}
	if job, armed := scheduler.Job(); !armed || job.Prompt != "summarize the logs" || job.Interval != time.Hour {
		t.Fatalf("loop = %+v (%v), want the retuned one", job, armed)
	}

	wiring.HandleLoopCommand("status")
	for _, want := range []string{"summarize the logs", "Every 1 hour"} {
		if !strings.Contains(status, want) {
			t.Fatalf("status lacks %q:\n%s", want, status)
		}
	}

	// Pause holds the loop: it keeps its prompt and its slot, and fires nothing.
	clock = clock.Add(30 * time.Minute)
	wiring.HandleLoopCommand("pause")
	if status != "The loop is paused. /loop resume starts it again." {
		t.Fatalf("pause said %q", status)
	}
	if job, armed := scheduler.Job(); !armed || !job.Paused {
		t.Fatalf("loop after pause = %+v (%v), want it held paused", job, armed)
	}
	wiring.HandleLoopCommand("pause")
	if status != "The loop is already paused." {
		t.Fatalf("a second pause said %q", status)
	}
	wiring.HandleLoopCommand("status")
	if status != "The loop is paused: summarize the logs" {
		t.Fatalf("status of a paused loop = %q", status)
	}

	// Resume re-arms it one interval from now, not from when it was paused, so a
	// long pause does not fire a catch-up run.
	wiring.HandleLoopCommand("resume")
	if want := "The loop resumes Every 1 hour, next " + loopNextRunLabel(clock.Add(time.Hour), clock) + ": summarize the logs"; status != want {
		t.Fatalf("resume said %q, want %q", status, want)
	}
	job, armed := scheduler.Job()
	if !armed || job.Paused || !job.NextFire.Equal(clock.Add(time.Hour)) {
		t.Fatalf("loop after resume = %+v (%v), want it due one interval later", job, armed)
	}
	wiring.HandleLoopCommand("resume")
	if status != "The loop is not paused." {
		t.Fatalf("a second resume said %q", status)
	}
	scheduler.Clear()
	wiring.HandleLoopCommand("pause")
	if status != "No loop is running." {
		t.Fatalf("pause with no loop said %q", status)
	}
	wiring.HandleLoopCommand("resume")
	if status != "No loop is running." {
		t.Fatalf("resume with no loop said %q", status)
	}

	// A prompt is read only after start, so one that begins with a subcommand's
	// word still runs. A self-paced start replaces the loop, so one still runs.
	failure, submitted = "", nil
	wiring.HandleLoopCommand("start list the open files")
	if len(submitted) != 1 || submitted[0] != coding.LoopSelfPacedPrompt("list the open files") || failure != "" {
		t.Fatalf("a prompt starting with list must run as a prompt: %v (error %q)", submitted, failure)
	}
}

// D580: start, pause and resume report through the notice channel the goal uses,
// so the result survives the run's own status updates; status stays a plain
// status answer and raises no notice.
func TestLoopCommandNoticesStartPauseAndResume(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := coding.NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	var notices, statuses []string
	wiring := &CommandWiring{
		LoopScheduler: scheduler,
		ShowStatus:    func(message string) { statuses = append(statuses, message) },
		LoopNotice:    func(message string) { notices = append(notices, message) },
		ShowError:     func(message string) { t.Fatalf("unexpected error: %s", message) },
	}
	wiring.HandleLoopCommand("start 5m poll the deploy")
	wiring.HandleLoopCommand("pause")
	wiring.HandleLoopCommand("resume")
	want := []string{
		"Loop started (Every 5 minutes).",
		"The loop is paused. /loop resume starts it again.",
		"The loop resumes Every 5 minutes, next " + loopNextRunLabel(clock.Add(5*time.Minute), clock) + ": poll the deploy",
	}
	if !slices.Equal(notices, want) {
		t.Fatalf("notices = %q, want %q", notices, want)
	}
	if len(statuses) != 0 {
		t.Fatalf("a noticed command also wrote a status line: %q", statuses)
	}
	wiring.HandleLoopCommand("status")
	if len(notices) != len(want) || len(statuses) != 1 {
		t.Fatalf("status raised %d notices and %d status lines, want none and one", len(notices), len(statuses))
	}
}

// An interval runs at exactly what was typed: no cron step rounds it, and the
// status reports it plainly.
func TestLoopCommandUsesTheTypedInterval(t *testing.T) {
	scheduler := coding.NewLoopScheduler(nil, nil)
	defer scheduler.Stop()
	var status string
	wiring := &CommandWiring{
		LoopScheduler: scheduler,
		ShowStatus:    func(message string) { status = message },
		ShowError:     func(message string) { t.Fatalf("unexpected error: %s", message) },
	}
	for input, want := range map[string]time.Duration{
		"start 7m check the deploy": 7 * time.Minute,
		"start 90m slow":            90 * time.Minute,
		"start 1d water the plants": 24 * time.Hour,
	} {
		wiring.HandleLoopCommand(input)
		job, armed := scheduler.Job()
		if !armed {
			t.Fatalf("%q scheduled nothing", input)
		}
		if job.Interval != want {
			t.Fatalf("%q repeats every %v, want %v", input, job.Interval, want)
		}
		if !strings.Contains(status, "Every") {
			t.Fatalf("%q: status %q does not name the schedule", input, status)
		}
	}
}

// D537: a run on another day names its day. The list printed only the clock, so
// a daily loop created at 10:00 read "next 00:00", which looks like a run in the
// past, and in 24-hour time beside a schedule written "12:00 AM".
func TestLoopStatusNamesTheDayOfALaterRun(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.Local)
	scheduler := coding.NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	var status string
	wiring := &CommandWiring{LoopScheduler: scheduler, OnLoopPrompt: func(string) {},
		ShowStatus: func(message string) { status = message }, ShowError: func(string) {}}
	for _, tc := range []struct{ input, want string }{
		{"start 5m check the deploy", "next 10:05 AM: check the deploy"},
		{"start 1d water the plants", "next tomorrow 10:00 AM: water the plants"},
		{"start 7d send the report", "next Wed Dec 2 10:00 AM: send the report"},
	} {
		scheduler.Clear()
		wiring.HandleLoopCommand(tc.input)
		wiring.HandleLoopCommand("status")
		if !strings.Contains(status, tc.want) {
			t.Fatalf("list of %q lacks %q:\n%s", tc.input, tc.want, status)
		}
	}
	// A loop the agent started can run days away.
	scheduler.Clear()
	if _, err := scheduler.Add(30*24*time.Hour, "pay the rent", 0); err != nil {
		t.Fatal(err)
	}
	wiring.HandleLoopCommand("status")
	if want := "next Fri Dec 25 10:00 AM: pay the rent"; !strings.Contains(status, want) {
		t.Fatalf("list lacks %q:\n%s", want, status)
	}
}

// D537: a loop can carry a multi-line prompt. The listing is one row, so the row
// shows the prompt's first line and marks the rest, instead of spilling the
// prompt's later lines under it as if they were more loops.
func TestLoopStatusKeepsTheLoopOnOneRow(t *testing.T) {
	scheduler := coding.NewLoopScheduler(func() time.Time { return time.Date(2026, time.November, 25, 10, 0, 0, 0, time.Local) }, nil)
	defer scheduler.Stop()
	var status string
	wiring := &CommandWiring{LoopScheduler: scheduler, OnLoopPrompt: func(string) {},
		ShowStatus: func(message string) { status = message }, ShowError: func(string) {}}
	if _, err := scheduler.Add(5*time.Minute, "Check the deploy.\n\n1. Read the logs\n2. Report failures", 0); err != nil {
		t.Fatal(err)
	}
	wiring.HandleLoopCommand("status")
	if lines := strings.Split(strings.TrimRight(status, "\n"), "\n"); len(lines) != 1 {
		t.Fatalf("one loop took %d lines:\n%s", len(lines), status)
	}
	if !strings.HasSuffix(status, ": Check the deploy. …") {
		t.Fatalf("the multi-line prompt's row = %q", status)
	}
	// A self-paced loop shows its prompt, not the note the model reads.
	scheduler.Clear()
	if _, err := scheduler.SetSelfPaced(time.Minute, coding.LoopSelfPacedPrompt("watch the queue")); err != nil {
		t.Fatal(err)
	}
	wiring.HandleLoopCommand("status")
	if !strings.HasSuffix(status, ": watch the queue") {
		t.Fatalf("the self-paced row = %q", status)
	}
}

// D537: a self-paced /loop typed during a run does not go into the message
// queue. Its first run waits in the scheduler, as a wakeup due now that fires
// once the agent is idle, and the status says so.
func TestLoopCommandSaysWhenTheFirstRunWaits(t *testing.T) {
	scheduler := coding.NewLoopScheduler(nil, nil)
	defer scheduler.Stop()
	session := &commandTestSession{}
	var status string
	var submitted []string
	wiring := &CommandWiring{LoopScheduler: scheduler, Session: session,
		OnLoopPrompt: func(prompt string) { submitted = append(submitted, prompt) },
		ShowStatus:   func(message string) { status = message }, ShowError: func(string) {}}
	wiring.HandleLoopCommand("start check the deploy")
	if !strings.HasPrefix(status, "Loop started.") || len(submitted) != 1 {
		t.Fatalf("an idle start said %q and submitted %q", status, submitted)
	}
	for _, busy := range []func(){func() { session.streaming = true }, func() { session.compacting = true }} {
		session.streaming, session.compacting, submitted = false, false, nil
		scheduler.Clear()
		busy()
		wiring.HandleLoopCommand("start check the deploy")
		if len(submitted) != 0 {
			t.Fatalf("a busy start submitted %q into the message queue", submitted)
		}
		job, armed := scheduler.Job()
		if !armed || !job.SelfPaced || job.Prompt != coding.LoopSelfPacedPrompt("check the deploy") {
			t.Fatalf("a busy start armed %+v (%v), want one wait for the noted prompt", job, armed)
		}
		if !strings.Contains(status, "once the agent is idle") {
			t.Fatalf("a busy start said %q", status)
		}
		// Its /loop status row says when it runs, not "Once, in 0 seconds".
		wiring.HandleLoopCommand("status")
		// No clock either: it runs when the agent is idle, not at a time.
		if !strings.Contains(status, "Once, when the agent is idle: check the deploy") || strings.Contains(status, "0 seconds") {
			t.Fatalf("a busy start listed as %q", status)
		}
	}
}

// D537: a fire never enters the message queue while the agent works. An interval
// job's fire is skipped (its next interval runs as usual); the self-paced loop is
// retried shortly, since skipping it would end the loop; an idle agent gets the
// prompt at once.
func TestLoopFireWaitsForAnIdleAgent(t *testing.T) {
	recurring := coding.LoopJob{Prompt: "poll"}
	once := coding.LoopJob{Prompt: "resume the loop", SelfPaced: true}
	for _, tc := range []struct {
		job       coding.LoopJob
		busy      bool
		submitted []string
		retried   []string
	}{
		{recurring, false, []string{"poll"}, nil},
		{once, false, []string{"resume the loop"}, nil},
		{recurring, true, nil, nil},
		{once, true, nil, []string{"resume the loop"}},
	} {
		var submitted, retried []string
		deliverLoopFire(tc.job, tc.busy,
			func(prompt string) { submitted = append(submitted, prompt) },
			func() { retried = append(retried, tc.job.Prompt) })
		if !slices.Equal(submitted, tc.submitted) || !slices.Equal(retried, tc.retried) {
			t.Fatalf("job %+v busy %v: submitted %q retried %q, want %q and %q",
				tc.job, tc.busy, submitted, retried, tc.submitted, tc.retried)
		}
	}
}

// /loop submits an idle agent's first self-paced run itself, so that job has a
// run in flight without a fire. Pausing holds the loop, so that run is not cut
// short and the loop can be resumed afterwards.
func TestLoopPauseKeepsTheFirstSelfPacedRun(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := coding.NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	var status string
	var submitted []string
	wiring := &CommandWiring{LoopScheduler: scheduler, Session: &commandTestSession{},
		OnLoopPrompt: func(prompt string) { submitted = append(submitted, prompt) },
		ShowStatus:   func(message string) { status = message }, ShowError: func(message string) { status = message }}

	wiring.HandleLoopCommand("start check the deploy")
	if len(submitted) != 1 || scheduler.Count() != 1 {
		t.Fatalf("the first run was not submitted, or no loop was armed: %v, %d", submitted, scheduler.Count())
	}
	wiring.HandleLoopCommand("pause")
	if status != "The loop is paused. /loop resume starts it again." {
		t.Fatalf("pause said %q", status)
	}
	job, armed := scheduler.Job()
	if !armed || !job.Paused {
		t.Fatalf("loop after pause = %+v (%v), want it held paused", job, armed)
	}
	// Resuming keeps the self-paced form, so the loop still re-arms itself.
	wiring.HandleLoopCommand("resume")
	job, armed = scheduler.Job()
	if !armed || job.Paused || !job.SelfPaced {
		t.Fatalf("loop after resume = %+v (%v), want the self-paced loop running", job, armed)
	}
	if !job.NextFire.Equal(clock.Add(coding.LoopDefaultWakeupDelay)) {
		t.Fatalf("resumed self-paced loop fires at %v, want one floor later", job.NextFire)
	}
}

// D577: text after start is a prompt, so "/loop start finish 1 2" starts a loop
// that runs it; text after pause, resume or status is a usage error rather than
// silently ignored.
func TestLoopWordsAfterASubcommand(t *testing.T) {
	scheduler := coding.NewLoopScheduler(nil, nil)
	defer scheduler.Stop()
	var errText string
	var submitted []string
	wiring := &CommandWiring{LoopScheduler: scheduler, Session: &commandTestSession{},
		OnLoopPrompt: func(prompt string) { submitted = append(submitted, prompt) },
		ShowStatus:   func(string) {}, ShowError: func(message string) { errText = message }}
	if _, err := scheduler.Add(5*time.Minute, "poll", 0); err != nil {
		t.Fatal(err)
	}
	// After start everything is a prompt, and a self-paced start replaces the
	// loop the user had going: there is still exactly one.
	wiring.HandleLoopCommand("start finish 1 2")
	if errText != "" || len(submitted) != 1 {
		t.Fatalf("start with a prompt: error %q, submitted %q", errText, submitted)
	}
	if job, armed := scheduler.Job(); !armed || !job.SelfPaced || job.Prompt != coding.LoopSelfPacedPrompt("finish 1 2") {
		t.Fatalf("loop = %+v (%v), want the one self-paced loop running the prompt", job, armed)
	}
	// The other subcommands take nothing else.
	for _, args := range []string{"pause now", "resume now", "status please"} {
		errText = ""
		wiring.HandleLoopCommand(args)
		if errText != loopUsage {
			t.Fatalf("/loop %q said %q, want the usage line", args, errText)
		}
	}
	if job, armed := scheduler.Job(); !armed || job.Paused {
		t.Fatalf("a rejected subcommand changed the loop: %+v (%v)", job, armed)
	}
}

// D577: a bare /loop names every subcommand, the same shapes the command hint
// lists, and refuses to guess that an unrecognised first word is a prompt.
func TestLoopUsageNamesTheSubcommands(t *testing.T) {
	var errText string
	wiring := &CommandWiring{LoopScheduler: coding.NewLoopScheduler(nil, nil), Session: &commandTestSession{},
		ShowStatus: func(string) {}, ShowError: func(message string) { errText = message }}
	defer wiring.LoopScheduler.Stop()
	for _, args := range []string{"5m check the deploy", "start", "stop", "pause now"} {
		errText = ""
		wiring.HandleLoopCommand(args)
		if errText != loopUsage {
			t.Fatalf("/loop %q said %q, want the usage line", args, errText)
		}
	}
	for _, want := range []string{"start", "pause", "resume", "status"} {
		if !strings.Contains(loopUsage, "/loop "+want) {
			t.Fatalf("the usage line does not name %q: %s", want, loopUsage)
		}
	}
}
