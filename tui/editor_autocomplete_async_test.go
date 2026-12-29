package tui

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// loopHost simulates the UI owner loop: Post queues callbacks that the test
// drains explicitly, so a provider result is applied only when the owner runs.
type loopHost struct {
	mu      sync.Mutex
	posts   []func()
	posted  chan struct{}
	renders int
}

func newLoopHost() *loopHost { return &loopHost{posted: make(chan struct{}, 64)} }

func (h *loopHost) Rows() int { return 10 }

func (h *loopHost) RequestRender(force bool) {
	h.mu.Lock()
	h.renders++
	h.mu.Unlock()
}

func (h *loopHost) Post(fn func()) {
	h.mu.Lock()
	h.posts = append(h.posts, fn)
	h.mu.Unlock()
	select {
	case h.posted <- struct{}{}:
	default:
	}
}

func (h *loopHost) drain() {
	for {
		h.mu.Lock()
		posts := h.posts
		h.posts = nil
		h.mu.Unlock()
		if len(posts) == 0 {
			return
		}
		for _, fn := range posts {
			fn()
		}
	}
}

func (h *loopHost) waitPost(t *testing.T) {
	t.Helper()
	select {
	case <-h.posted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a posted callback")
	}
}

// scriptedProvider returns a fixed suggestion set, optionally blocking until the
// test releases it so the request can be observed mid-flight.
type scriptedProvider struct {
	mu          sync.Mutex
	calls       int
	contexts    []context.Context
	started     chan struct{}
	release     chan struct{}
	suggestions *AutocompleteSuggestions
}

func (p *scriptedProvider) TriggerCharacters() []string { return nil }

func (p *scriptedProvider) GetSuggestions(ctx context.Context, lines []string, cursorLine int, cursorCol int, force bool) *AutocompleteSuggestions {
	p.mu.Lock()
	p.calls++
	p.contexts = append(p.contexts, ctx)
	p.mu.Unlock()
	if p.started != nil {
		select {
		case p.started <- struct{}{}:
		default:
		}
	}
	if p.release != nil {
		<-p.release
	}
	return p.suggestions
}

func (p *scriptedProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *scriptedProvider) firstContext() context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.contexts) == 0 {
		return nil
	}
	return p.contexts[0]
}

func (p *scriptedProvider) ApplyCompletion(lines []string, cursorLine int, cursorCol int, item AutocompleteItem, prefix string) CompletionResult {
	return CompletionResult{Lines: lines, CursorLine: cursorLine, CursorCol: cursorCol}
}

type stubTimer struct{}

func (stubTimer) Stop() bool { return false }

// TestEditorAutocompleteRunsOffLoop follows v1.2.0 editor.ts
// requestAutocomplete/startAutocompleteRequest/runAutocompleteRequest: the
// provider runs off the owner loop and its result is applied through the
// owner's Post, never synchronously under the editor.
func TestEditorAutocompleteRunsOffLoop(t *testing.T) {
	saved := autocompleteDebounceDelay
	autocompleteDebounceDelay = 0
	defer func() { autocompleteDebounceDelay = saved }()

	host := newLoopHost()
	editor := NewEditor(host, editorTestTheme(), EditorOptions{})
	provider := &scriptedProvider{
		started:     make(chan struct{}, 4),
		release:     make(chan struct{}),
		suggestions: &AutocompleteSuggestions{Prefix: "@", Items: []AutocompleteItem{{Value: "@a"}}},
	}
	editor.SetAutocompleteProvider(provider)

	editor.HandleInput("@")
	select {
	case <-provider.started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider was not called off-loop")
	}
	if editor.IsShowingAutocomplete() {
		t.Fatal("suggestions were applied before the owner loop drained the post")
	}

	close(provider.release)
	host.waitPost(t)
	host.drain()
	if !editor.IsShowingAutocomplete() {
		t.Fatal("suggestions were not applied on the owner loop")
	}
}

