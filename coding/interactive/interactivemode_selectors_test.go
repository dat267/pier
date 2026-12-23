package interactive

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/internal/offloop"
	"github.com/dat267/pier/tui"
)

// selectorTestSession implements SelectorSession.
type selectorTestSession struct {
	thinkingLevel   ai.ThinkingLevel
	levels          []ai.ThinkingLevel
	forkMessages    []coding.UserMessageFork
	abortCalls      int
	abortSummary    int
	compacting      bool
	streaming       bool
	navigateResult  *coding.NavigateTreeResult
	navigateErr     error
	navigateCalls   []string
	navigateOptions []coding.NavigateTreeOptions
	onAbort         func()
	onNavigate      func()
}

func (s *selectorTestSession) ThinkingLevel() ai.ThinkingLevel { return s.thinkingLevel }
func (s *selectorTestSession) GetAvailableThinkingLevels() []ai.ThinkingLevel {
	return s.levels
}
func (s *selectorTestSession) SetThinkingLevel(level ai.ThinkingLevel, _ ...coding.ModelMutationOptions) {
	s.thinkingLevel = level
}
func (s *selectorTestSession) GetUserMessagesForForking() []coding.UserMessageFork {
	return s.forkMessages
}
func (s *selectorTestSession) NavigateTree(_ context.Context, targetID string, options coding.NavigateTreeOptions) (*coding.NavigateTreeResult, error) {
	s.navigateCalls = append(s.navigateCalls, targetID)
	s.navigateOptions = append(s.navigateOptions, options)
	if s.onNavigate != nil {
		s.onNavigate()
	}
	return s.navigateResult, s.navigateErr
}
func (s *selectorTestSession) IsStreaming() bool  { return s.streaming }
func (s *selectorTestSession) IsCompacting() bool { return s.compacting }
func (s *selectorTestSession) Abort(context.Context) {
	s.abortCalls++
	if s.onAbort != nil {
		s.onAbort()
	}
}
func (s *selectorTestSession) AbortBranchSummary() { s.abortSummary++ }

func newSelectorTestWiring(t *testing.T) (*SelectorWiring, *selectorTestSession, *tui.Container, *CustomEditor) {
	t.Helper()
	SetCustomThemesDir(t.TempDir())
	SetRegisteredThemes(nil)
	SetTrueColorSupport(true)
	SetStyleColorsEnabled(true)
	InitTheme("dark", false)

	screen := tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	editorContainer := &tui.Container{}
	editor := NewCustomEditor(editorTestHost{}, tui.EditorTheme{}, NewAppKeybindingsManager(nil, ""), CustomEditorOptions{})
	editorContainer.AddChild(editor)
	settings := coding.NewInMemorySettingsManager(nil, coding.SettingsManagerCreateOptions{})
	session := &selectorTestSession{thinkingLevel: "medium", levels: []ai.ThinkingLevel{"off", "medium", "high"}}
	wiring := &SelectorWiring{
		Slot:     NewSelectorSlot(screen, editorContainer, editor),
		Session:  session,
		Settings: settings,
	}
	return wiring, session, editorContainer, editor
}

func requireTreeSelector(t *testing.T, wiring *SelectorWiring) *TreeSelectorComponent {
	t.Helper()
	selector := wiring.Slot.ActiveSelectorComponent()
	tree, ok := selector.(*TreeSelectorComponent)
	if !ok {
		t.Fatalf("selector type = %T, want *TreeSelectorComponent", selector)
	}
	return tree
}

// pi v1.4.0 (4a080252), interactive-mode.ts showSelector closes over the
// selector's own dispose callback, not the current slot's disposer. A stale
// async completion must not cancel a replacement selector's background work.
func TestSelectorSlotStaleDoneDoesNotDisposeReplacement(t *testing.T) {
	component := &staticRendererComponent{lines: []string{"selector"}}
	slot := NewSelectorSlot(nil, &tui.Container{}, component)
	var staleDone, currentDone func()
	oldDisposals, newDisposals := 0, 0
	slot.Show(func(done func()) CreatedSelector {
		staleDone = done
		return CreatedSelector{Component: component, Dispose: func() { oldDisposals++ }}
	})
	slot.Show(func(done func()) CreatedSelector {
		currentDone = done
		return CreatedSelector{Component: component, Dispose: func() { newDisposals++ }}
	})
	if oldDisposals != 1 || newDisposals != 0 {
		t.Fatalf("replacement disposals = old:%d new:%d", oldDisposals, newDisposals)
	}
	staleDone()
	if newDisposals != 0 || !slot.HasActiveSelector() {
		t.Fatalf("stale completion touched replacement: disposals=%d active=%v", newDisposals, slot.HasActiveSelector())
	}
	currentDone()
	if newDisposals != 1 || slot.HasActiveSelector() {
		t.Fatalf("current completion failed to close itself: disposals=%d active=%v", newDisposals, slot.HasActiveSelector())
	}
}

// invalidatingComponent counts editor invalidations while selector coverage
// hides the editor from the owner loop.
type invalidatingComponent struct {
	*tui.Text
	invalidates int
}

