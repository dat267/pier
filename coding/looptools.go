package coding

// The loop feature's two tools: set_loop repeats a prompt on an interval, and
// get_loop reads what is armed. Everything else about a loop is the user's:
// /loop pause, /loop resume and /loop status.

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
	"get_loop": "Read the armed loop's schedule, prompt and state",
	"set_loop": "Repeat a prompt on an interval, for as long as the session stays open",
}

// loopToolGuidelines are the scheduling tools' prompt bullets. The first draws
// the line against the goal tools: repetition or a set time is a schedule, one
// objective worked on until it is done is a goal.
var loopToolGuidelines = map[string][]string{
	"get_loop": {
		"Read get_loop before set_loop when you need to know what loop is already armed.",
	},
	"set_loop": {
		"Use set_loop, not set_goal, when the user wants something repeated on an interval (\"every 10 minutes\"); a goal is one objective worked on until it is done, so it cannot express repetition.",
		"Do not try to pause, resume or stop a loop with a tool: those belong to the user (/loop pause, /loop resume, /loop status), and a self-paced /loop re-arms itself without any call.",
	},
}

// loopToolDefinition registers one scheduling tool with its prompt entry.
func loopToolDefinition(tool agent.AgentTool) AgentToolDefinition {
	return AgentToolDefinition{Tool: tool, PromptSnippet: loopToolSnippets[tool.Name],
		PromptGuidelines: loopToolGuidelines[tool.Name]}
}

// loopSelfPacedNote tells the model a prompt is one run of a self-paced loop
// (D537, D568). It sees only the prompt, so without it nothing says the run
// repeats or how to stop it. The loop re-arms itself, so the note no longer asks
// for a wakeup every run; it says the loop continues and how the user stops it.
const loopSelfPacedNote = "(This is one run of a self-paced /loop. The loop re-arms itself, so it runs again " +
	"after this turn without any call; only the user stops it, with /loop pause.)"

// LoopSelfPacedPrompt appends the self-paced note to prompt, once.
func LoopSelfPacedPrompt(prompt string) string {
	return LoopPromptWithoutNote(prompt) + "\n\n" + loopSelfPacedNote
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

// loopPromptSentinel resolves back to the autonomous-loop instructions at fire
// time, so a self-paced loop can re-arm itself without repeating them.
const loopPromptSentinel = "<<autonomous-loop-dynamic>>"

// LoopToolOptions configure the scheduling tools.
type LoopToolOptions struct {
	// Scheduler owns the jobs. A nil scheduler leaves the tools inert.
	Scheduler *LoopScheduler
	// MaxAge is a recurring job's lifetime; zero means never expire.
	MaxAge time.Duration
}

// LoopTools builds the loop feature's tools over opts: get_loop reads, set_loop
// writes. The split follows the goal tools, so a model that knows get_goal and
// set_goal needs no second convention.
func LoopTools(opts LoopToolOptions) []agent.AgentTool {
	return []agent.AgentTool{getLoopTool(opts), setLoopTool(opts)}
}

// jsonResult builds a plain-text tool result.
func loopTextResult(text string, isError bool) agent.AgentToolResult {
	return agent.AgentToolResult{
		Content: []ai.Content{ai.TextContent{Text: text}},
		IsError: isError,
	}
}

// LoopJobView is the loop as get_loop reports it, or nil when none is armed.
// The shape is the goal tools' JSON view: the schedule a person reads, the
// prompt, and whether the loop is currently firing.
type LoopJobView struct {
	Prompt    string `json:"prompt"`
	Schedule  string `json:"schedule"`
	NextFire  string `json:"nextFire,omitempty"`
	SelfPaced bool   `json:"selfPaced"`
	Paused    bool   `json:"paused"`
}

// loopView renders the armed loop for get_loop, keeping the scheduler's clock so
// the next fire is the same time the timer uses.
func loopView(scheduler *LoopScheduler) *LoopJobView {
	if scheduler == nil {
		return nil
	}
	job, ok := scheduler.Job()
	if !ok {
		return nil
	}
	view := &LoopJobView{Prompt: LoopPromptWithoutNote(job.Prompt), Schedule: job.HumanSchedule,
		SelfPaced: job.SelfPaced, Paused: job.Paused}
	// A self-paced loop's "next run" is when the agent is idle, not a clock
	// time, so it is reported without one.
	if !job.NextFire.IsZero() && job.HumanSchedule != LoopWhenIdleSchedule {
		view.NextFire = job.NextFire.UTC().Format(time.RFC3339Nano)
	}
	return view
}

// getLoopTool reads the armed loop. It takes nothing, like get_goal: reading is
// not a change, and the model asks again after set_loop.
func getLoopTool(opts LoopToolOptions) agent.AgentTool {
	return agent.AgentTool{
		Name:        "get_loop",
		Label:       "Get Loop",
		Description: "Read the loop armed in this session: its schedule, its prompt, when it next runs and whether it is paused. Reports null when no loop is armed.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		Execute: func(_ context.Context, _ string, _ json.RawMessage, _ func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			view := loopView(opts.Scheduler)
			payload, err := ai.MarshalIndentJSON(view)
			if err != nil {
				return agent.AgentToolResult{}, err
			}
			details, _ := ai.MarshalJSON(map[string]any{"loop": view})
			return agent.AgentToolResult{
				Content: []ai.Content{ai.TextContent{Text: string(payload)}},
				Details: details,
			}, nil
		},
	}
}