// TestEditorAutocompleteDebouncesTriggerTyping follows editor.ts
// getAutocompleteDebounceMs: a non-forced request for a trigger token waits for
// the debounce timer instead of calling the provider immediately.
func TestEditorAutocompleteDebouncesTriggerTyping(t *testing.T) {
	savedAfter, savedDelay := autocompleteAfter, autocompleteDebounceDelay
	defer func() { autocompleteAfter, autocompleteDebounceDelay = savedAfter, savedDelay }()
	autocompleteDebounceDelay = 20 * time.Millisecond
	var scheduled func()
	autocompleteAfter = func(d time.Duration, fn func()) autocompleteTimer {
		scheduled = fn
		return stubTimer{}
	}

	host := newLoopHost()
	editor := NewEditor(host, editorTestTheme(), EditorOptions{})
	provider := &scriptedProvider{
		started:     make(chan struct{}, 4),
		suggestions: &AutocompleteSuggestions{Prefix: "@", Items: []AutocompleteItem{{Value: "@a"}}},
	}
	editor.SetAutocompleteProvider(provider)

	editor.HandleInput("@")
	if provider.callCount() != 0 {
		t.Fatal("the provider ran before the debounce timer fired")
	}
	if scheduled == nil {
		t.Fatal("no debounce was scheduled for a trigger token")
	}

	scheduled()
	host.waitPost(t)
	host.drain()
	select {
	case <-provider.started:
	case <-time.After(5 * time.Second):
		t.Fatal("provider was not called after the debounce fired")
	}
	host.waitPost(t)
	host.drain()
	if !editor.IsShowingAutocomplete() {
		t.Fatal("suggestions were not applied after the debounced request")
	}
}

// TestEditorAutocompleteDebounceDecision pins the force/explicit-Tab bypass and
// the trigger-token gate of getAutocompleteDebounceMs.
func TestEditorAutocompleteDebounceDecision(t *testing.T) {
	host := newLoopHost()
	editor := NewEditor(host, editorTestTheme(), EditorOptions{})
	editor.SetText("@src")
	if got := editor.getAutocompleteDebounceDelayLocked(false, false); got != autocompleteDebounceDelay {
		t.Errorf("trigger token delay = %v, want %v", got, autocompleteDebounceDelay)
	}
	if got := editor.getAutocompleteDebounceDelayLocked(false, true); got != 0 {
		t.Errorf("explicit tab delay = %v, want 0", got)
	}
	if got := editor.getAutocompleteDebounceDelayLocked(true, true); got != 0 {
		t.Errorf("forced delay = %v, want 0", got)
	}
	editor.SetText("/model")
	if got := editor.getAutocompleteDebounceDelayLocked(false, false); got != 0 {
		t.Errorf("slash-command delay = %v, want 0", got)
	}
}

// TestEditorAutocompleteSerializesProviderRequests follows editor.ts
// startAutocompleteRequest, which awaits the previous provider task before
// starting a replacement request.
func TestEditorAutocompleteSerializesProviderRequests(t *testing.T) {
	saved := autocompleteDebounceDelay
	autocompleteDebounceDelay = 0
	defer func() { autocompleteDebounceDelay = saved }()

	host := newLoopHost()
	editor := NewEditor(host, editorTestTheme(), EditorOptions{})
	provider := &serializedAutocompleteProvider{
		firstStarted:  make(chan struct{}),
		secondStarted: make(chan struct{}, 1),
		releaseFirst:  make(chan struct{}),
	}
	editor.SetAutocompleteProvider(provider)
	editor.HandleInput("@")
	select {
	case <-provider.firstStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("first provider request did not start")
	}

	editor.HandleInput("m")
	select {
	case <-provider.secondStarted:
		t.Fatal("second provider request overlapped the unfinished first request")
	case <-time.After(30 * time.Millisecond):
	}

	close(provider.releaseFirst)
	waitForAutocompleteProvider(t, host, provider.secondStarted)
	waitForAutocompletePrefix(t, host, editor, "@m")
}

