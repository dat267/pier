package coding

// The tools a scheduled prompt is managed with: one that arms a self-paced
// wakeup, and two that create and delete cron-scheduled prompts.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// loopToolSnippets are the scheduling tools' one-line system prompt entries
// (D537). The prompt's tools section lists only tools with one (upstream
// system-prompt.ts), so without them the model never saw these tools there,
// while set_goal was listed with guidance and won every "keep doing X" request.
var loopToolSnippets = map[string]string{
	"loop": "Schedule a prompt every interval, list or cancel one, and pace or end a self-paced /loop",
}

// loopToolGuidelines are the scheduling tools' prompt bullets. The first draws
// the line against the goal tools: repetition or a set time is a schedule, one
// objective worked on until it is done is a goal.
var loopToolGuidelines = map[string][]string{
	"loop": {
		"Use loop with action schedule, not set_goal, when the user wants something repeated on an interval (\"every 10 minutes\"), or done once later; a goal is one objective worked on until it is done.",
		"A self-paced /loop re-arms itself, so a run does not need to schedule the next one. Use action pace to change how soon the next run starts, or action stop once nothing is left to do.",
	},
}

// loopToolDefinition registers one scheduling tool with its prompt entry.
func loopToolDefinition(tool agent.AgentTool) AgentToolDefinition {
	return AgentToolDefinition{Tool: tool, PromptSnippet: loopToolSnippets[tool.Name],
		PromptGuidelines: loopToolGuidelines[tool.Name]}
}

// loopSelfPacedNote tells the model a prompt is one run of a self-paced loop
// (D537, D568). It sees only the prompt, so without it nothing says the run
// repeats or how to end it. The loop re-arms itself, so the note no longer asks
// for a wakeup every run; it says the loop continues and how to stop.
const loopSelfPacedNote = "(This is one run of a self-paced /loop. The loop re-arms itself, so it runs again " +
	"after this turn without any call. Call the loop tool with action pace only to change how soon the next run starts, " +
	"or with stop: true once nothing is left to do.)"

// LoopSelfPacedPrompt appends the self-paced note to prompt, once.
func LoopSelfPacedPrompt(prompt string) string {
	return LoopPromptWithoutNote(prompt) + "\n\n" + loopSelfPacedNote
}

// loopListedPrompt is a job's prompt on one line of the loop tool's list: a multi-line
// prompt would otherwise read as several rows, and a wakeup's note is for the
// run, not the listing.
func loopListedPrompt(prompt string) string {
	return strings.Join(strings.Fields(LoopPromptWithoutNote(prompt)), " ")
}

// LoopPromptWithoutNote is prompt as the user wrote it, without the note. Text
// that carries no note is returned unchanged, so ordinary input keeps its
// spacing.
func LoopPromptWithoutNote(prompt string) string {
	trimmed := strings.TrimSpace(prompt)
	if !strings.HasSuffix(trimmed, loopSelfPacedNote) {
		return prompt
	}
	return strings.TrimSpace(strings.TrimSuffix(trimmed, loopSelfPacedNote))
}

// LoopWakeupDelayBounds clamp a self-paced wakeup. The floor keeps a loop from
// spinning, and the ceiling keeps it from sleeping past any cache window.
const (
	loopWakeupMinDelay = 60 * time.Second
	loopWakeupMaxDelay = 3600 * time.Second
)

// loopPromptSentinel resolves back to the autonomous-loop instructions at fire
// time, so a self-paced loop can re-arm itself without repeating them.
const loopPromptSentinel = "<<autonomous-loop-dynamic>>"

// LoopToolOptions configure the scheduling tools.
type LoopToolOptions struct {
	// Scheduler owns the jobs. A nil scheduler leaves the tools inert.
	Scheduler *LoopScheduler
	// MaxAge is a recurring job's lifetime; zero means never expire.
	MaxAge time.Duration
	// OnWakeup, when set, replaces arming the wakeup on Scheduler (tests).
	// Otherwise the scheduler holds one pending wakeup, replaced by each call.
	OnWakeup func(delay time.Duration, prompt string)
	// OnStop, when set, replaces clearing that wakeup. Stop ends only the
	// self-paced loop; the user's interval jobs keep running.
	OnStop func()
}

