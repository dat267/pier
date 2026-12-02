package coding

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// callLoopTool runs a tool from LoopTools by name and returns its text and error
// flag.
func callLoopTool(t *testing.T, tools []agent.AgentTool, name string, params string) (string, bool) {
	t.Helper()
	for _, tool := range tools {
		if tool.Name != name {
			continue
		}
		result, err := tool.Execute(context.Background(), "call", json.RawMessage(params), nil)
		if err != nil {
			t.Fatalf("%s returned an error: %v", name, err)
		}
		var text strings.Builder
		for _, block := range result.Content {
			if value, ok := block.(ai.TextContent); ok {
				text.WriteString(value.Text)
			}
		}
		return text.String(), result.IsError
	}
	t.Fatalf("tool %q is not registered", name)
	return "", false
}

// A loop schedule call schedules a job the scheduler reports, and cancel
// cancels it.
func TestCronToolsCreateAndDelete(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler, MaxAge: 7 * 24 * time.Hour})

	text, isError := callLoopTool(t, tools, "loop", `{"action":"every","interval":"5m","prompt":"poll the deploy"}`)
	if isError {
		t.Fatalf("loop every failed: %s", text)
	}
	if !strings.Contains(text, "Every 5 minutes") {
		t.Fatalf("result did not report the schedule: %q", text)
	}
	jobs := scheduler.Jobs()
	if len(jobs) != 1 || jobs[0].Prompt != "poll the deploy" {
		t.Fatalf("jobs = %+v, want one recurring job", jobs)
	}

	if _, isError := callLoopTool(t, tools, "loop", `{"action":"cancel","id":"`+jobs[0].ID+`"}`); isError {
		t.Fatal("loop cancel failed")
	}
	if got := scheduler.Jobs(); len(got) != 0 {
		t.Fatalf("jobs = %d after delete, want 0", len(got))
	}
}

// A refused schedule is reported as a tool error with the reason, not a panic.
func TestCronCreateRejectsBadInput(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler})

	for _, params := range []string{
		`{"action":"every","interval":"nope","prompt":"x"}`,
		`{"action":"every","interval":"0s","prompt":"x"}`,
		`{"action":"every","interval":"5m","prompt":"   "}`,
	} {
		text, isError := callLoopTool(t, tools, "loop", params)
		if !isError {
			t.Fatalf("loop schedule accepted %s: %q", params, text)
		}
	}
}

// every reports the interval it scheduled, and list reports the jobs.
func TestCronCreateOneShotAndList(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler})

	text, isError := callLoopTool(t, tools, "loop",
		`{"action":"every","interval":"30m","prompt":"remind me"}`)
	if isError {
		t.Fatalf("loop every failed: %s", text)
	}
	if !strings.Contains(text, "Every 30 minutes") {
		t.Fatalf("result did not name the interval: %q", text)
	}
	// A one-off is not expressible: every is the only scheduling action.
	if text, isError := callLoopTool(t, tools, "loop", `{"action":"schedule","interval":"30m","prompt":"x"}`); !isError {
		t.Fatalf("the removed one-off action was accepted: %q", text)
	}
	listed, isError := callLoopTool(t, tools, "loop", `{"action":"list"}`)
	if isError || !strings.Contains(listed, "remind me") {
		t.Fatalf("loop list = %q (error %v)", listed, isError)
	}
}

// An empty session lists no jobs rather than an empty line.
func TestCronListEmpty(t *testing.T) {
	scheduler := NewLoopScheduler(nil, nil)
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler})
	text, isError := callLoopTool(t, tools, "loop", `{"action":"list"}`)
	if isError || text != "No scheduled jobs." {
		t.Fatalf("loop list = %q (error %v)", text, isError)
	}
}

