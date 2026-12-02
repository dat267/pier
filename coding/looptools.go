package coding

// The loop feature's one tool: it repeats a prompt on an interval. Everything
// else about a loop is the user's: /loop status, pause and resume.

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
	"loop": "Repeat a prompt on an interval, for as long as the session stays open",
}

// loopToolGuidelines are the scheduling tools' prompt bullets. The first draws
// the line against the goal tools: repetition or a set time is a schedule, one
// objective worked on until it is done is a goal.
var loopToolGuidelines = map[string][]string{
	"loop": {
		"Use loop, not set_goal, when the user wants something repeated on an interval (\"every 10 minutes\"); a goal is one objective worked on until it is done, so it cannot express repetition.",
		"Do not try to pause, resume or list a loop with a tool: those belong to the user (/loop pause, /loop resume, /loop status), and a self-paced /loop re-arms itself without any call.",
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

// loopTool repeats a prompt on an interval. It takes only the interval and the
// prompt: the agent cannot list, cancel, pace or stop anything, because those are
// the user's business (/loop status, pause, resume) and a self-paced loop re-arms
// itself without being told to.
func loopTool(opts LoopToolOptions) agent.AgentTool {
	return agent.AgentTool{
		Name:  "loop",
		Label: "Loop",
		Description: "Repeat a prompt on an interval, for as long as the session stays open. " +
			"Use it when the user asks for something done every N minutes or hours rather than once; " +
			"calling it again retunes the loop that is already running.",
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
			return loopEveryAction(opts, input.Interval, input.Prompt), nil
		},
	}
}

// loopEveryAction repeats a prompt on an interval. There is no one-off form: a
// schedule that runs once is what set_goal is for, and a job that deleted itself
// after one fire was a second, unused shape in the same API.
func loopEveryAction(opts LoopToolOptions, intervalText, prompt string) agent.AgentToolResult {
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
	// A retune is not a second loop: the call changes the one that runs, so the
	// result says which of the two happened (D573).
	verb := "Loop started"
	if opts.Scheduler.Count() > 0 {
		verb = "Loop retuned"
	}
	job, err := opts.Scheduler.Add(interval, prompt, opts.MaxAge)
	if err != nil {
		return loopTextResult(err.Error(), true)
	}
	return loopTextResult(fmt.Sprintf("%s (%s). /loop status shows it and /loop pause holds it.",
		verb, job.HumanSchedule), false)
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