// LoopTools builds the loop feature's one tool over opts.
func LoopTools(opts LoopToolOptions) []agent.AgentTool {
	return []agent.AgentTool{loopTool(opts)}
}

// jsonResult builds a plain-text tool result.
func loopTextResult(text string, isError bool) agent.AgentToolResult {
	return agent.AgentToolResult{
		Content: []ai.Content{ai.TextContent{Text: text}},
		IsError: isError,
	}
}

// loopTool acts on this session's scheduled prompts. It is one tool with an
// action rather than four (schedule/cancel/list/pace/stop): the model sees one
// scheduling entry instead of four near-identical ones, and an action says what
// is happening in the transcript frame.
func loopTool(opts LoopToolOptions) agent.AgentTool {
	return agent.AgentTool{
		Name:  "loop",
		Label: "Loop",
		Description: "Schedule prompts to run again later, and pace the self-paced loop the user began with /loop. " +
			"Use action schedule for something at a set time or at fixed intervals, cancel to remove one by id, " +
			"list to see them, pace to change when the self-paced loop runs next, and stop to end that loop.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"action":{"type":"string","enum":["schedule","cancel","list","pace","stop"],` +
			`"description":"schedule: add a scheduled prompt. cancel: remove one by id. list: show them. pace: set when the self-paced /loop runs next. stop: end the self-paced /loop."},` +
			`"interval":{"type":"string","description":"schedule: how often to repeat, e.g. \"5m\", \"2h\", \"1d\". At least one minute."},` +
			`"prompt":{"type":"string","description":"schedule: the prompt to run at each fire time."},` +
			`"recurring":{"type":"boolean","description":"schedule: true (default) fires on every match until cancelled or expired; false fires once."},` +
			`"id":{"type":"string","description":"cancel: the id the schedule action reported."},` +
			`"delay_seconds":{"type":"number","description":"pace: seconds before the next run of the self-paced loop, clamped to [60, 3600]."},` +
			`"reason":{"type":"string","description":"pace: one short sentence on why this delay was chosen."}` +
			`},"required":["action"],"additionalProperties":false}`),
		Execute: func(_ context.Context, _ string, params json.RawMessage, _ func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			var input struct {
				Action       string  `json:"action"`
				Interval     string  `json:"interval"`
				Prompt       string  `json:"prompt"`
				Recurring    *bool   `json:"recurring"`
				ID           string  `json:"id"`
				DelaySeconds float64 `json:"delay_seconds"`
				Reason       string  `json:"reason"`
			}
			if err := json.Unmarshal(params, &input); err != nil {
				return loopTextResult(err.Error(), true), nil
			}
			switch strings.TrimSpace(input.Action) {
			case "schedule":
				return loopScheduleAction(opts, input.Interval, input.Prompt, input.Recurring), nil
			case "cancel":
				return loopCancelAction(opts, input.ID), nil
			case "list":
				return loopListAction(opts), nil
			case "pace":
				return loopPaceAction(opts, input.DelaySeconds, input.Prompt), nil
			case "stop":
				return loopStopAction(opts), nil
			case "":
				return loopTextResult("Pass action: schedule, cancel, list, pace or stop.", true), nil
			default:
				return loopTextResult(fmt.Sprintf("Unknown action %q: use schedule, cancel, list, pace or stop.", input.Action), true), nil
			}
		},
	}
}