func (c *invalidatingComponent) Invalidate() {
	c.invalidates++
	c.Text.Invalidate()
}

// pi v1.11.0 a8dce15a0 modes/interactive/interactive-mode.ts selector done:
// the editor missed invalidations while a selector replaced it, so restoring
// it invalidates it first.
func TestSelectorRestoreInvalidatesEditor(t *testing.T) {
	editor := &invalidatingComponent{Text: tui.NewText("editor", 0, 0, nil)}
	container := &tui.Container{}
	container.AddChild(editor)
	slot := NewSelectorSlot(nil, container, editor)
	var done func()
	slot.Show(func(finish func()) CreatedSelector {
		done = finish
		return CreatedSelector{Component: tui.NewText("selector", 0, 0, nil)}
	})
	done()
	if editor.invalidates != 1 {
		t.Fatalf("editor invalidations = %d, want 1 when the selector closes", editor.invalidates)
	}
	if len(container.Children) != 1 || container.Children[0] != tui.Component(editor) {
		t.Fatal("editor not restored after selector closed")
	}
}

// TestSelectorSlot covers the editor-replacement plumbing.
func TestSelectorSlot(t *testing.T) {
	wiring, _, container, editor := newSelectorTestWiring(t)
	slot := wiring.Slot

	selector := &staticRendererComponent{lines: []string{"selector"}}
	focus := &staticRendererComponent{lines: []string{"focus"}}
	var done1 func()
	slot.Show(func(done func()) CreatedSelector {
		done1 = done
		return CreatedSelector{Component: selector, Focus: focus}
	})
	if !slot.HasActiveSelector() {
		t.Fatal("selector not active")
	}
	if len(container.Children) != 1 || container.Children[0] != tui.Component(selector) {
		t.Fatalf("children = %v", container.Children)
	}
	done1()
	if slot.HasActiveSelector() {
		t.Fatal("selector still active")
	}
	if len(container.Children) != 1 || container.Children[0] != tui.Component(editor) {
		t.Fatal("editor not restored")
	}

	// A stale done callback from a replaced selector is ignored.
	var done2, done3 func()
	slot.Show(func(done func()) CreatedSelector {
		done2 = done
		return CreatedSelector{Component: selector, Focus: focus}
	})
	slot.Show(func(done func()) CreatedSelector {
		done3 = done
		return CreatedSelector{Component: selector, Focus: focus}
	})
	done2() // stale
	if !slot.HasActiveSelector() {
		t.Fatal("stale done closed the active selector")
	}
	done3()
	if slot.HasActiveSelector() {
		t.Fatal("active selector not closed")
	}

	// DisposeActiveSelector releases the selector but leaves the editor container
	// alone (interactive-mode.ts disposeActiveSelector only clears the token and
	// runs dispose; the caller clears the container), so the shown component is
	// still the selector.
	slot.Show(func(done func()) CreatedSelector {
		return CreatedSelector{Component: selector, Focus: focus}
	})
	slot.DisposeActiveSelector()
	if slot.HasActiveSelector() {
		t.Fatal("selector still active after dispose")
	}
	if len(container.Children) != 1 || container.Children[0] != tui.Component(selector) {
		t.Fatalf("dispose swapped the container's child: %v; want the selector left in place", container.Children)
	}
}

// pi v1.10.0 23b38e60d interactive-mode.ts handleTreeSelection calls
// restoreQueuedMessagesToEditor() with no options and then awaits
// session.abort(), which leaves an independent user bash command running.
// The restore seam must not abort the session on its own.
func TestSelectorRestoreQueuedMessagesDoesNotAbort(t *testing.T) {
	app, cleanup := newTestApp(t)
	defer cleanup()
	original := app.queue.Session
	session := &queueTestSession{}
	app.queue.Session = session
	defer func() { app.queue.Session = original }()

	newSelectorWiring(app).RestoreQueuedMessagesToEditor()
	if session.abortCalls != 0 {
		t.Fatalf("restore aborted the session %d times, want 0", session.abortCalls)
	}
}

// pi v1.10.0 23b38e60d interactive-mode.ts showThinkingSelector passes
// getDefaultThinkingLevel() ?? DEFAULT_THINKING_LEVEL to the component, so an
// empty stored value marks no level as the default.
func TestThinkingSelectorKeepsEmptyStoredDefault(t *testing.T) {
	wiring, _, _, _ := newSelectorTestWiring(t)
	wiring.Settings.SetDefaultThinkingLevel("")
	wiring.ShowThinkingSelector()
	selector, ok := wiring.Slot.ActiveSelectorComponent().(*ThinkingSelectorComponent)
	if !ok {
		t.Fatalf("selector = %T", wiring.Slot.ActiveSelectorComponent())
	}
	if len(selector.allItems) == 0 {
		t.Fatal("thinking selector has no items")
	}
	for _, item := range selector.allItems {
		if strings.Contains(item.Description, "· default") {
			t.Fatalf("item %q marked default with an empty stored value: %q", item.Value, item.Description)
		}
	}
}

