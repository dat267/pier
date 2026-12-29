package interactive

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

func newReloadTestWiring(t *testing.T) (*CommandWiring, *commandTestSession) {
	t.Helper()
	wiring, session, _ := newCommandTestWiring(t)
	wiring.Editor = tui.NewEditor(nil, tui.EditorTheme{}, tui.EditorOptions{})
	wiring.EditorContainer = &tui.Container{}
	wiring.EditorContainer.AddChild(wiring.Editor)
	return wiring, session
}

// TestHandleReloadCommand covers the upstream reload flow: guards while
// streaming/compacting, the reload-box editor swap, the detached reload,
// settings reapplication, and the editor restore on success and failure.
func TestHandleReloadCommand(t *testing.T) {
	statuses := []string{}
	warnings := []string{}
	errorsShown := []string{}
	applied := 0

	wiring, session := newReloadTestWiring(t)
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	wiring.ShowWarning = func(message string) { warnings = append(warnings, message) }
	wiring.ShowError = func(message string) { errorsShown = append(errorsShown, message) }
	wiring.ApplyReloadedSettings = func() { applied++ }

	// Streaming: warn, nothing else happens.
	session.streaming = true
	wiring.HandleReloadCommand()
	if len(warnings) != 1 || !strings.Contains(warnings[0], "Wait for the current response to finish") {
		t.Fatalf("warnings = %v", warnings)
	}
	if wiring.EditorContainer.Children[0] != tui.Component(wiring.Editor) {
		t.Fatal("editor was swapped while streaming")
	}
	session.streaming = false

	// Compacting: warn.
	session.compacting = true
	wiring.HandleReloadCommand()
	if len(warnings) != 2 || !strings.Contains(warnings[1], "compaction") {
		t.Fatalf("warnings = %v", warnings)
	}
	session.compacting = false

	// Idle: the reload box swaps in, the work runs detached, the settings are
	// reapplied, and the editor is restored after the status message.
	reloaded := false
	modelsJSONError := ""
	keybindingsError := ""
	savedTrust := false
	var reloadErr error
	wiring.ReloadNow = func() (string, string, bool, error) {
		reloaded = true
		return modelsJSONError, keybindingsError, savedTrust, reloadErr
	}
	detached := 0
	mcpApplied := 0
	wiring.ReloadMCP = func() ReloadMCPPlan {
		return ReloadMCPPlan{
			Build: func(context.Context) (*coding.McpManager, []string) {
				detached++
				return &coding.McpManager{}, nil
			},
			Apply: func(*coding.McpManager) { mcpApplied++ },
		}
	}
	wiring.RunDetached = func(fn func()) bool { fn(); return true }
	wiring.HandleReloadCommand()

	if !reloaded || detached != 1 || mcpApplied != 1 {
		t.Fatalf("reloaded = %v, detached = %d, mcpApplied = %d", reloaded, detached, mcpApplied)
	}
	if applied != 1 {
		t.Fatalf("ApplyReloadedSettings calls = %d", applied)
	}
	if len(statuses) != 1 || !strings.Contains(statuses[0], "Reloaded "+reloadedItems) {
		t.Fatalf("statuses = %v", statuses)
	}
	if len(errorsShown) != 0 {
		t.Fatalf("errors = %v", errorsShown)
	}
	if wiring.EditorContainer.Children[0] != tui.Component(wiring.Editor) || wiring.EditorContainer.Children[0] == nil {
		t.Fatal("editor not restored")
	}

	// The trust-save suffix (upstream's savedImplicitProjectTrust wording).
	savedTrust = true
	wiring.HandleReloadCommand()
	if !strings.Contains(statuses[len(statuses)-1], "; saved project trust") {
		t.Fatalf("statuses = %v", statuses)
	}

	// A models.json error is reported separately from the failure path, and as a
	// warning: the reference calls showWarning, so a bad models.json paints a
	// yellow notice rather than a red error (D802).
	savedTrust = false
	modelsJSONError = "bad models.json"
	wiring.HandleReloadCommand()
	if !strings.Contains(warnings[len(warnings)-1], "models.json error: bad models.json") {
		t.Fatalf("warnings = %v", warnings)
	}
	for _, shown := range errorsShown {
		if strings.Contains(shown, "models.json") {
			t.Fatalf("a models.json error is not a failure: %v", errorsShown)
		}
	}
	if len(statuses) != 3 {
		t.Fatalf("reload continued after models.json error: %v", statuses)
	}

	// A reload failure restores the editor and reports the error; the
	// settings are not reapplied.
	modelsJSONError = ""
	reloadErr = errors.New("boom")
	wiring.HandleReloadCommand()
	if !strings.Contains(errorsShown[len(errorsShown)-1], "Reload failed: boom") {
		t.Fatalf("errors = %v", errorsShown)
	}
	if applied != 3 {
		t.Fatalf("ApplyReloadedSettings ran on failure: %d", applied)
	}
	if wiring.EditorContainer.Children[0] != tui.Component(wiring.Editor) {
		t.Fatal("editor not restored after failure")
	}

	// A keybindings.json that could not be used warns after a reload, after the
	// models.json notice (pi v1.10.0 2fffbca54, interactive-mode.ts reload).
	reloadErr = nil
	keybindingsError = "Invalid keybindings file /tmp/keybindings.json: expected a JSON object"
	wiring.HandleReloadCommand()
	if warnings[len(warnings)-1] != keybindingsError {
		t.Fatalf("warnings = %v", warnings)
	}
}