// loopScheduleAction arms a cron-scheduled prompt.
func loopScheduleAction(opts LoopToolOptions, intervalText, prompt string, recurringFlag *bool) agent.AgentToolResult {
	if opts.Scheduler == nil {
		return loopTextResult("Scheduling is not available in this session.", true)
	}
	recurring := true
	if recurringFlag != nil {
		recurring = *recurringFlag
	}
	prompt = ai.JSTrim(prompt)
	if prompt == "" {
		return loopTextResult("Pass the prompt to run at each fire time.", true)
	}
	interval, ok := ParseLoopInterval(strings.TrimSpace(intervalText))
	if !ok {
		return loopTextResult(fmt.Sprintf("Invalid interval %q: use e.g. 5m, 2h or 1d, at least one minute.", intervalText), true)
	}
	job, err := opts.Scheduler.Add(interval, prompt, recurring, opts.MaxAge)
	if err != nil {
		return loopTextResult(err.Error(), true)
	}
	if !recurring {
		return loopTextResult(fmt.Sprintf("Scheduled one-shot task %s (%s). It will fire once then delete itself.",
			job.ID, job.HumanSchedule), false)
	}
	return loopTextResult(fmt.Sprintf("Scheduled recurring job %s (%s). Cancel it with action cancel.",
		job.ID, job.HumanSchedule), false)
}

// loopCancelAction removes one scheduled prompt.
func loopCancelAction(opts LoopToolOptions, id string) agent.AgentToolResult {
	id = strings.TrimSpace(id)
	if opts.Scheduler == nil || !opts.Scheduler.Remove(id) {
		return loopTextResult(fmt.Sprintf("No scheduled job with id %q.", id), true)
	}
	return loopTextResult("Cancelled "+id+".", false)
}

// loopListAction reports the session's scheduled prompts.
func loopListAction(opts LoopToolOptions) agent.AgentToolResult {
	if opts.Scheduler == nil {
		return loopTextResult("No scheduled jobs.", false)
	}
	jobs := opts.Scheduler.Jobs()
	if len(jobs) == 0 {
		return loopTextResult("No scheduled jobs.", false)
	}
	var lines []string
	for _, job := range jobs {
		kind := "recurring"
		if !job.Recurring {
			kind = "one-shot"
		}
		lines = append(lines, fmt.Sprintf("%s — %s (%s), next run %s: %s",
			job.ID, job.HumanSchedule, kind, job.NextFire.Format(time.RFC3339), loopListedPrompt(job.Prompt)))
	}
	return loopTextResult(strings.Join(lines, "\n"), false)
}

// loopPaceAction changes when the armed self-paced loop runs next.
func loopPaceAction(opts LoopToolOptions, delaySeconds float64, prompt string) agent.AgentToolResult {
	// Clamp in seconds before converting: a float past the int64 nanosecond
	// range wraps negative in the Duration conversion.
	seconds := min(max(delaySeconds, loopWakeupMinDelay.Seconds()), loopWakeupMaxDelay.Seconds())
	delay := time.Duration(seconds * float64(time.Second))
	if opts.OnWakeup != nil {
		// A test seam still passes the prompt through.
		prompt = ai.JSTrim(prompt)
		if prompt == "" {
			return loopTextResult("Pass the prompt the next run repeats.", true)
		}
		opts.OnWakeup(delay, prompt)
	} else if opts.Scheduler != nil {
		// Only the interval changes: the armed job holds the prompt, so a new job
		// is not armed here (D568).
		if !opts.Scheduler.SetWakeupDelay(delay) {
			return loopTextResult("No self-paced loop is armed. Start one with /loop <prompt>.", true)
		}
	}
	return loopTextResult(fmt.Sprintf("The loop resumes in %s.", humanDuration(delay)), false)
}

// loopStopAction ends the armed self-paced loop.
func loopStopAction(opts LoopToolOptions) agent.AgentToolResult {
	if opts.OnStop != nil {
		opts.OnStop()
	} else if opts.Scheduler != nil {
		opts.Scheduler.ClearWakeup()
	}
	return loopTextResult("The loop has ended. No further wakeups will fire.", false)
}

// humanDuration renders a delay the way a person reads it.
func humanDuration(d time.Duration) string {
	switch {
	case d >= time.Hour && d%time.Hour == 0:
		hours := int(d / time.Hour)
		if hours == 1 {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", hours)
	case d >= time.Minute && d%time.Minute == 0:
		minutes := int(d / time.Minute)
		if minutes == 1 {
			return "1 minute"
		}
		return fmt.Sprintf("%d minutes", minutes)
	default:
		return fmt.Sprintf("%d seconds", int(d/time.Second))
	}
}