// TestSelectorThinking covers the thinking selector and command.
func TestSelectorThinking(t *testing.T) {
	wiring, session, _, _ := newSelectorTestWiring(t)
	statuses := []string{}
	errors := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	wiring.ShowError = func(message string) { errors = append(errors, message) }

	// Unknown level.
	wiring.HandleThinkingCommand("bogus")
	if len(errors) != 1 || errors[0] != `Unknown thinking level "bogus". Available levels: off, medium, high.` {
		t.Fatalf("errors = %v", errors)
	}
	// Exact match (case-insensitive).
	wiring.HandleThinkingCommand("HIGH")
	if session.thinkingLevel != "high" {
		t.Fatalf("level = %q", session.thinkingLevel)
	}
	if got := lastStatusMessage(t, statuses); got != "Thinking level: high" {
		t.Fatalf("status = %q, want %q", got, "Thinking level: high")
	}
	// Empty search opens the selector.
	wiring.HandleThinkingCommand("")
	if !wiring.Slot.HasActiveSelector() {
		t.Fatal("selector not opened")
	}
	// The selector's select callback sets the level and closes the slot.
	selector := wiring.Slot.ActiveSelectorComponent()
	thinking, ok := selector.(*ThinkingSelectorComponent)
	if !ok {
		t.Fatalf("selector type = %T", selector)
	}
	thinking.Select("off")
	if session.thinkingLevel != "off" || wiring.Slot.HasActiveSelector() {
		t.Fatalf("level = %q, active = %v", session.thinkingLevel, wiring.Slot.HasActiveSelector())
	}
}

// TestSelectorUserMessages covers the fork selector.
func TestSelectorUserMessages(t *testing.T) {
	wiring, session, _, _ := newSelectorTestWiring(t)
	statuses := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }

	// No messages.
	wiring.ShowUserMessageSelector(context.Background())
	if got := lastStatusMessage(t, statuses); got != "No messages to fork from" {
		t.Fatalf("status = %q, want %q", got, "No messages to fork from")
	}

	session.forkMessages = []coding.UserMessageFork{
		{EntryID: "e1", Text: "first"},
		{EntryID: "e2", Text: "second"},
	}
	selected := ""
	wiring.RuntimeFork = func(_ context.Context, entryID string, _ bool, onDone func(*SelectorForkResult, error)) {
		selected = entryID
		text := "forked text"
		onDone(&SelectorForkResult{SelectedText: &text}, nil)
	}
	wiring.OnEditorText = func(text string) { selected += ":" + text }
	wiring.ShowUserMessageSelector(context.Background())
	selector := wiring.Slot.ActiveSelectorComponent()
	userSelector, ok := selector.(*UserMessageSelectorComponent)
	if !ok {
		t.Fatalf("selector type = %T", selector)
	}
	// The last message is preselected.
	if userSelector.GetMessageList().SelectedIndex() != 1 {
		t.Fatalf("selected index = %d", userSelector.GetMessageList().SelectedIndex())
	}
	userSelector.Select("e2")
	if selected != "e2:forked text" {
		t.Fatalf("selected = %q", selected)
	}
	if got := lastStatusMessage(t, statuses); got != "Forked to new session" {
		t.Fatalf("status = %q, want %q", got, "Forked to new session")
	}
}

// TestSelectorTrust covers the trust selector.
func TestSelectorTrust(t *testing.T) {
	wiring, _, _, _ := newSelectorTestWiring(t)
	wiring.AgentDir = t.TempDir()
	manager := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
	wiring.SessionInfo = manager
	statuses := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }

	wiring.ShowTrustSelector()
	if !wiring.Slot.HasActiveSelector() {
		t.Fatal("trust selector not opened")
	}
	selector := wiring.Slot.ActiveSelectorComponent()
	trust, ok := selector.(*TrustSelectorComponent)
	if !ok {
		t.Fatalf("selector type = %T", selector)
	}
	// Select trust: the decision is persisted and the status shown.
	trust.Select(TrustSelection{Trusted: true, Updates: []coding.ProjectTrustUpdate{
		{Path: "/tmp/proj", Decision: new(true)},
	}})
	if got := lastStatusMessage(t, statuses); got != "Saved trust decision: trusted. Restart pi for this to take effect." {
		t.Fatalf("status = %q, want the saved-trust confirmation", got)
	}
	store := coding.NewProjectTrustStore(wiring.AgentDir)
	if entry := store.GetEntry("/tmp/proj"); entry == nil || !entry.Decision {
		t.Fatalf("trust not persisted: %+v", entry)
	}
}