// Reference: pi v1.12.0 (145f6b3a1) interactive-mode.ts offerRadiusMcpServer
// awaits handleReloadCommand before showing its status, so a detached MCP
// rebuild must resolve the continuation only after it is installed.
func TestHandleReloadCommandRunsCompletionAfterDetachedBuild(t *testing.T) {
	wiring, _ := newReloadTestWiring(t)
	statuses := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	wiring.ReloadNow = func() (string, string, bool, error) { return "", "", false, nil }
	wiring.ReloadMCP = func() ReloadMCPPlan {
		return ReloadMCPPlan{
			Build: func(context.Context) (*coding.McpManager, []string) {
				return &coding.McpManager{}, nil
			},
			Apply: func(*coding.McpManager) {},
		}
	}
	var worker func()
	wiring.RunDetached = func(fn func()) bool { worker = fn; return true }
	completed := 0
	wiring.handleReloadCommand(func() {
		completed++
		statuses = append(statuses, "configured")
	})
	if completed != 0 || worker == nil {
		t.Fatalf("completed = %d, worker = %v before the detached build", completed, worker != nil)
	}
	worker()
	if completed != 1 {
		t.Fatalf("completion calls = %d, want 1", completed)
	}
	if len(statuses) != 2 || !strings.Contains(statuses[0], "Reloaded "+reloadedItems) || statuses[1] != "configured" {
		t.Fatalf("statuses = %v, want the reload status before the continuation", statuses)
	}
}

// Reference: pi v1.4.0 core/agent-session.ts reload reloads settings before
// extensions/mcp/index.ts session_start reads the MCP config and project trust.
func TestReloadLoadsSettingsBeforeMCP(t *testing.T) {
	for _, detached := range []bool{false, true} {
		name := "synchronous"
		if detached {
			name = "detached"
		}
		t.Run(name, func(t *testing.T) {
			wiring, _ := newReloadTestWiring(t)
			var calls []string
			wiring.ReloadNow = func() (string, string, bool, error) {
				calls = append(calls, "settings")
				return "", "", false, nil
			}
			wiring.ReloadMCP = func() ReloadMCPPlan {
				calls = append(calls, "plan")
				return ReloadMCPPlan{
					Build: func(context.Context) (*coding.McpManager, []string) {
						calls = append(calls, "build")
						return &coding.McpManager{}, nil
					},
					Apply: func(*coding.McpManager) { calls = append(calls, "apply") },
				}
			}
			if detached {
				wiring.RunDetached = func(fn func()) bool { fn(); return true }
			}
			wiring.HandleReloadCommand()
			if want := []string{"settings", "plan", "build", "apply"}; !slices.Equal(calls, want) {
				t.Fatalf("reload order = %v, want %v", calls, want)
			}
		})
	}
}

