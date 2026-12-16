package coding

import (
	"context"
	"encoding/json"
	"slices"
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

// A loop call schedules a job the scheduler reports, and the user's stop removes
// it. The tool takes only the interval and the prompt.
func TestCronToolsCreateAndDelete(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler, MaxAge: 7 * 24 * time.Hour})

	text, isError := callLoopTool(t, tools, "set_loop", `{"interval":"5m","prompt":"poll the deploy"}`)
	if isError {
		t.Fatalf("loop failed: %s", text)
	}
	if !strings.Contains(text, "Every 5 minutes") {
		t.Fatalf("result did not report the schedule: %q", text)
	}
	job, armed := scheduler.Job()
	if !armed || job.Prompt != "poll the deploy" {
		t.Fatalf("loop = %+v (%v), want the one the tool started", job, armed)
	}

	// The tool cannot end it: only a session switch or the feature toggle can, so
	// the test ends it the way those paths do.
	scheduler.Clear()
	if _, armed := scheduler.Job(); armed {
		t.Fatal("the loop survived Clear")
	}
}

// A refused schedule is reported as a tool error with the reason, not a panic.
func TestCronCreateRejectsBadInput(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler})

	for _, params := range []string{
		`{"interval":"nope","prompt":"x"}`,
		`{"interval":"0s","prompt":"x"}`,
		`{"interval":"5m","prompt":"   "}`,
		`{"interval":"5m"}`,
	} {
		text, isError := callLoopTool(t, tools, "set_loop", params)
		if !isError {
			t.Fatalf("loop accepted %s: %q", params, text)
		}
	}
}

// The tool reports the interval it scheduled, and the actions that used to be
// parameters are refused: listing, cancelling, pacing and stopping belong to the
// user's /loop commands. A one-off is inexpressible, so no action reaches it.
func TestCronCreateOneShotAndList(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler})

	text, isError := callLoopTool(t, tools, "set_loop",
		`{"interval":"30m","prompt":"remind me"}`)
	if isError {
		t.Fatalf("loop failed: %s", text)
	}
	if !strings.Contains(text, "Every 30 minutes") {
		t.Fatalf("result did not name the interval: %q", text)
	}
	// The removed actions have no path left: a call that names one carries no
	// interval or prompt for it, and the schema offers neither a job id nor a
	// delay, so it can only fail. Extra fields are ignored, as for every tool.
	for _, action := range []string{"schedule", "cancel", "list", "pace", "stop", "finish"} {
		params := `{"action":"` + action + `"}`
		if text, isError := callLoopTool(t, tools, "set_loop", params); !isError {
			t.Fatalf("the removed action %q still did something: %q", action, text)
		}
	}
	if job, armed := scheduler.Job(); !armed || job.Prompt != "remind me" {
		t.Fatalf("a refused call changed the loop: %+v (%v)", job, armed)
	}
}

// The tool is the only way in and takes exactly two parameters, so an empty
// session has no listing to draw: /loop status is the user's.
func TestCronListEmpty(t *testing.T) {
	scheduler := NewLoopScheduler(nil, nil)
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler})
	var schema struct {
		Properties map[string]any `json:"properties"`
		Required   []string       `json:"required"`
	}
	// set_loop takes the interval and the prompt; get_loop takes nothing.
	var setLoop *agent.AgentTool
	for index := range tools {
		if tools[index].Name == "set_loop" {
			setLoop = &tools[index]
		}
	}
	if setLoop == nil {
		t.Fatal("set_loop is not registered")
	}
	if err := json.Unmarshal(setLoop.Parameters, &schema); err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(schema.Properties))
	for name := range schema.Properties {
		got = append(got, name)
	}
	slices.Sort(got)
	if want := []string{"interval", "prompt"}; !slices.Equal(got, want) || !slices.Equal(schema.Required, want) {
		t.Fatalf("parameters = %v (required %v), want %v", got, schema.Required, want)
	}
}