// TestSelectorTree covers the tree selector and navigation.
func TestSelectorTree(t *testing.T) {
	wiring, session, _, _ := newSelectorTestWiring(t)
	statuses := []string{}
	errors := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	wiring.ShowError = func(message string) { errors = append(errors, message) }
	wiring.TerminalRows = func() int { return 30 }

	manager := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
	wiring.SessionInfo = manager

	// No entries.
	wiring.ShowTreeSelector(context.Background(), "", false)
	if got := lastStatusMessage(t, statuses); got != "No entries in session" {
		t.Fatalf("status = %q, want %q", got, "No entries in session")
	}

	// Add a user message so the tree has one entry.
	manager.AppendMessage(ai.Message(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}}))
	wiring.ShowTreeSelector(context.Background(), "", false)
	selector := wiring.Slot.ActiveSelectorComponent()
	tree, ok := selector.(*TreeSelectorComponent)
	if !ok {
		t.Fatalf("selector type = %T", selector)
	}
	// Selecting the current leaf is only a no-op when the leaf stays put. A user
	// message moves the leaf to its parent and hands its text back to the editor,
	// so selecting it must navigate (interactive-mode.ts showTreeSelector checks
	// resolveTreeNavigationTarget(entry).newLeafId === entryId).
	leaf := manager.GetLeafID()
	if leaf == nil {
		t.Fatal("session has no leaf after the user message")
	}
	session.navigateResult = &coding.NavigateTreeResult{}
	tree.GetTreeList().OnSelect(*leaf)
	if len(session.navigateCalls) != 1 || session.navigateCalls[0] != *leaf {
		t.Fatalf("a user-message leaf must navigate, calls = %v, statuses = %v", session.navigateCalls, statuses)
	}
	if got := lastStatusMessage(t, statuses); got == "Already at this point" {
		t.Fatalf("status = %q, want a navigation result", got)
	}

	// Selecting a leaf that stays the leaf (an assistant message) is the no-op.
	manager.AppendMessage(ai.Message(&ai.AssistantMessage{Content: []ai.Content{ai.TextContent{Text: "done"}}}))
	assistantLeaf := manager.GetLeafID()
	if assistantLeaf == nil {
		t.Fatal("session has no leaf after the assistant message")
	}
	wiring.ShowTreeSelector(context.Background(), "", false)
	tree = requireTreeSelector(t, wiring)
	callsBefore := len(session.navigateCalls)
	tree.GetTreeList().OnSelect(*assistantLeaf)
	if len(session.navigateCalls) != callsBefore {
		t.Fatalf("an assistant leaf navigated: %v", session.navigateCalls)
	}
	if got := lastStatusMessage(t, statuses); got != "Already at this point" {
		t.Fatalf("status = %q, want %q", got, "Already at this point")
	}

	// Navigating to another entry reports success.
	session.navigateResult = &coding.NavigateTreeResult{}
	wiring.ShowTreeSelector(context.Background(), "", false)
	tree = requireTreeSelector(t, wiring)
	before := len(session.navigateCalls)
	tree.GetTreeList().OnSelect("other-entry")
	if len(session.navigateCalls) != before+1 || session.navigateCalls[before] != "other-entry" {
		t.Fatalf("navigate calls = %v", session.navigateCalls)
	}
	if got := lastStatusMessage(t, statuses); got != "Navigated to selected point" {
		t.Fatalf("status = %q, want %q", got, "Navigated to selected point")
	}

	// A compaction in flight reports the guard error.
	session.compacting = true
	wiring.ShowTreeSelector(context.Background(), "", false)
	tree = requireTreeSelector(t, wiring)
	tree.GetTreeList().OnSelect("another")
	if len(errors) != 1 || errors[0] != "Wait for the current compaction or tree navigation to finish before navigating the session tree." {
		t.Fatalf("errors = %v, want the busy guard message", errors)
	}
}

// The copy key in /tree copies the selected entry's text and reports it, or
// reports that the entry has none (pi v1.5.0 (f9a26365) interactive-mode.ts
// showTreeSelector selector.onCopy, from 3b686ac22). The port never wired the
// selector's OnCopy, so the key did nothing.
func TestTreeSelectorCopyKeyCopiesSelectedEntry(t *testing.T) {
	appKeybindings := NewAppKeybindingsManager(nil, "")
	previousBindings := tui.GetKeybindings()
	tui.SetKeybindings(appKeybindings.KeybindingsManager)
	t.Cleanup(func() { tui.SetKeybindings(previousBindings) })
	wiring, _, _, _ := newSelectorTestWiring(t)
	statuses := []string{}
	errs := []string{}
	copied := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	wiring.ShowError = func(message string) { errs = append(errs, message) }
	wiring.CopyToClipboard = func(text string) (bool, string) {
		copied = append(copied, text)
		return true, ""
	}
	wiring.TerminalRows = func() int { return 30 }
	manager := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
	wiring.SessionInfo = manager
	manager.AppendMessage(ai.Message(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "copy me"}}))

	wiring.ShowTreeSelector(context.Background(), "", false)
	tree, ok := wiring.Slot.ActiveSelectorComponent().(*TreeSelectorComponent)
	if !ok {
		t.Fatalf("selector type = %T", wiring.Slot.ActiveSelectorComponent())
	}
	tree.HandleInput("\x18") // ctrl+x, app.message.copy
	if len(copied) != 1 || copied[0] != "copy me" {
		t.Fatalf("copied = %q", copied)
	}
	if got := lastStatusMessage(t, statuses); got != "Copied selected message to clipboard" {
		t.Fatalf("status = %q, want %q", got, "Copied selected message to clipboard")
	}

	wiring.handleTreeCopy("", false)
	if len(errs) != 1 || errs[0] != "Selected entry has no text to copy" {
		t.Fatalf("errors = %v", errs)
	}
	wiring.CopyToClipboard = func(string) (bool, string) { return false, "Clipboard busy" }
	wiring.handleTreeCopy("text", true)
	if len(errs) != 2 || errs[1] != "Clipboard busy" {
		t.Fatalf("errors = %v", errs)
	}
}