// waitForAutocompletePrefix drains posted callbacks until the editor shows the
// wanted autocomplete prefix. It asserts the observable state instead of a post
// count, so it cannot pass or hang on an interleaving of the owner loop.
func waitForAutocompletePrefix(t *testing.T, host *loopHost, editor *Editor, want string) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		host.drain()
		if editor.autocompletePrefix == want {
			return
		}
		select {
		case <-host.posted:
		case <-timer.C:
			t.Fatalf("autocomplete prefix = %q, want %q", editor.autocompletePrefix, want)
		}
	}
}

func waitForAutocompleteProvider(t *testing.T, host *loopHost, started <-chan struct{}) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-started:
			return
		case <-host.posted:
			host.drain()
		case <-timer.C:
			t.Fatal("provider request did not start")
		}
	}
}

type serializedAutocompleteProvider struct {
	mu            sync.Mutex
	calls         int
	firstStarted  chan struct{}
	secondStarted chan struct{}
	releaseFirst  chan struct{}
}

func (p *serializedAutocompleteProvider) TriggerCharacters() []string { return nil }

func (p *serializedAutocompleteProvider) GetSuggestions(context.Context, []string, int, int, bool) *AutocompleteSuggestions {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.mu.Unlock()
	switch call {
	case 1:
		close(p.firstStarted)
		<-p.releaseFirst
	case 2:
		p.secondStarted <- struct{}{}
	}
	return &AutocompleteSuggestions{Prefix: "@m", Items: []AutocompleteItem{{Value: "@main", Label: "main"}}}
}

func (p *serializedAutocompleteProvider) ApplyCompletion(lines []string, cursorLine int, cursorCol int, item AutocompleteItem, prefix string) CompletionResult {
	return CompletionResult{Lines: lines, CursorLine: cursorLine, CursorCol: cursorCol}
}

// TestEditorAutocompleteDropsStaleResults verifies a superseded result is
// discarded and its provider context is canceled.
func TestEditorAutocompleteDropsStaleResults(t *testing.T) {
	saved := autocompleteDebounceDelay
	autocompleteDebounceDelay = 0
	defer func() { autocompleteDebounceDelay = saved }()

	host := newLoopHost()
	editor := NewEditor(host, editorTestTheme(), EditorOptions{})
	releaseFirst := make(chan struct{})
	first := &scriptedProvider{
		started:     make(chan struct{}, 1),
		release:     releaseFirst,
		suggestions: &AutocompleteSuggestions{Prefix: "@a", Items: []AutocompleteItem{{Value: "@a"}}},
	}
	editor.SetAutocompleteProvider(first)
	editor.HandleInput("@")
	select {
	case <-first.started:
	case <-time.After(5 * time.Second):
		t.Fatal("first provider request did not start")
	}

	// A second request supersedes the first: cancel the in-flight one and start
	// another. The first provider is still blocked.
	second := &scriptedProvider{
		started:     make(chan struct{}, 1),
		release:     make(chan struct{}),
		suggestions: &AutocompleteSuggestions{Prefix: "@ab", Items: []AutocompleteItem{{Value: "@abc"}}},
	}
	var releaseSecond sync.Once
	defer releaseSecond.Do(func() { close(second.release) })
	editor.SetAutocompleteProvider(second)
	editor.HandleInput("b")
	if ctx := first.firstContext(); ctx == nil || ctx.Err() == nil {
		t.Fatal("the superseded request's context was not canceled")
	}

	// Upstream waits for the previous provider task to settle before invoking
	// the replacement request, even when the old provider ignores cancellation.
	// Drain the stale completion's post while the replacement provider is still
	// blocked, so a stale result applied before the replacement would show up.
	close(releaseFirst)
	host.waitPost(t)
	host.drain()
	if editor.IsShowingAutocomplete() {
		t.Fatalf("superseded result was applied: prefix %q", editor.autocompletePrefix)
	}
	waitForAutocompleteProvider(t, host, second.started)
	releaseSecond.Do(func() { close(second.release) })
	// Wait for the applied result rather than for one more post: the stale
	// request's post and the replacement's can both be drained by the wait
	// above, so counting posts races with the owner loop.
	waitForAutocompletePrefix(t, host, editor, "@ab")
}