// setLoopTool repeats a prompt on an interval. It takes only the interval and
// the prompt: the agent cannot pause, resume or stop a loop, because those are
// the user's (/loop pause, /loop resume, /loop status) and a self-paced loop
// re-arms itself without being told to.
func setLoopTool(opts LoopToolOptions) agent.AgentTool {
	return agent.AgentTool{
		Name:  "set_loop",
		Label: "Set Loop",
		Description: "Repeat a prompt on an interval, for as long as the session stays open. " +
			"Use it when the user asks for something done every N minutes or hours rather than once; " +
			"calling it again replaces the loop that is already running or paused.",
		Parameters: json.RawMessage(`{"type":"object","properties":{` +
			`"interval":{"type":"string","description":"How often to repeat, e.g. \"5m\", \"2h\", \"1d\". At least one minute."},` +
			`"prompt":{"type":"string","description":"The prompt to run at each repetition."}` +
			`},"required":["interval","prompt"],"additionalProperties":false}`),
		Execute: func(_ context.Context, _ string, params json.RawMessage, _ func(agent.AgentToolResult)) (agent.AgentToolResult, error) {
			var input struct {
				Interval string `json:"interval"`
				Prompt   string `json:"prompt"`
			}
			if err := json.Unmarshal(params, &input); err != nil {
				return loopTextResult(err.Error(), true), nil
			}
			return setLoopAction(opts, input.Interval, input.Prompt), nil
		},
	}
}

// loopEveryAction repeats a prompt on an interval. There is no one-off form: a
// schedule that runs once is what set_goal is for, and a job that deleted itself
// after one fire was a second, unused shape in the same API.
func setLoopAction(opts LoopToolOptions, intervalText, prompt string) agent.AgentToolResult {
	if opts.Scheduler == nil {
		return loopTextResult("Scheduling is not available in this session.", true)
	}
	prompt = ai.JSTrim(prompt)
	if prompt == "" {
		return loopTextResult("Pass the prompt to run at each repetition.", true)
	}
	interval, ok := ParseLoopInterval(strings.TrimSpace(intervalText))
	if !ok {
		return loopTextResult(fmt.Sprintf("Invalid interval %q: use e.g. 5m, 2h or 1d, at least one minute.", intervalText), true)
	}
	job, err := opts.Scheduler.Add(interval, prompt, opts.MaxAge)
	if err != nil {
		return loopTextResult(err.Error(), true)
	}
	// One wording whether this started the loop or replaced the one that was
	// running or paused (D581).
	return loopTextResult(fmt.Sprintf("Loop started (%s). /loop status shows it and /loop pause holds it.",
		job.HumanSchedule), false)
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