// Upstream's /tree navigation does more than move the leaf: it rebuilds the
// transcript (chatContainer.clear() then renderInitialMessages()), offers the
// navigated point's message text in the editor when the editor is empty, and
// flushes the compaction queue (interactive-mode.ts, handleTreeSelection). The
// port moved the leaf and reported success, so the screen kept the old branch.
func TestTreeNavigationRebuildsTranscript(t *testing.T) {
	wiring, session, _, _ := newSelectorTestWiring(t)
	statuses := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	wiring.TerminalRows = func() int { return 30 }

	manager := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
	wiring.SessionInfo = manager
	manager.AppendMessage(ai.Message(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}}))

	rebuilds := 0
	flushes := 0
	editorTexts := []string{}
	wiring.RebuildChat = func() { rebuilds++ }
	wiring.FlushCompactionQueue = func() { flushes++ }
	wiring.SetNavigatedEditorText = func(text string) { editorTexts = append(editorTexts, text) }

	selectEntry := func(entryID string) {
		t.Helper()
		wiring.ShowTreeSelector(context.Background(), "", false)
		tree, ok := wiring.Slot.ActiveSelectorComponent().(*TreeSelectorComponent)
		if !ok {
			t.Fatalf("selector type = %T", wiring.Slot.ActiveSelectorComponent())
		}
		tree.GetTreeList().OnSelect(entryID)
	}

	// A successful navigation rebuilds the transcript and offers the point's text.
	session.navigateResult = &coding.NavigateTreeResult{EditorText: "SECOND QUESTION about beta"}
	selectEntry("earlier-entry")
	if rebuilds != 1 {
		t.Errorf("rebuilds = %d, want the transcript rebuilt once", rebuilds)
	}
	if len(editorTexts) != 1 || editorTexts[0] != "SECOND QUESTION about beta" {
		t.Errorf("editor texts = %v", editorTexts)
	}
	if flushes != 1 {
		t.Errorf("flushes = %d, want the compaction queue flushed once", flushes)
	}
	if got := lastStatusMessage(t, statuses); got != "Navigated to selected point" {
		t.Errorf("status = %q, want %q", got, "Navigated to selected point")
	}

	// A point whose message has no text leaves the editor alone.
	session.navigateResult = &coding.NavigateTreeResult{}
	selectEntry("no-text-entry")
	if rebuilds != 2 {
		t.Errorf("rebuilds = %d", rebuilds)
	}
	if len(editorTexts) != 1 {
		t.Errorf("an empty editor text should not reach the editor: %v", editorTexts)
	}

	// Cancelled and aborted navigations leave the screen alone.
	session.navigateResult = &coding.NavigateTreeResult{Cancelled: true}
	selectEntry("cancelled-entry")
	if rebuilds != 2 || flushes != 2 || len(editorTexts) != 1 {
		t.Errorf("a cancelled navigation rebuilt the transcript: rebuilds=%d flushes=%d texts=%v", rebuilds, flushes, editorTexts)
	}
	session.navigateResult = &coding.NavigateTreeResult{Aborted: true}
	selectEntry("aborted-entry")
	if rebuilds != 2 || flushes != 2 || len(editorTexts) != 1 {
		t.Errorf("an aborted navigation rebuilt the transcript: rebuilds=%d flushes=%d texts=%v", rebuilds, flushes, editorTexts)
	}
}