// applyingProvider applies a completion by replacing the token before the cursor,
// so a test can see whether Enter completed or submitted.
type applyingProvider struct {
	suggestions *AutocompleteSuggestions
}

func (p *applyingProvider) TriggerCharacters() []string { return nil }

func (p *applyingProvider) GetSuggestions(context.Context, []string, int, int, bool) *AutocompleteSuggestions {
	return p.suggestions
}

func (p *applyingProvider) ApplyCompletion(lines []string, cursorLine int, cursorCol int,
	item AutocompleteItem, prefix string) CompletionResult {
	line := lines[cursorLine]
	start := max(0, cursorCol-len(prefix))
	replaced := line[:start] + item.Value + line[cursorCol:]
	out := append([]string{}, lines...)
	out[cursorLine] = replaced
	return CompletionResult{Lines: out, CursorLine: cursorLine, CursorCol: start + len(item.Value)}
}

// Enter submits only from a slash-command-name menu. A path menu can also have a
// "/" prefix ("look at /tm"), so the prefix alone does not identify it: pressing
// Enter there completes the path instead of submitting the line
// (editor.ts Tab-menu submit guard, v1.6.0, #12312).
func TestEditorEnterCompletesAPathMenuInsteadOfSubmitting(t *testing.T) {
	open := func(prefix string, items []AutocompleteItem, text string) (*Editor, *string) {
		host := newLoopHost()
		editor := NewEditor(host, editorTestTheme(), EditorOptions{})
		submitted := new(string)
		editor.OnSubmit = func(value string) { *submitted = value }
		editor.SetAutocompleteProvider(&applyingProvider{suggestions: &AutocompleteSuggestions{Prefix: prefix, Items: items}})
		editor.SetText(text)
		editor.HandleInput("\t")
		host.waitPost(t)
		host.drain()
		if !editor.IsShowingAutocomplete() {
			t.Fatal("the menu did not open")
		}
		return editor, submitted
	}

	pathItems := []AutocompleteItem{
		{Value: "/tmp/file.txt", Label: "/tmp/file.txt"},
		{Value: "/tmp/file2.txt", Label: "/tmp/file2.txt"},
	}
	editor, submitted := open("/tm", pathItems, "look at /tm")
	editor.HandleInput("\r")
	if *submitted != "" {
		t.Fatalf("Enter submitted the line instead of completing the path: %q", *submitted)
	}
	if text := editor.GetText(); !strings.Contains(text, "/tmp/file.txt") {
		t.Fatalf("text = %q, want the completion applied", text)
	}

	// A slash-command name menu still submits on Enter.
	commandItems := []AutocompleteItem{{Value: "/model", Label: "/model"}, {Value: "/models", Label: "/models"}}
	commandEditor, commandSubmitted := open("/mo", commandItems, "/mo")
	commandEditor.HandleInput("\r")
	if *commandSubmitted == "" {
		t.Fatal("a slash command menu did not submit on Enter")
	}

	// Enter submits only when the menu prefix itself starts with "/" as well:
	// editor.ts confirmAutocomplete checks both autocompletePrefix and context.
	nonSlashEditor, nonSlashSubmitted := open("x", []AutocompleteItem{{Value: "bar", Label: "bar"}}, "/foo")
	nonSlashEditor.HandleInput("\r")
	if *nonSlashSubmitted != "" {
		t.Fatalf("a non-slash prefix in slash context submitted on Enter: %q", *nonSlashSubmitted)
	}
	if text := nonSlashEditor.GetText(); text != "/fobar" {
		t.Fatalf("text = %q, want completion applied without submit", text)
	}
}