// The self-paced wakeup clamps its delay and refuses a missing prompt.
func TestScheduleWakeupClampsDelay(t *testing.T) {
	var got time.Duration
	var prompt string
	var stopped bool
	tools := LoopTools(LoopToolOptions{
		OnWakeup: func(delay time.Duration, p string) { got, prompt = delay, p },
		OnStop:   func() { stopped = true },
	})

	// Below the floor.
	if _, isError := callLoopTool(t, tools, "loop", `{"action":"pace","delay_seconds":5,"prompt":"/loop check"}`); isError {
		t.Fatal("a short delay was refused")
	}
	if got != loopWakeupMinDelay {
		t.Fatalf("delay = %v, want the floor %v", got, loopWakeupMinDelay)
	}
	if prompt != "/loop check" {
		t.Fatalf("prompt = %q", prompt)
	}

	// Above the ceiling.
	callLoopTool(t, tools, "loop", `{"action":"pace","delay_seconds":99999,"prompt":"/loop check"}`)
	if got != loopWakeupMaxDelay {
		t.Fatalf("delay = %v, want the ceiling %v", got, loopWakeupMaxDelay)
	}

	// A delay past the int64 nanosecond range still clamps to the ceiling; the
	// float-to-Duration conversion alone wraps negative and fell to the floor.
	// The clamp is a local safety bound with no upstream counterpart.
	callLoopTool(t, tools, "loop", `{"action":"pace","delay_seconds":1e12,"prompt":"/loop check"}`)
	if got != loopWakeupMaxDelay {
		t.Fatalf("huge delay = %v, want the ceiling %v", got, loopWakeupMaxDelay)
	}

	// A wakeup with no prompt is refused.
	if _, isError := callLoopTool(t, tools, "loop", `{"action":"pace","delay_seconds":120}`); !isError {
		t.Fatal("a wakeup with no prompt was accepted")
	}

	// stop ends the loop and does not arm a wakeup.
	before := got
	if text, isError := callLoopTool(t, tools, "loop", `{"action":"stop"}`); isError {
		t.Fatalf("stop failed: %s", text)
	}
	if !stopped {
		t.Fatal("stop did not reach the host")
	}
	if got != before {
		t.Fatalf("stop armed a wakeup of %v", got)
	}
}

// D568: the /loop job is armed by /loop and re-arms itself, so the loop tool
// only changes its interval and never adds a job. stop clears only that job, and
// with no self-paced loop armed the tool reports rather than arming one from its
// own prompt, which would start a second loop and could re-enter /loop.
func TestScheduleWakeupChangesTheArmedLoopsInterval(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	var fired []string
	scheduler := NewLoopScheduler(func() time.Time { return clock }, func(prompt string) { fired = append(fired, prompt) })
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler, MaxAge: time.Hour})
	if _, isError := callLoopTool(t, tools, "loop", `{"action":"every","interval":"5m","prompt":"poll the deploy"}`); isError {
		t.Fatal("loop every failed")
	}

	// Nothing is armed yet: the tool must say so instead of arming a job.
	if text, isError := callLoopTool(t, tools, "loop", `{"action":"pace","delay_seconds":120}`); !isError {
		t.Fatalf("loop pace without an armed loop = %q, want an error", text)
	}

	if _, err := scheduler.SetWakeup(0, LoopSelfPacedPrompt("check the deploy")); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Second)
	scheduler.fireDue()
	if len(fired) != 1 {
		t.Fatalf("fired = %v, want the first run", fired)
	}
	// The job re-armed itself, so a run that never calls the tool still repeats.
	if jobs := scheduler.Jobs(); len(jobs) != 2 || !jobs[1].SelfPaced {
		t.Fatalf("jobs after the first run = %+v, want the scheduled job and the re-armed loop", jobs)
	}

	if text, isError := callLoopTool(t, tools, "loop", `{"action":"pace","delay_seconds":180}`); isError {
		t.Fatalf("loop pace failed: %s", text)
	}
	if jobs := scheduler.Jobs(); len(jobs) != 2 {
		t.Fatalf("jobs = %d, want the scheduled job and one loop", len(jobs))
	}
	if jobs := scheduler.Jobs(); jobs[1].Interval != 180*time.Second {
		t.Fatalf("wakeup delay = %v, want 3m", jobs[1].Interval)
	}

	if _, isError := callLoopTool(t, tools, "loop", `{"action":"stop"}`); isError {
		t.Fatal("stop failed")
	}
	jobs := scheduler.Jobs()
	if len(jobs) != 1 || jobs[0].Prompt != "poll the deploy" {
		t.Fatalf("stop must clear only the loop, left %+v", jobs)
	}
}