// Upstream's tree navigation shows the branch-summary indicator while the
// summary runs, points the editor's escape at abortBranchSummary, and clears
// both when the navigation finishes — on success, cancel and error alike
// (interactive-mode.ts, handleTreeSelection's try/finally). The port computed
// showingSummaryIndicator and then discarded it, and the indicator seam was a
// no-op, so a long summarization ran with nothing on screen saying escape
// would abort it.
func TestTreeNavigationSummaryIndicatorAndEscape(t *testing.T) {
	wiring, session, _, _ := newSelectorTestWiring(t)
	errorMessages := []string{}
	wiring.ShowError = func(message string) { errorMessages = append(errorMessages, message) }
	wiring.TerminalRows = func() int { return 30 }

	manager := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
	wiring.SessionInfo = manager
	manager.AppendMessage(ai.Message(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}}))

	// "Summarize" is chosen in the dialog every time.
	wiring.ShowExtensionSelector = func(context.Context, string, []string) (string, bool) {
		return "Summarize", true
	}

	shown := []StatusIndicatorKind{}
	cleared := []StatusIndicatorKind{}
	spacers := 0
	wiring.ShowStatusIndicator = func(kind StatusIndicatorKind) { shown = append(shown, kind) }
	wiring.ClearStatusIndicator = func(kind StatusIndicatorKind) { cleared = append(cleared, kind) }
	wiring.AddChatSpacer = func() { spacers++ }

	original := func() {}
	escape := original
	wiring.EditorEscapeHandler = func() func() { return escape }
	wiring.SetEditorEscapeHandler = func(handler func()) { escape = handler }

	// What the UI looks like from inside navigateTree, plus what escape does then.
	escapeDuringNavigation := func() {}
	session.onNavigate = func() { escapeDuringNavigation = escape }

	selectEntry := func(entryID string) {
		t.Helper()
		wiring.ShowTreeSelector(context.Background(), "", false)
		tree, ok := wiring.Slot.ActiveSelectorComponent().(*TreeSelectorComponent)
		if !ok {
			t.Fatalf("selector type = %T", wiring.Slot.ActiveSelectorComponent())
		}
		tree.GetTreeList().OnSelect(entryID)
	}

	// A completed summary: indicator shown and cleared, spacer, escape restored.
	session.navigateResult = &coding.NavigateTreeResult{}
	selectEntry("summarized-entry")
	if len(shown) != 1 || shown[0] != StatusBranchSummary {
		t.Errorf("indicators shown = %v, want one branch-summary indicator", shown)
	}
	if len(cleared) != 1 || cleared[0] != StatusBranchSummary {
		t.Errorf("indicators cleared = %v", cleared)
	}
	if spacers != 1 {
		t.Errorf("chat spacers = %d, want 1", spacers)
	}
	if !sameFunc(escape, original) {
		t.Errorf("the escape handler was not restored")
	}

	// Escape aborts the summary: the handler installed during navigation must be
	// the abort (and not the previous one).
	before := session.abortSummary
	escapeDuringNavigation()
	if session.abortSummary != before+1 {
		t.Errorf("escape during the summary did not abort it: %d -> %d", before, session.abortSummary)
	}

	// Cancelled and aborted summaries still show the indicator while the summary
	// runs and clear it afterwards, and they restore escape too.
	for _, result := range []*coding.NavigateTreeResult{{Cancelled: true}, {Aborted: true}} {
		shown, cleared = nil, nil
		session.navigateResult = result
		selectEntry("cancelled-entry")
		if len(shown) != 1 || shown[0] != StatusBranchSummary {
			t.Errorf("result %+v: shown = %v, want one branch-summary indicator", *result, shown)
		}
		if len(cleared) != 1 || cleared[0] != StatusBranchSummary {
			t.Errorf("result %+v: cleared = %v", *result, cleared)
		}
		if !sameFunc(escape, original) {
			t.Errorf("result %+v: escape handler not restored", *result)
		}
	}

	// An error from the session is reported and still tears the summary UI down.
	shown, cleared = nil, nil
	session.navigateResult = nil
	session.navigateErr = errors.New("navigate failed")
	selectEntry("failing-entry")
	if len(errorMessages) != 1 || errorMessages[0] != "navigate failed" {
		t.Errorf("errors = %v", errorMessages)
	}
	if len(cleared) != 1 || cleared[0] != StatusBranchSummary {
		t.Errorf("after an error: cleared = %v", cleared)
	}
	if !sameFunc(escape, original) {
		t.Errorf("after an error: escape handler not restored")
	}
}

// sameFunc reports whether two function values are the same function.
func sameFunc(a, b func()) bool {
	return reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer()
}

