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
	jobs := scheduler.Jobs()
	if len(jobs) != 1 {
		t.Fatalf("jobs = %d, want 1", len(jobs))
	}
	if jobs[0].Prompt != "check the deploy" || jobs[0].Interval != 5*time.Minute {
		t.Fatalf("job = %+v", jobs[0])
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
	// The loop arms its own job so it re-arms itself until it is stopped (D568):
	// the first run goes through the prompt seam, and the job carries the next.
	jobs := scheduler.Jobs()
	if len(jobs) != 1 || !jobs[0].SelfPaced {
		t.Fatalf("jobs = %+v, want one self-paced job", jobs)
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
	jobs := scheduler.Jobs()
	if len(jobs) != 1 || !jobs[0].SelfPaced {
		t.Fatalf("jobs = %+v, want one self-paced job", jobs)
	}
	// The armed job is the next run, not a duplicate of the first.
	if got := jobs[0].NextFire.Sub(now); got != coding.LoopDefaultWakeupDelay {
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
	if jobs := scheduler.Jobs(); len(jobs) != 0 {
		t.Fatalf("a refused /loop scheduled %d jobs", len(jobs))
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
		if jobs := scheduler.Jobs(); len(jobs) != 0 {
			t.Fatalf("a disabled feature scheduled %d jobs", len(jobs))
		}
	}
}

// D-row loop: the user can see and end what /loop scheduled without asking the
// agent. `/loop list` names every job, `/loop finish <id>` ends one and
// `/loop finish` ends all; a prompt that only starts with those words is still a
// prompt. A job that never fired has no iteration to finish, so it goes at once.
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
	if status != "No loops scheduled." {
		t.Fatalf("empty list status = %q", status)
	}
	wiring.HandleLoopCommand("5m check the deploy")
	wiring.HandleLoopCommand("1h summarize the logs")
	jobs := scheduler.Jobs()
	if len(jobs) != 2 {
		t.Fatalf("jobs = %d, want 2", len(jobs))
	}
	wiring.HandleLoopCommand("list")
	for _, want := range []string{jobs[0].ID, "check the deploy", jobs[0].HumanSchedule, jobs[1].ID, "summarize the logs"} {
		if !strings.Contains(status, want) {
			t.Fatalf("list lacks %q:\n%s", want, status)
		}
	}

	wiring.HandleLoopCommand("finish nope")
	if failure == "" || len(scheduler.Jobs()) != 2 {
		t.Fatalf("an unknown id must be reported and end nothing (error %q)", failure)
	}
	failure = ""
	// Neither job has fired, so neither has an iteration to finish: both go at
	// once, and the status says ended rather than naming a run.
	wiring.HandleLoopCommand("finish " + jobs[0].ID)
	if left := scheduler.Jobs(); len(left) != 1 || left[0].ID != jobs[1].ID {
		t.Fatalf("finish %s left %+v", jobs[0].ID, left)
	}
	if status != "Loop "+jobs[0].ID+" ended." {
		t.Fatalf("finishing an unfired job said %q", status)
	}
	wiring.HandleLoopCommand("finish")
	if left := scheduler.Jobs(); len(left) != 0 || status != "1 loop ended." {
		t.Fatalf("finish all left %d jobs, status %q", len(left), status)
	}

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
		wiring.HandleLoopCommand(input)
		jobs := scheduler.Jobs()
		if len(jobs) == 0 {
			t.Fatalf("%q scheduled nothing", input)
		}
		if got := jobs[len(jobs)-1].Interval; got != want {
			t.Fatalf("%q scheduled every %v, want %v", input, got, want)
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
	wiring.HandleLoopCommand("5m check the deploy")
	wiring.HandleLoopCommand("1d water the plants")
	wiring.HandleLoopCommand("7d send the report")
	// A whole-day loop steps by exactly that many days.
	for _, job := range scheduler.Jobs() {
		want, known := map[string]time.Duration{"water the plants": 24 * time.Hour, "send the report": 7 * 24 * time.Hour}[job.Prompt]
		if known && job.Interval != want {
			t.Fatalf("%q steps by %v, want %v", job.Prompt, job.Interval, want)
		}
	}
	// A job the agent scheduled can run days away.
	if _, err := scheduler.Add(30*24*time.Hour, "pay the rent", 0); err != nil {
		t.Fatal(err)
	}
	wiring.HandleLoopCommand("list")
	// Intervals now fire from "now", so each next run is that far ahead.
	for _, want := range []string{"next 10:05 AM  check the deploy", "next tomorrow 10:00 AM  water the plants", "next Wed Dec 2 10:00 AM  send the report", "next Fri Dec 25 10:00 AM  pay the rent"} {
		if !strings.Contains(status, want) {
			t.Fatalf("list lacks %q:\n%s", want, status)
		}
	}
}

// D537: a job the agent scheduled can carry a multi-line prompt. Each job is one
// row of /loop list, so the row shows the prompt's first line and marks the rest,
// instead of spilling the prompt's later lines under it as if they were rows.
func TestLoopListKeepsEachJobOnOneRow(t *testing.T) {
	scheduler := coding.NewLoopScheduler(func() time.Time { return time.Date(2026, time.November, 25, 10, 0, 0, 0, time.Local) }, nil)
	defer scheduler.Stop()
	var status string
	wiring := &CommandWiring{LoopScheduler: scheduler, OnLoopPrompt: func(string) {},
		ShowStatus: func(message string) { status = message }, ShowError: func(string) {}}
	if _, err := scheduler.Add(5*time.Minute, "Check the deploy.\n\n1. Read the logs\n2. Report failures", 0); err != nil {
		t.Fatal(err)
	}
	wiring.HandleLoopCommand("5m tidy up")
	// A self-paced wakeup lists its prompt, not the note the model reads.
	if _, err := scheduler.SetWakeup(time.Minute, coding.LoopSelfPacedPrompt("watch the queue")); err != nil {
		t.Fatal(err)
	}
	wiring.HandleLoopCommand("list")
	lines := strings.Split(status, "\n")
	if !strings.HasSuffix(lines[len(lines)-1], "  watch the queue") {
		t.Fatalf("the wakeup's row = %q", lines[len(lines)-1])
	}
	lines = lines[:len(lines)-1]
	if len(lines) != 3 {
		t.Fatalf("two jobs took %d lines:\n%s", len(lines), status)
	}
	if !strings.HasSuffix(lines[1], "Check the deploy. …") {
		t.Fatalf("the multi-line job's row = %q", lines[1])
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
		scheduler.RemoveAll()
		busy()
		wiring.HandleLoopCommand("check the deploy")
		if len(submitted) != 0 {
			t.Fatalf("a busy start submitted %q into the message queue", submitted)
		}
		jobs := scheduler.Jobs()
		if len(jobs) != 1 || !jobs[0].SelfPaced || jobs[0].Prompt != coding.LoopSelfPacedPrompt("check the deploy") {
			t.Fatalf("a busy start scheduled %+v, want one wakeup for the noted prompt", jobs)
		}
		if !strings.Contains(status, "once the agent is idle") {
			t.Fatalf("a busy start said %q", status)
		}
		// Its /loop list row says when it runs, not "Once, in 0 seconds".
		wiring.HandleLoopCommand("list")
		// No clock either: it runs when the agent is idle, not at a time.
		if !strings.Contains(status, "Once, when the agent is idle  check the deploy") || strings.Contains(status, "0 seconds") {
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
			func(job coding.LoopJob) { retried = append(retried, job.Prompt) })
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
		t.Fatalf("the first run was not submitted, or no job was armed: %v, %d jobs", submitted, scheduler.Count())
	}
	wiring.HandleLoopCommand("finish")
	if status != "1 loop finishes its run, then stops." {
		t.Fatalf("finish said %q, want it to wait for the running iteration", status)
	}
	if jobs := scheduler.Jobs(); len(jobs) != 1 || !jobs[0].Finishing {
		t.Fatalf("jobs after finish = %+v, want the finishing loop still listed", jobs)
	}
	// The run ends, and with it the loop.
	scheduler.EndRun()
	if got := scheduler.Jobs(); len(got) != 0 {
		t.Fatalf("jobs after the run settled = %+v", got)
	}
}

// D537: /loop finish with no id names what it ended in plain words: one loop is
// "1 loop", and nothing scheduled says so instead of "0 loops".
func TestLoopStopAllCountsInWords(t *testing.T) {
	scheduler := coding.NewLoopScheduler(nil, nil)
	defer scheduler.Stop()
	var status string
	wiring := &CommandWiring{LoopScheduler: scheduler,
		ShowStatus: func(message string) { status = message }, ShowError: func(message string) { status = message }}
	for _, tc := range []struct {
		jobs int
		want string
	}{
		{0, "No loops scheduled."},
		{1, "1 loop ended."},
		{2, "2 loops ended."},
	} {
		for range tc.jobs {
			if _, err := scheduler.Add(5*time.Minute, "poll", 0); err != nil {
				t.Fatal(err)
			}
		}
		wiring.HandleLoopCommand("finish")
		if status != tc.want || scheduler.Count() != 0 {
			t.Fatalf("%d job(s): /loop finish said %q, left %d", tc.jobs, status, scheduler.Count())
		}
	}
}

// D537: /loop finish takes several ids. "/loop finish 1 2" used to fall through
// to the prompt path and start a self-paced loop told to "finish 1 2"; an
// unknown id among them is named without undoing the ones that were ended.
func TestLoopStopTakesSeveralIds(t *testing.T) {
	scheduler := coding.NewLoopScheduler(nil, nil)
	defer scheduler.Stop()
	for range 3 {
		if _, err := scheduler.Add(5*time.Minute, "poll", 0); err != nil {
			t.Fatal(err)
		}
	}
	var status, errText string
	var submitted []string
	wiring := &CommandWiring{LoopScheduler: scheduler, Session: &commandTestSession{},
		OnLoopPrompt: func(prompt string) { submitted = append(submitted, prompt) },
		ShowStatus:   func(message string) { status = message }, ShowError: func(message string) { errText = message }}
	wiring.HandleLoopCommand("finish 1 2")
	if len(submitted) != 0 {
		t.Fatalf("/loop finish 1 2 started a loop: %q", submitted)
	}
	if status != "Loops 1 and 2 ended." || scheduler.Count() != 1 {
		t.Fatalf("status %q, %d left", status, scheduler.Count())
	}
	// A prompt that starts with "finish" names no job, so it still runs, and the
	// self-paced loop it starts arms its own job (D568).
	wiring.HandleLoopCommand("finish the deploy checks")
	if len(submitted) != 1 || scheduler.Count() != 2 {
		t.Fatalf("a stop-shaped prompt submitted %q, %d left", submitted, scheduler.Count())
	}
	wiring.HandleLoopCommand("finish 3 9")
	// The self-paced job is still armed, so one job remains.
	if scheduler.Count() != 1 || errText != "No loop 9. /loop list shows the scheduled ones." || status != "Loop 3 ended." {
		t.Fatalf("status %q, error %q, %d left", status, errText, scheduler.Count())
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
		if errText != "Usage: /loop [interval] <prompt>, /loop list, or /loop finish [id…]" {
			t.Fatalf("/loop %q said %q", args, errText)
		}
	}
}