// D582: get_loop reads what is armed, so the agent can see the loop it started
// instead of guessing. It reports null when none is armed, the schedule and
// prompt when one is, the paused flag while the user holds it, and no clock time
// for a self-paced loop whose next run waits for an idle agent.
func TestGetLoopReportsTheArmedLoop(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler, MaxAge: time.Hour})

	text, isError := callLoopTool(t, tools, "get_loop", `{}`)
	if isError || text != "null" {
		t.Fatalf("get_loop with no loop = %q (error %v), want null", text, isError)
	}

	if _, isError := callLoopTool(t, tools, "set_loop", `{"interval":"5m","prompt":"poll the deploy"}`); isError {
		t.Fatal("set_loop failed")
	}
	text, isError = callLoopTool(t, tools, "get_loop", `{}`)
	if isError {
		t.Fatalf("get_loop failed: %s", text)
	}
	for _, want := range []string{
		`"prompt": "poll the deploy"`,
		`"schedule": "Every 5 minutes"`,
		`"nextFire": "2026-11-25T10:05:00Z"`,
		`"selfPaced": false`,
		`"paused": false`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("get_loop lacks %q:\n%s", want, text)
		}
	}

	if !scheduler.Pause() {
		t.Fatal("pause refused the running loop")
	}
	text, isError = callLoopTool(t, tools, "get_loop", `{}`)
	if isError {
		t.Fatalf("get_loop on a paused loop failed: %s", text)
	}
	if !strings.Contains(text, `"paused": true`) {
		t.Fatalf("a paused loop read %s", text)
	}

	// A self-paced loop's next run waits for the agent to be idle, so it has no
	// clock time to report.
	if _, err := scheduler.SetSelfPaced(0, LoopSelfPacedPrompt("check the deploy")); err != nil {
		t.Fatal(err)
	}
	text, isError = callLoopTool(t, tools, "get_loop", `{}`)
	if isError {
		t.Fatalf("get_loop on a self-paced loop failed: %s", text)
	}
	if !strings.Contains(text, `"selfPaced": true`) || strings.Contains(text, `"nextFire"`) {
		t.Fatalf("a self-paced loop read %s", text)
	}
	if !strings.Contains(text, `"prompt": "check the deploy"`) {
		t.Fatalf("get_loop reported the note instead of the prompt: %s", text)
	}
}

// The interval has a whole-minute floor: a sub-minute value is refused rather
// than promoted, a schedule without a prompt is refused, and one minute fires
// exactly one minute from the call.
func TestScheduleWakeupClampsDelay(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler, MaxAge: time.Hour})

	// A sub-minute interval is refused rather than promoted to one minute.
	for _, interval := range []string{"0s", "5s", "59s"} {
		if text, isError := callLoopTool(t, tools, "set_loop", `{"interval":"`+interval+`","prompt":"x"}`); !isError {
			t.Fatalf("interval %q was accepted: %q", interval, text)
		}
	}
	if job, armed := scheduler.Job(); armed {
		t.Fatalf("a refused interval started a loop: %+v", job)
	}

	// A schedule with no prompt is refused.
	if _, isError := callLoopTool(t, tools, "set_loop", `{"interval":"2m"}`); !isError {
		t.Fatal("a schedule with no prompt was accepted")
	}

	// A minute is the floor and it is exact: no snapping to a divisor.
	if text, isError := callLoopTool(t, tools, "set_loop", `{"interval":"1m","prompt":"x"}`); isError {
		t.Fatalf("1m was refused: %s", text)
	}
	job, armed := scheduler.Job()
	if !armed || job.Interval != time.Minute || !job.NextFire.Equal(clock.Add(time.Minute)) {
		t.Fatalf("loop = %+v (%v), want one every minute", job, armed)
	}
}

// D573: the agent retunes the loop it started. A loop call while one is armed
// replaces its interval and prompt instead of failing, so a user asking for a
// different cadence does not have to finish the loop and start it again. The tool
// still cannot stop the loop.
func TestLoopToolRetunesTheArmedLoop(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	scheduler := NewLoopScheduler(func() time.Time { return clock }, nil)
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler, MaxAge: time.Hour})
	if text, isError := callLoopTool(t, tools, "set_loop", `{"interval":"2h","prompt":"maintenance"}`); isError {
		t.Fatalf("the first loop failed: %s", text)
	}
	clock = clock.Add(time.Minute)
	text, isError := callLoopTool(t, tools, "set_loop", `{"interval":"1m","prompt":"maintenance, every minute"}`)
	if isError {
		t.Fatalf("retuning the armed loop failed: %s", text)
	}
	if want := "Loop started (Every 1 minute). /loop status shows it and /loop pause holds it."; text != want {
		t.Fatalf("retune said %q, want %q", text, want)
	}
	job, armed := scheduler.Job()
	if !armed || job.Interval != time.Minute || job.Prompt != "maintenance, every minute" {
		t.Fatalf("loop = %+v (%v), want the retuned one", job, armed)
	}
	if !job.NextFire.Equal(clock.Add(time.Minute)) {
		t.Fatalf("retune fires at %v, want one minute from the call", job.NextFire)
	}
}