// Port of test/interactive-mode-tree-navigation.test.ts (upstream regression
// #9178 / PR #9179): the availability checks run after the summary dialogs and
// after an active response is aborted, and a rejection must not put the
// navigation's own UI on screen.
func TestTreeNavigationAvailability(t *testing.T) {
	const busy = "Wait for the current compaction or tree navigation to finish before navigating the session tree."

	newWiring := func(t *testing.T) (*SelectorWiring, *selectorTestSession, *int) {
		t.Helper()
		wiring, session, _, _ := newSelectorTestWiring(t)
		wiring.TerminalRows = func() int { return 30 }
		manager := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
		wiring.SessionInfo = manager
		manager.AppendMessage(ai.Message(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}}))
		restores := 0
		wiring.RestoreQueuedMessagesToEditor = func() { restores++ }
		return wiring, session, &restores
	}
	selectEntry := func(t *testing.T, wiring *SelectorWiring, entryID string) {
		t.Helper()
		wiring.ShowTreeSelector(context.Background(), "", false)
		tree, ok := wiring.Slot.ActiveSelectorComponent().(*TreeSelectorComponent)
		if !ok {
			t.Fatalf("selector type = %T", wiring.Slot.ActiveSelectorComponent())
		}
		tree.GetTreeList().OnSelect(entryID)
	}

	for _, choice := range []string{"Summarize", "No summary"} {
		t.Run("preserves operation UI when choosing "+choice+" while busy", func(t *testing.T) {
			wiring, session, restores := newWiring(t)
			errorMessages := []string{}
			shown, cleared := []StatusIndicatorKind{}, []StatusIndicatorKind{}
			wiring.ShowError = func(message string) { errorMessages = append(errorMessages, message) }
			wiring.ShowStatusIndicator = func(kind StatusIndicatorKind) { shown = append(shown, kind) }
			wiring.ClearStatusIndicator = func(kind StatusIndicatorKind) { cleared = append(cleared, kind) }
			original := func() {}
			escape := original
			wiring.EditorEscapeHandler = func() func() { return escape }
			wiring.SetEditorEscapeHandler = func(handler func()) { escape = handler }
			leafBeforePtr := wiring.SessionInfo.GetLeafID()
			if leafBeforePtr == nil {
				t.Fatal("session has no leaf before navigation")
			}
			leafBefore := *leafBeforePtr

			// A compaction can start while the dialog is open.
			wiring.ShowExtensionSelector = func(context.Context, string, []string) (string, bool) {
				session.compacting = true
				return choice, true
			}
			selectEntry(t, wiring, "target-entry")

			if len(errorMessages) != 1 || errorMessages[0] != busy {
				t.Errorf("errors = %v, want the busy message", errorMessages)
			}
			if len(shown) != 0 || len(cleared) != 0 {
				t.Errorf("indicators shown/cleared = %v/%v, want none", shown, cleared)
			}
			if !sameFunc(escape, original) {
				t.Errorf("the escape handler was replaced")
			}
			if len(session.navigateCalls) != 0 {
				t.Errorf("navigation ran while busy: %v", session.navigateCalls)
			}
			if session.abortCalls != 0 || *restores != 0 {
				t.Errorf("abort/restore ran while not streaming: %d/%d", session.abortCalls, *restores)
			}
			if leafPtr := wiring.SessionInfo.GetLeafID(); leafPtr == nil || *leafPtr != leafBefore {
				t.Errorf("the leaf moved: %s -> %v", leafBefore, leafPtr)
			}
		})
	}

	t.Run("allows navigation when compaction finishes while the dialog is open", func(t *testing.T) {
		wiring, session, _ := newWiring(t)
		errorMessages := []string{}
		wiring.ShowError = func(message string) { errorMessages = append(errorMessages, message) }
		wiring.ShowStatusIndicator = func(StatusIndicatorKind) {}
		wiring.ClearStatusIndicator = func(StatusIndicatorKind) {}
		wiring.EditorEscapeHandler = func() func() { return func() {} }
		wiring.SetEditorEscapeHandler = func(func()) {}

		session.compacting = true
		wiring.ShowExtensionSelector = func(context.Context, string, []string) (string, bool) {
			session.compacting = false
			return "No summary", true
		}
		selectEntry(t, wiring, "target-entry")

		if len(errorMessages) != 0 {
			t.Errorf("errors = %v", errorMessages)
		}
		if len(session.navigateCalls) != 1 || session.navigateCalls[0] != "target-entry" {
			t.Fatalf("navigate calls = %v", session.navigateCalls)
		}
		if len(session.navigateOptions) != 1 || session.navigateOptions[0].Summarize {
			t.Errorf("navigate options = %+v, want no summarization", session.navigateOptions)
		}
	})

	t.Run("still aborts an active response before navigating", func(t *testing.T) {
		wiring, session, restores := newWiring(t)
		errorMessages := []string{}
		wiring.ShowError = func(message string) { errorMessages = append(errorMessages, message) }
		wiring.ShowExtensionSelector = func(context.Context, string, []string) (string, bool) {
			return "No summary", true
		}
		session.streaming = true
		session.onAbort = func() { session.streaming = false }
		abortSaw := false
		session.onNavigate = func() {
			abortSaw = session.streaming == false && session.abortCalls == 1 && *restores == 1
		}
		selectEntry(t, wiring, "target-entry")

		if !abortSaw {
			t.Errorf("the response was not aborted before navigating (aborts=%d restores=%d streaming=%v)",
				session.abortCalls, *restores, session.streaming)
		}
		if len(session.navigateCalls) != 1 {
			t.Errorf("navigate calls = %v", session.navigateCalls)
		}
		if len(errorMessages) != 0 {
			t.Errorf("errors = %v", errorMessages)
		}
	})

	t.Run("rechecks availability after the response abort settles", func(t *testing.T) {
		wiring, session, _ := newWiring(t)
		errorMessages := []string{}
		shown, cleared := []StatusIndicatorKind{}, []StatusIndicatorKind{}
		wiring.ShowError = func(message string) { errorMessages = append(errorMessages, message) }
		wiring.ShowStatusIndicator = func(kind StatusIndicatorKind) { shown = append(shown, kind) }
		wiring.ClearStatusIndicator = func(kind StatusIndicatorKind) { cleared = append(cleared, kind) }
		original := func() {}
		escape := original
		wiring.EditorEscapeHandler = func() func() { return escape }
		wiring.SetEditorEscapeHandler = func(handler func()) { escape = handler }

		session.streaming = true
		wiring.ShowExtensionSelector = func(context.Context, string, []string) (string, bool) {
			return "Summarize", true
		}
		// The abort settles into a compaction: the navigation must not proceed.
		session.onAbort = func() {
			session.streaming = false
			session.compacting = true
		}
		selectEntry(t, wiring, "target-entry")

		if len(errorMessages) != 1 || errorMessages[0] != busy {
			t.Errorf("errors = %v, want the busy message", errorMessages)
		}
		if len(shown) != 0 || len(cleared) != 0 {
			t.Errorf("indicators shown/cleared = %v/%v, want none", shown, cleared)
		}
		if !sameFunc(escape, original) {
			t.Errorf("the escape handler was replaced")
		}
		if len(session.navigateCalls) != 0 {
			t.Errorf("navigation ran after aborting into a compaction: %v", session.navigateCalls)
		}
	})
}

