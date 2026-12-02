package coding

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// newLoopFeatureSession builds a session with the scheduling tools installed and
// a scheduler whose jobs can be inspected.
func newLoopFeatureSession(t *testing.T) (*AgentSession, *LoopScheduler) {
	t.Helper()
	manager, dir := newTestSession(t)
	scheduler := NewLoopScheduler(nil, nil)
	t.Cleanup(scheduler.Stop)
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
	t.Cleanup(session.Dispose)
	return session, scheduler
}

// Turning the loop feature off removes the scheduling tools from the registry
// and the active set, and drops the jobs, so /loop cannot fire behind the user's
// back. Turning it back on restores the tools.
func TestLoopFeatureToggleEnablesAndDisables(t *testing.T) {
	session, scheduler := newLoopFeatureSession(t)
	hasTool := func(name string) bool {
		for _, candidate := range session.ToolNames() {
			if candidate == name {
				return true
			}
		}
		return false
	}
	active := func(name string) bool {
		for _, candidate := range session.GetActiveToolNames() {
			if candidate == name {
				return true
			}
		}
		return false
	}
	if !hasTool("get_loop") || !active("get_loop") || !hasTool("set_loop") || !active("set_loop") {
		t.Fatal("the scheduling tools were not registered at startup")
	}
	if _, err := scheduler.Add(5*time.Minute, "poll", 0); err != nil {
		t.Fatalf("Add: %v", err)
	}

	session.SetLoopFeatureEnabled(false)
	if hasTool("set_loop") || hasTool("get_loop") {
		t.Fatalf("a scheduling tool stayed registered: %v", session.ToolNames())
	}
	if active("set_loop") || active("get_loop") {
		t.Fatal("a loop tool stayed in the active set")
	}
	if _, armed := scheduler.Job(); armed {
		t.Fatal("a loop stayed armed after disabling the feature")
	}

	session.SetLoopFeatureEnabled(true)
	if !hasTool("set_loop") || !active("set_loop") || !hasTool("get_loop") || !active("get_loop") {
		t.Fatalf("turning the feature back on did not restore the tools: %v", session.ToolNames())
	}
}

// A user who turned one scheduling tool off in /tools does not get it back when
// the feature is toggled, the same rule the goal tools follow (D497).
func TestLoopFeatureToggleRespectsToolToggle(t *testing.T) {
	session, _ := newLoopFeatureSession(t)
	if err := session.SetToolEnabled("set_loop", false); err != nil {
		t.Fatalf("SetToolEnabled: %v", err)
	}
	session.SetLoopFeatureEnabled(false)
	session.SetLoopFeatureEnabled(true)
	for _, name := range session.GetActiveToolNames() {
		if name == "set_loop" {
			t.Fatalf("set_loop came back although /tools turned it off: %v", session.GetActiveToolNames())
		}
	}
	if !strings.Contains(strings.Join(session.ToolNames(), ","), "set_loop") {
		t.Fatal("set_loop left the registry entirely, so /tools can no longer show it")
	}
}

// AdoptLoopScheduler replaces the session's scheduler, but the scheduling tools
// were already registered, and registerLoopToolsLocked skips a name that exists.
// The registered tools therefore keep closures over the OLD scheduler, so a
// list and cancel can read different ones.
func TestAdoptLoopSchedulerRewiresRegisteredTools(t *testing.T) {
	first := NewLoopScheduler(nil, nil)
	defer first.Stop()
	second := NewLoopScheduler(nil, nil)
	defer second.Stop()

	manager, dir := newTestSession(t)
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, StreamFn: stubStreamFn, ConvertToLlm: ConvertToLlm,
		Model:         &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000},
		Tools:         []agent.AgentTool{testTool("read")},
		LoopScheduler: first,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()

	session.AdoptLoopScheduler(second, LoopRecurringMaxAge)

	// The registered tool must write to the adopted scheduler: a call through the
	// session schedules there and nowhere else.
	scheduled := callToolByName(t, session, "set_loop", `{"interval":"5m","prompt":"poll"}`)
	if !strings.Contains(scheduled, "Every 5 minutes") {
		t.Fatalf("the loop tool did not schedule through the session:\n%s", scheduled)
	}
	if job, armed := second.Job(); !armed || job.Prompt != "poll" {
		t.Fatalf("the adopted scheduler holds %+v (%v), want the loop the tool started", job, armed)
	}
	if _, armed := first.Job(); armed {
		t.Fatal("the replaced scheduler holds a loop")
	}
}

// callToolByName runs one registered tool and returns its text.
func callToolByName(t *testing.T, session *AgentSession, name string, params string) string {
	t.Helper()
	session.control.stateMu.Lock()
	definition, ok := session.control.Tools[name]
	session.control.stateMu.Unlock()
	if !ok {
		t.Fatalf("tool %q is not registered", name)
	}
	result, err := definition.Tool.Execute(t.Context(), "call", json.RawMessage(params), nil)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var text strings.Builder
	for _, block := range result.Content {
		if value, ok := block.(ai.TextContent); ok {
			text.WriteString(value.Text)
		}
	}
	return text.String()
}

// cancel must act on the scheduler the session currently holds. When a
// rebind left jobs on the outgoing scheduler, the tool's captured Scheduler was
// the old one: it reported "No scheduled job" for a job it had just removed, and
// the old scheduler kept firing it.
func TestAdoptLoopSchedulerDrainsTheOutgoingOne(t *testing.T) {
	first := NewLoopScheduler(nil, nil)
	defer first.Stop()
	second := NewLoopScheduler(nil, nil)
	defer second.Stop()
	if _, err := first.Add(time.Minute, "stale", 0); err != nil {
		t.Fatalf("Add: %v", err)
	}

	manager, dir := newTestSession(t)
	session, err := NewAgentSession(&SessionConfig{
		Cwd: dir, Sessions: manager, StreamFn: stubStreamFn, ConvertToLlm: ConvertToLlm,
		Model:         &ai.Model{ID: "m", API: ai.APIAnthropicMessages, Provider: "anthropic", ContextWindow: 100000},
		Tools:         []agent.AgentTool{testTool("read")},
		LoopScheduler: first,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Dispose()

	session.AdoptLoopScheduler(second, LoopRecurringMaxAge)
	// The outgoing scheduler holds nothing, so no orphaned timer keeps firing.
	if _, armed := first.Job(); armed {
		t.Fatal("adopting left a loop on the outgoing scheduler")
	}
	// And the tool acts on the new one: a call through the session schedules
	// there, not on the scheduler it replaced.
	scheduled := callToolByName(t, session, "set_loop", `{"interval":"5m","prompt":"live"}`)
	if !strings.Contains(scheduled, "Every 5 minutes") {
		t.Fatalf("the loop tool did not schedule on the adopted scheduler: %q", scheduled)
	}
	if job, armed := second.Job(); !armed || job.Prompt != "live" {
		t.Fatalf("the live scheduler holds %+v (%v), want the loop just started", job, armed)
	}
	if _, armed := first.Job(); armed {
		t.Fatal("the outgoing scheduler gained a loop")
	}
}