// TestReloadNoticeListsWhatIsReloaded pins the /reload notice to the work the
// port actually does. The notice came from upstream, extensions first — but
// extension mechanics are out of scope (D41), so the mode swapped the editor
// for a box announcing a reload that never happened. Everything else in the
// list is real: the session's reload re-reads settings, queue modes, context
// files, skills and the system/append prompt files, and the mode then re-reads
// keybindings, trust and the theme.
func TestReloadNoticeListsWhatIsReloaded(t *testing.T) {
	if strings.Contains(strings.ToLower(reloadedItems), "extension") {
		t.Fatalf("the /reload notice claims extensions: %q", reloadedItems)
	}
	for _, item := range []string{"keybindings", "skills", "prompts", "themes", "context files"} {
		if !strings.Contains(reloadedItems, item) {
			t.Errorf("the /reload notice no longer mentions %q: %q", item, reloadedItems)
		}
	}
}

// The MCP half of a /reload builds off the loop but applies on it: the build
// must not touch app state, and the apply must run on the loop after it lands.
func TestReloadMCPBuildsOffLoopAndAppliesOnTheLoop(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()

	writeMCPReloadConfig(t, app.mcpAgentDir, `{"mcpServers":{"docs":{"command":"unused","exposure":"direct"}}}`)
	plan := app.commands.ReloadMCP()

	// Hold the detached worker, then check that no manager was installed yet.
	gate := make(chan struct{})
	app.detachedStartGate = func() { <-gate }
	var built *coding.McpManager
	if !app.runDetached(func(context.Context) error {
		manager, _ := plan.Build(context.Background())
		built = manager
		app.ui.Post(func() { plan.Apply(manager) })
		return nil
	}) {
		t.Fatal("the detached worker was not admitted")
	}
	if app.mcpManager != nil {
		t.Fatal("a manager was installed before the build result landed")
	}
	close(gate)
	waitForConditionWithin(t, func() bool {
		app.ui.RenderNow(true)
		return app.mcpManager != nil && app.mcpManager == built
	}, 5*time.Second)
}

// TestReloadAppliesCommittedSettingsWhenDetachedWorkIsRejected covers the
// admission seam: ReloadNow reloads settings, keybindings and implicit project
// trust on the loop before the MCP rebuild asks for a detached slot. When that
// slot is busy the reload stops, but the settings it already committed cannot be
// rolled back, so the UI must reapply them or it keeps the old theme, padding,
// autocomplete and chat while the session already behaves per the new file.
//
// D658: the rejection applies the committed settings instead of leaving the UI
// stale. Reference: pi v1.7.0 (fb0fe823) modes/interactive/interactive-mode.ts
// handleReloadCommand applies the reloaded settings on the same synchronous path
// that reloads them; only the MCP half is deferred.
func TestReloadAppliesCommittedSettingsWhenDetachedWorkIsRejected(t *testing.T) {
	wiring, _ := newReloadTestWiring(t)
	var order []string
	wiring.ReloadNow = func() (string, string, bool, error) {
		order = append(order, "reload")
		return "", "", false, nil
	}
	wiring.ReloadMCP = func() ReloadMCPPlan {
		return ReloadMCPPlan{Build: func(context.Context) (*coding.McpManager, []string) {
			return nil, nil
		}}
	}
	wiring.RunDetached = func(func()) bool { return false }
	wiring.ApplyReloadedSettings = func() { order = append(order, "apply") }
	wiring.ShowWarning = func(message string) { order = append(order, "warn") }
	// newReloadTestWiring wires no theme; ApplyReloadedSettings is the only app
	// state the rejection path has to touch here.
	wiring.HandleReloadCommand()

	if len(order) < 2 || order[0] != "reload" {
		t.Fatalf("order = %v, want the reload first", order)
	}
	if !slices.Contains(order, "apply") {
		t.Fatalf("the committed settings were never applied to the UI: %v", order)
	}
}