// D568: the /loop job is armed by /loop and re-arms itself, so the loop tool
// cannot pace or stop it. A tool call that tries leaves the armed loop alone:
// /loop pause is the user's.
func TestScheduleWakeupChangesTheArmedLoopsInterval(t *testing.T) {
	clock := time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC)
	var fired []string
	scheduler := NewLoopScheduler(func() time.Time { return clock }, func(prompt string) { fired = append(fired, prompt) })
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler, MaxAge: time.Hour})
	if _, isError := callLoopTool(t, tools, "set_loop", `{"interval":"5m","prompt":"poll the deploy"}`); isError {
		t.Fatal("loop failed")
	}

	// The leftover pace form is refused, and nothing is armed by it.
	if text, isError := callLoopTool(t, tools, "set_loop", `{"action":"pace","delay_seconds":120}`); !isError {
		t.Fatalf("the removed pace action was accepted: %q", text)
	}
	if job, armed := scheduler.Job(); !armed || job.SelfPaced {
		t.Fatalf("a refused pace changed the loop: %+v (%v)", job, armed)
	}

	// One loop runs at a time, so the self-paced form replaces the interval one
	// rather than running beside it.
	if _, err := scheduler.SetSelfPaced(0, LoopSelfPacedPrompt("check the deploy")); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Second)
	scheduler.fireDue()
	if len(fired) != 1 {
		t.Fatalf("fired = %v, want the first run", fired)
	}
	// The job re-armed itself, so a run that never calls the tool still repeats.
	job, armed := scheduler.Job()
	if !armed || !job.SelfPaced || !job.NextFire.Equal(clock.Add(LoopDefaultWakeupDelay)) {
		t.Fatalf("loop after the first run = %+v (%v), want it re-armed one floor later", job, armed)
	}

	// The user's pause holds the loop; the tool cannot stop or pace it.
	if !scheduler.Pause() {
		t.Fatal("pause refused the running self-paced loop")
	}
	if job, armed := scheduler.Job(); !armed || !job.Paused || !job.SelfPaced {
		t.Fatalf("loop after pause = %+v (%v), want the self-paced loop held", job, armed)
	}
}

// D537: the model only sees a self-paced loop's prompt, so the prompt says it is
// a loop and how to repeat or end it. Without the note `/loop check the deploy`
// ran once and stopped: nothing told the model the loop repeats. A
// resumed run carries the note again, once, and a slash-command prompt is left
// for its own command to handle.
func TestSelfPacedLoopPromptCarriesTheNote(t *testing.T) {
	noted := LoopSelfPacedPrompt("check the deploy")
	if !strings.HasPrefix(noted, "check the deploy\n\n") || !strings.Contains(noted, "re-arms itself") || !strings.Contains(noted, "/loop pause") {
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
		scheduler.Clear()
		fired = nil
		want := noted
		if strings.HasPrefix(prompt, "/") {
			want = prompt
		}
		if _, err := scheduler.SetSelfPaced(0, want); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(time.Second)
		scheduler.fireDue()
		if len(fired) != 1 || fired[0] != want {
			t.Fatalf("a wakeup for %q fired %q, want %q", prompt, fired, want)
		}
	}

	// Only /loop can arm this job: no tool call replaces or clears it.
	scheduler.Clear()
	if _, err := scheduler.SetSelfPaced(0, noted); err != nil {
		t.Fatal(err)
	}
	if text, isError := callLoopTool(t, tools, "set_loop", `{"action":"pace","delay_seconds":60}`); !isError {
		t.Fatalf("the removed pace action was accepted: %q", text)
	}
	if job, armed := scheduler.Job(); !armed || job.Prompt != noted {
		t.Fatalf("loop = %+v (%v), want the armed loop unchanged", job, armed)
	}
}

// D537: listing is the user's /loop status; the tool has no list action, so a
// multi-line prompt can only ever reach the screen through the command's own
// rendering, which keeps the loop on one row.
func TestCronListKeepsEachJobOnOneRow(t *testing.T) {
	scheduler := NewLoopScheduler(func() time.Time { return time.Date(2026, time.November, 25, 10, 0, 0, 0, time.UTC) }, nil)
	defer scheduler.Stop()
	tools := LoopTools(LoopToolOptions{Scheduler: scheduler, MaxAge: time.Hour})
	if _, isError := callLoopTool(t, tools, "set_loop", `{"interval":"5m","prompt":"check the deploy\n\n1. read the logs"}`); isError {
		t.Fatal("loop failed")
	}
	if text, isError := callLoopTool(t, tools, "set_loop", `{"action":"list"}`); !isError {
		t.Fatalf("the removed list action was accepted: %q", text)
	}
	job, armed := scheduler.Job()
	if !armed || !strings.Contains(job.Prompt, "\n\n1. read the logs") {
		t.Fatalf("loop = %+v (%v), want the prompt stored whole", job, armed)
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
			"- get_loop: Read the armed loop's schedule, prompt and state",
			"- set_loop: Repeat a prompt on an interval, for as long as the session stays open",
			"Read get_loop before set_loop when you need to know what loop is already armed.",
			"Use set_loop, not set_goal, when the user wants something repeated on an interval",
			"Do not try to pause, resume or stop a loop with a tool",
		} {
			if !strings.Contains(prompt, want) {
				t.Fatalf("%s: system prompt is missing %q:\n%s", step, want, prompt)
			}
		}
	}
}
