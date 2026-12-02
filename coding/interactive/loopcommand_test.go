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

	wiring.HandleLoopCommand("5m check the deploy")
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
	if status == "" {
		t.Fatal("no status was shown")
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
	wiring.HandleLoopCommand("check the deploy")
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
	wiring.HandleLoopCommand("count this run")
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

// An empty prompt and an out-of-range interval are reported, not ignored.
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
	wiring.HandleLoopCommand("")
	if failure == "" {
		t.Fatal("an empty /loop was accepted")
	}

	// A sub-minute interval has no meaning for a prompt schedule.
	failure = ""
	wiring.HandleLoopCommand("30s too fast")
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
	for _, args := range []string{"5m check the deploy", "check the deploy"} {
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

// D-row loop: the user can see and end the loop without asking the agent.
// `/loop list` names it and `/loop finish` ends it; a prompt that only starts
// with those words is still a prompt. A loop that never fired has no iteration to
// finish, so it goes at once.
func TestLoopCommandListsAndStopsJobs(t *testing.T) {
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

	wiring.HandleLoopCommand("list")
	if status != "No loop is running." {
		t.Fatalf("empty list status = %q", status)
	}
	wiring.HandleLoopCommand("5m check the deploy")
	if failure != "" {
		t.Fatalf("unexpected error: %s", failure)
	}
	// One loop runs at a time, so a second schedule is refused rather than
	// replacing the one the user already has going.
	failure = ""
	wiring.HandleLoopCommand("1h summarize the logs")
	if failure == "" {
		t.Fatal("a second loop was accepted while one was running")
	}
	if job, armed := scheduler.Job(); !armed || job.Prompt != "check the deploy" {
		t.Fatalf("loop = %+v (%v), want the first one still armed", job, armed)
	}

	wiring.HandleLoopCommand("list")
	for _, want := range []string{"check the deploy", "Every 5 minutes"} {
		if !strings.Contains(status, want) {
			t.Fatalf("list lacks %q:\n%s", want, status)
		}
	}

	// It has not fired, so it has no iteration to finish and ends at once.
	wiring.HandleLoopCommand("finish")
	if status != "The loop ended." {
		t.Fatalf("finishing an unfired loop said %q", status)
	}
	if job, armed := scheduler.Job(); armed {
		t.Fatalf("the loop survived finish: %+v", job)
	}
	wiring.HandleLoopCommand("finish")
	if status != "No loop is running." {
		t.Fatalf("finishing with no loop said %q", status)
	}

	// "list" is only a command on its own: with text after it, it is a prompt. A
	// self-paced /loop replaces the loop the user had going, so one still runs.
	failure = ""
	wiring.HandleLoopCommand("list the open files")
	if len(submitted) != 1 || submitted[0] != coding.LoopSelfPacedPrompt("list the open files") || failure != "" {
		t.Fatalf("a prompt starting with list must run as a prompt: %v (error %q)", submitted, failure)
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
		"7m check the deploy": 7 * time.Minute,
		"90m slow":            90 * time.Minute,
		"1d water the plants": 24 * time.Hour,
	} {
		// One loop at a time, so each case starts from an empty slot.
		scheduler.Clear()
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
func TestLoopListNamesTheDayOfALaterRun(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.Local)
	scheduler := coding.NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	var status string
	wiring := &CommandWiring{LoopScheduler: scheduler, OnLoopPrompt: func(string) {},
		ShowStatus: func(message string) { status = message }, ShowError: func(string) {}}
	// One loop runs at a time, so each schedule is listed on its own.
	for _, tc := range []struct{ input, want string }{
		{"5m check the deploy", "next 10:05 AM: check the deploy"},
		{"1d water the plants", "next tomorrow 10:00 AM: water the plants"},
		{"7d send the report", "next Wed Dec 2 10:00 AM: send the report"},
	} {
		scheduler.Clear()
		wiring.HandleLoopCommand(tc.input)
		wiring.HandleLoopCommand("list")
		if !strings.Contains(status, tc.want) {
			t.Fatalf("list of %q lacks %q:\n%s", tc.input, tc.want, status)
		}
	}
	// A loop the agent started can run days away.
	scheduler.Clear()
	if _, err := scheduler.Add(30*24*time.Hour, "pay the rent", 0); err != nil {
		t.Fatal(err)
	}
	wiring.HandleLoopCommand("list")
	if want := "next Fri Dec 25 10:00 AM: pay the rent"; !strings.Contains(status, want) {
		t.Fatalf("list lacks %q:\n%s", want, status)
	}
}

// D537: a loop can carry a multi-line prompt. The listing is one row, so the row
// shows the prompt's first line and marks the rest, instead of spilling the
// prompt's later lines under it as if they were more loops.
func TestLoopListKeepsEachJobOnOneRow(t *testing.T) {
	scheduler := coding.NewLoopScheduler(func() time.Time { return time.Date(2026, time.November, 25, 10, 0, 0, 0, time.Local) }, nil)
	defer scheduler.Stop()
	var status string
	wiring := &CommandWiring{LoopScheduler: scheduler, OnLoopPrompt: func(string) {},
		ShowStatus: func(message string) { status = message }, ShowError: func(string) {}}
	if _, err := scheduler.Add(5*time.Minute, "Check the deploy.\n\n1. Read the logs\n2. Report failures", 0); err != nil {
		t.Fatal(err)
	}
	wiring.HandleLoopCommand("list")
	if lines := strings.Split(strings.TrimRight(status, "\n"), "\n"); len(lines) != 1 {
		t.Fatalf("one loop took %d lines:\n%s", len(lines), status)
	}
	if !strings.HasSuffix(status, ": Check the deploy. …") {
		t.Fatalf("the multi-line prompt's row = %q", status)
	}
	// A self-paced loop lists its prompt, not the note the model reads.
	scheduler.Clear()
	if _, err := scheduler.SetSelfPaced(time.Minute, coding.LoopSelfPacedPrompt("watch the queue")); err != nil {
		t.Fatal(err)
	}
	wiring.HandleLoopCommand("list")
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
	wiring.HandleLoopCommand("check the deploy")
	if !strings.HasPrefix(status, "Loop started.") || len(submitted) != 1 {
		t.Fatalf("an idle start said %q and submitted %q", status, submitted)
	}
	for _, busy := range []func(){func() { session.streaming = true }, func() { session.compacting = true }} {
		session.streaming, session.compacting, submitted = false, false, nil
		scheduler.Clear()
		busy()
		wiring.HandleLoopCommand("check the deploy")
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
		// Its /loop list row says when it runs, not "Once, in 0 seconds".
		wiring.HandleLoopCommand("list")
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
// run in flight without a fire. /loop finish must let that run end rather than
// dropping the loop as if nothing were running.
func TestLoopFinishLetsTheFirstSelfPacedRunEnd(t *testing.T) {
	scheduler := coding.NewLoopScheduler(nil, nil)
	defer scheduler.Stop()
	var status string
	var submitted []string
	wiring := &CommandWiring{LoopScheduler: scheduler, Session: &commandTestSession{},
		OnLoopPrompt: func(prompt string) { submitted = append(submitted, prompt) },
		ShowStatus:   func(message string) { status = message }, ShowError: func(message string) { status = message }}

	wiring.HandleLoopCommand("check the deploy")
	if len(submitted) != 1 || scheduler.Count() != 1 {
		t.Fatalf("the first run was not submitted, or no loop was armed: %v, %d", submitted, scheduler.Count())
	}
	wiring.HandleLoopCommand("finish")
	if status != "The loop finishes its run, then stops." {
		t.Fatalf("finish said %q, want it to wait for the running iteration", status)
	}
	if job, armed := scheduler.Job(); !armed || !job.Finishing {
		t.Fatalf("loop after finish = %+v (%v), want it still armed while finishing", job, armed)
	}
	// The run ends, and with it the loop.
	scheduler.EndRun()
	if job, armed := scheduler.Job(); armed {
		t.Fatalf("loop after the run settled = %+v", job)
	}
}

// D537: /loop finish names what it ended in plain words, and with no loop it says
// so instead of "0 loops".
func TestLoopStopAllCountsInWords(t *testing.T) {
	scheduler := coding.NewLoopScheduler(nil, nil)
	defer scheduler.Stop()
	var status string
	wiring := &CommandWiring{LoopScheduler: scheduler,
		ShowStatus: func(message string) { status = message }, ShowError: func(message string) { status = message }}
	wiring.HandleLoopCommand("finish")
	if status != "No loop is running." {
		t.Fatalf("finishing with no loop said %q", status)
	}
	if _, err := scheduler.Add(5*time.Minute, "poll", 0); err != nil {
		t.Fatal(err)
	}
	wiring.HandleLoopCommand("finish")
	if status != "The loop ended." || scheduler.Count() != 0 {
		t.Fatalf("finish said %q, left %d", status, scheduler.Count())
	}
}

// D537: "/loop finish 1 2" used to fall through to the prompt path and start a
// self-paced loop told to "finish 1 2". There are no ids now, so anything after
// finish is a prompt and starts a loop that runs it.
func TestLoopStopTakesSeveralIds(t *testing.T) {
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
	// Text after finish is a prompt, and a self-paced /loop replaces the loop the
	// user had going: there is still exactly one.
	wiring.HandleLoopCommand("finish 1 2")
	if errText != "" || len(submitted) != 1 {
		t.Fatalf("finish-shaped text: error %q, submitted %q", errText, submitted)
	}
	if job, armed := scheduler.Job(); !armed || !job.SelfPaced {
		t.Fatalf("loop = %+v (%v), want the one self-paced loop", job, armed)
	}
	// With no loop armed it starts one that runs the prompt.
	scheduler.Clear()
	submitted, errText = nil, ""
	wiring.HandleLoopCommand("finish the deploy checks")
	if len(submitted) != 1 || errText != "" {
		t.Fatalf("a finish-shaped prompt submitted %q (error %q)", submitted, errText)
	}
}

// D537: a bare /loop names every form it takes, the subcommands included, the
// same shapes the command hint lists.
func TestLoopUsageNamesTheSubcommands(t *testing.T) {
	var errText string
	wiring := &CommandWiring{LoopScheduler: coding.NewLoopScheduler(nil, nil), Session: &commandTestSession{},
		ShowStatus: func(string) {}, ShowError: func(message string) { errText = message }}
	defer wiring.LoopScheduler.Stop()
	for _, args := range []string{"", "   ", "5m"} {
		wiring.HandleLoopCommand(args)
		if errText != "Usage: /loop [interval] <prompt>, /loop list, or /loop finish" {
			t.Fatalf("/loop %q said %q", args, errText)
		}
	}
}