// D537: the model only sees a self-paced loop's prompt, so the prompt says it is
// a loop and how to repeat or end it. Without the note `/loop check the deploy`
// ran once and stopped: nothing told the model the loop repeats. A
// resumed run carries the note again, once, and a slash-command prompt is left
// for its own command to handle.
func TestSelfPacedLoopPromptCarriesTheNote(t *testing.T) {
	noted := LoopSelfPacedPrompt("check the deploy")
	if !strings.HasPrefix(noted, "check the deploy\n\n") || !strings.Contains(noted, "pace") || !strings.Contains(noted, "stop") {
		t.Fatalf("noted prompt = %q", noted)
	}
	if again := LoopSelfPacedPrompt(noted); again != noted {
		t.Fatalf("noting twice = %q", again)
	}
	if got := LoopPromptWithoutNote(noted); got != "check the deploy" {
		t.Fatalf("without the note = %q", got)
	}
	// Ordinary input, which has no note, keeps its exact text.
	if got := LoopPromptWithoutNote("  keep my spacing \n"); got != "  keep my spacing \n" {
		t.Fatalf("plain text came back as %q", got)
	}
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	var fired []string
	scheduler := NewLoopScheduler(func() time.Time { return clock }, func(prompt string) { fired = append(fired, prompt) })
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler, MaxAge: time.Hour})
	// The armed job holds the prompt, so the note survives every run without the
	// model passing it back (D568).
	for _, prompt := range []string{"check the deploy", noted, "/loop check the deploy"} {
		scheduler.RemoveAll()
		fired = nil
		want := noted
		if strings.HasPrefix(prompt, "/") {
			want = prompt
		}
		if _, err := scheduler.SetWakeup(0, want); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(time.Second)
		scheduler.fireDue()
		if len(fired) != 1 || fired[0] != want {
			t.Fatalf("a wakeup for %q fired %q, want %q", prompt, fired, want)
		}
	}

	// The tool's prompt field is optional and no longer arms a job.
	scheduler.RemoveAll()
	if _, err := scheduler.SetWakeup(0, noted); err != nil {
		t.Fatal(err)
	}
	if text, isError := callLoopTool(t, tools, "loop", `{"action":"pace","delay_seconds":60}`); isError {
		t.Fatalf("loop pace failed: %s", text)
	}
	if jobs := scheduler.Jobs(); len(jobs) != 1 || jobs[0].Prompt != noted {
		t.Fatalf("jobs = %+v, want the armed loop unchanged", jobs)
	}
}

// D537: loop list is one row per job. A multi-line prompt spread one job over
// several lines (its "1. read the logs" read as another row), and a self-paced
// wakeup's row repeated the note meant for the run itself.
func TestCronListKeepsEachJobOnOneRow(t *testing.T) {
	scheduler := NewLoopScheduler(func() time.Time { return time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC) }, nil)
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler, MaxAge: time.Hour})
	if _, isError := callLoopTool(t, tools, "loop", `{"action":"every","interval":"5m","prompt":"check the deploy\n\n1. read the logs"}`); isError {
		t.Fatal("loop every failed")
	}
	if _, err := scheduler.SetWakeup(0, "watch the queue"); err != nil {
		t.Fatal(err)
	}
	text, isError := callLoopTool(t, tools, "loop", `{"action":"list"}`)
	if isError {
		t.Fatalf("loop list failed: %s", text)
	}
	rows := strings.Split(text, "\n")
	if len(rows) != 2 {
		t.Fatalf("two jobs listed on %d lines:\n%s", len(rows), text)
	}
	if !strings.HasSuffix(rows[0], ": check the deploy 1. read the logs") || !strings.HasSuffix(rows[1], ": watch the queue") {
		t.Fatalf("rows = %q", rows)
	}
}

// D537: the scheduling tools reach the system prompt the way the goal tools do
// (upstream system-prompt.ts lists only tools with a promptSnippet). Without an
// entry they were absent from the tools section while set_goal was listed with
// guidance, so the model reached for a goal when the user asked for repetition.
// The bullets split the two: repetition is a loop, one objective is a goal. Both
// install paths carry them: a session built with a scheduler, and the
// interactive app's AdoptLoopScheduler.
func TestLoopToolsContributeToSystemPrompt(t *testing.T) {
	scheduler := NewLoopScheduler(nil, nil)
	defer scheduler.Stop()
	adopted := NewLoopScheduler(nil, nil)
	defer adopted.Stop()
	manager, dir := newTestSession(t)
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, StreamFn: stubStreamFn, ConvertToLlm: ConvertToLlm,
		Model:         &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000},
		Tools:         []agent.AgentTool{testTool("read")},
		LoopScheduler: scheduler,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()
	for _, step := range []string{"built", "adopted"} {
		if step == "adopted" {
			session.AdoptLoopScheduler(adopted, LoopRecurringMaxAge)
		}
		prompt := session.SystemPrompt()
		for _, want := range []string{
			"- loop: Schedule a prompt every interval, list or cancel one, and pace or end a self-paced /loop",
			"Use loop with action schedule, not set_goal, when the user wants something repeated on an interval",
			"Use action pace to change how soon the next run starts, or action stop once nothing is left to do.",
		} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("%s: system prompt is missing %q:\n%s", step, want, prompt)
			}
		}
	}
}