// TestTreeSelectorClearsItsNoticeWhenTheQueueIsStopped covers the queued build's
// rejected submission. `GoLatestContext` reports false when the queue is stopped,
// and the port ignored that, so /tree during shutdown left "Opening session
// tree…" on the status line forever: the build never ran and nothing cleared it.
func TestTreeSelectorClearsItsNoticeWhenTheQueueIsStopped(t *testing.T) {
	wiring, _, _, _ := newSelectorTestWiring(t)
	statuses := []string{}
	wiring.ShowStatus = func(message string) { statuses = append(statuses, message) }
	wiring.SessionInfo = coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(bool)})
	queue := offloop.New()
	queue.Stop()
	wiring.TreeQueue = queue
	wiring.PostToUI = func(fn func()) { fn() }

	wiring.ShowTreeSelector(context.Background(), "", false)

	if len(statuses) != 2 || statuses[0] != SessionTreeOpeningNotice || statuses[1] != "" {
		t.Fatalf("statuses = %q, want the notice then a clear", statuses)
	}
}

// A superseded selector's done() must not clear the slot, restore the editor, or
// move focus: the token guard is what stops a stale callback from tearing down the
// selector the user is looking at.
func TestSelectorSlotSupersededDoneIsInert(t *testing.T) {
	screen := tui.NewMainScreen(&fakeRendererTerminal{width: 80, height: 24}, false, "")
	container := &tui.Container{}
	editor := tui.NewText("editor", 0, 0, nil)
	container.AddChild(editor)
	slot := NewSelectorSlot(screen, container, editor)

	disposed := 0
	var staleDone func()
	slot.Show(func(done func()) CreatedSelector {
		staleDone = done
		return CreatedSelector{Component: tui.NewText("first", 0, 0, nil), Dispose: func() { disposed++ }}
	})
	slot.Show(func(done func()) CreatedSelector {
		return CreatedSelector{Component: tui.NewText("second", 0, 0, nil), Dispose: func() {}}
	})
	if !slot.HasActiveSelector() {
		t.Fatal("the second selector is not active")
	}
	staleDone()
	if !slot.HasActiveSelector() {
		t.Error("a superseded done() cleared the active selector")
	}
	if _, ok := container.Children[0].(*tui.Text); !ok || container.Children[0] == editor {
		t.Errorf("superseded done() replaced the shown component with %T", container.Children[0])
	}
	if disposed < 2 {
		t.Errorf("disposed %d times, want the stale selector released", disposed)
	}
}

// D676: /tree opens with the saved filter mode and the requested selection.
// Reference: pi v1.7.0 (fb0fe823) interactive-mode.ts showTreeSelector reads
// `const initialFilterMode = this.settingsManager.getTreeFilterMode();` and hands
// it to TreeSelectorComponent, and re-opens with `showTreeSelector(entryId)`
// after a cancelled summarization so the entry the user picked stays selected.
// The port accepted both parameters and dropped them: the build passed nil for
// the selection and hardcoded FilterDefault, so a saved "no-tools" filter was
// ignored and every return reloaded /tree on the current leaf.
func TestTreeSelectorOpensWithTheSavedFilterMode(t *testing.T) {
	wiring, _, _, _ := newSelectorTestWiring(t)
	wiring.ShowStatus = func(string) {}
	wiring.ShowError = func(string) {}
	wiring.TerminalRows = func() int { return 30 }

	manager := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
	manager.AppendMessage(ai.Message(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "hello"}}))
	wiring.SessionInfo = manager
	wiring.Settings.SetTreeFilterMode("no-tools")

	wiring.ShowTreeSelector(context.Background(), "", false)
	tree := requireTreeSelector(t, wiring)
	if got := tree.GetTreeList().filterMode; got != FilterNoTools {
		t.Fatalf("filter mode = %q, want %q", got, FilterNoTools)
	}
}

// D676: the requested entry is preselected, not the current leaf.
func TestTreeSelectorPreselectsTheRequestedEntry(t *testing.T) {
	wiring, _, _, _ := newSelectorTestWiring(t)
	wiring.ShowStatus = func(string) {}
	wiring.ShowError = func(string) {}
	wiring.TerminalRows = func() int { return 30 }

	manager := coding.NewSessionManager("/tmp/proj", &coding.SessionManagerOptions{Persist: new(false)})
	firstID := manager.AppendMessage(ai.Message(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "first"}}))
	manager.AppendMessage(ai.Message(&ai.UserMessage{Content: ai.StringOrBlocks{Text: "second"}}))
	if leaf := manager.GetLeafID(); leaf != nil && *leaf == firstID {
		t.Fatal("second message did not move the leaf")
	}
	wiring.SessionInfo = manager

	wiring.ShowTreeSelector(context.Background(), firstID, true)
	tree := requireTreeSelector(t, wiring)
	selected := tree.GetTreeList().GetSelectedNode()
	if selected == nil || selected.Entry.ID != firstID {
		t.Fatalf("selected = %v, want %q", selected, firstID)
	}
}
