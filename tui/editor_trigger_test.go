package tui

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// astralTriggerProvider offers an astral character as a trigger.
type astralTriggerProvider struct{}

func (p *astralTriggerProvider) TriggerCharacters() []string { return []string{"\U0001F600"} }

func (p *astralTriggerProvider) GetSuggestions(context.Context, []string, int, int, bool) *AutocompleteSuggestions {
	return nil
}

func (p *astralTriggerProvider) ApplyCompletion([]string, int, int, AutocompleteItem, string) CompletionResult {
	return CompletionResult{}
}

// Upstream accepts a trigger character only when String.length === 1, so an
// astral character (two UTF-16 code units) is rejected.
func TestEditorRejectsAstralAutocompleteTrigger(t *testing.T) {
	editor := NewEditor(&editorHost{rows: 10}, editorTestTheme(), EditorOptions{})
	editor.SetAutocompleteProvider(&astralTriggerProvider{})
	if want := []string{"@", "#"}; !slices.Equal(editor.autocompleteTriggers, want) {
		t.Fatalf("autocomplete triggers = %q, want %q", editor.autocompleteTriggers, want)
	}
}

// pi v1.5.2 (b4afdddf) editor.ts:1253 tests the character with an unanchored
// regex, `/[a-zA-Z0-9.\-_]/.test(char) || cjkBreakRegex.test(char)`, so a word
// character anywhere in the string counts. The port looped over the runes but
// returned on the first one, so only a leading word character or a CJK break
// anywhere was recognised.
func TestAutocompleteWordCharChecksEveryRune(t *testing.T) {
	cases := map[string]bool{
		"a":  true,
		"1":  true,
		".":  true,
		"-":  true,
		"_":  true,
		"漢":  true, // CJK break
		"!":  false,
		"":   false,
		"!a": true, // a word character later in the string
		" a": true,
	}
	for input, want := range cases {
		if got := isAutocompleteWordChar(input); got != want {
			t.Errorf("isAutocompleteWordChar(%q) = %v, want %v", input, got, want)
		}
	}
}

// triggerCompletionProvider serves scripted @ completion responses and applies
// them through the combined provider, recording the text before the cursor.
type triggerCompletionProvider struct {
	requests     *[]string
	checked      *[]string
	suggestions  func(text string) *AutocompleteSuggestions
	shouldAccept func(text string) bool
}

func (p *triggerCompletionProvider) TriggerCharacters() []string { return nil }

func (p *triggerCompletionProvider) GetSuggestions(_ context.Context, lines []string, cursorLine, cursorCol int, _ bool) *AutocompleteSuggestions {
	text := ""
	if cursorLine >= 0 && cursorLine < len(lines) {
		line := lines[cursorLine]
		text = line[:min(cursorCol, len(line))]
	}
	if p.requests != nil {
		*p.requests = append(*p.requests, text)
	}
	if p.suggestions == nil {
		return nil
	}
	return p.suggestions(text)
}

func (p *triggerCompletionProvider) ApplyCompletion(lines []string, cursorLine, cursorCol int, item AutocompleteItem, prefix string) CompletionResult {
	return NewCombinedAutocompleteProvider(nil, "", "").ApplyCompletion(lines, cursorLine, cursorCol, item, prefix)
}

// pi v1.11.0 (7d0211f53) packages/tui/src/components/editor.ts: the editor
// removes an item's trigger and continues completion inside the accepted
// directory by showing the trigger to the provider until the token changes.
func TestEditorRemovesCompletionTriggerAndContinuesInsideDirectory(t *testing.T) {
	saved := autocompleteDebounceDelay
	autocompleteDebounceDelay = 0
	defer func() { autocompleteDebounceDelay = saved }()

	for _, tc := range []struct{ initial, directory, file string }{
		{"@sr", "src/", "main.ts"},
		{"@ty", "@types/", "global.d.ts"},
	} {
		var requests []string
		provider := &triggerCompletionProvider{requests: &requests}
		provider.suggestions = func(text string) *AutocompleteSuggestions {
			index := strings.Index(text, "@")
			if index < 0 {
				return nil
			}
			prefix := text[index:]
			switch prefix {
			case tc.initial:
				return &AutocompleteSuggestions{Prefix: prefix, Items: []AutocompleteItem{{Value: "@" + tc.directory, Label: tc.directory, Trigger: "@"}}}
			case "@" + tc.directory + tc.file[:1]:
				return &AutocompleteSuggestions{Prefix: prefix, Items: []AutocompleteItem{{Value: "@" + tc.directory + tc.file, Label: tc.file, Trigger: "@"}}}
			}
			return nil
		}
		editor := NewEditor(&editorHost{rows: 10}, editorTestTheme(), EditorOptions{})
		editor.SetAutocompleteProvider(provider)
		editor.SetText("see " + tc.initial)
		editor.HandleInput("\t")
		if got := editor.GetText(); got != "see "+tc.directory {
			t.Fatalf("%s: text after Tab = %q", tc.initial, got)
		}
		editor.HandleInput(tc.file[:1])
		if got := requests[len(requests)-1]; got != "see @"+tc.directory+tc.file[:1] {
			t.Fatalf("%s: provider saw %q, want trigger restored", tc.initial, got)
		}
		if !editor.IsShowingAutocomplete() {
			t.Fatalf("%s: list did not open inside accepted directory", tc.initial)
		}
		editor.HandleInput("\r")
		if got := editor.GetText(); got != "see "+tc.directory+tc.file+" " {
			t.Fatalf("%s: text after Enter = %q", tc.initial, got)
		}
		// Backspace back into the accepted file continues completion as before.
		editor.HandleInput("\x7f")
		if got := requests[len(requests)-1]; got != "see @"+tc.directory+tc.file {
			t.Fatalf("%s: provider after backspace saw %q", tc.initial, got)
		}
	}
}

// pi v1.11.0 (7d0211f53) editor.ts insertCompletion: a trigger put back for
// the provider and not replaced by it must still be removed from the text.
func TestEditorRemovesPutBackTriggerWhenProviderReplacesPartOfToken(t *testing.T) {
	saved := autocompleteDebounceDelay
	autocompleteDebounceDelay = 0
	defer func() { autocompleteDebounceDelay = saved }()

	provider := &triggerCompletionProvider{}
	provider.suggestions = func(text string) *AutocompleteSuggestions {
		switch {
		case text == "see @sr":
			return &AutocompleteSuggestions{Prefix: "@sr", Items: []AutocompleteItem{{Value: "@src/", Label: "src/", Trigger: "@"}}}
		case strings.HasSuffix(text, "=ma"):
			return &AutocompleteSuggestions{Prefix: "ma", Items: []AutocompleteItem{{Value: "main.ts", Label: "main.ts"}}}
		}
		return nil
	}
	editor := NewEditor(&editorHost{rows: 10}, editorTestTheme(), EditorOptions{})
	editor.SetAutocompleteProvider(provider)
	editor.SetText("see @sr")
	editor.HandleInput("\t")
	if got := editor.GetText(); got != "see src/" {
		t.Fatalf("text = %q", got)
	}
	for _, char := range []string{"=", "m", "a"} {
		editor.HandleInput(char)
	}
	if !editor.IsShowingAutocomplete() {
		t.Fatal("completion inside the accepted directory did not open")
	}
	editor.HandleInput("\r")
	if got := editor.GetText(); got != "see src/=main.ts" {
		t.Fatalf("text = %q, want the provider's @ removed", got)
	}
}

// pi v1.11.0 (7d0211f53) editor.ts completionView/currentAutocompletePrefix:
// every completion decision reads the text with the trigger restored, and a
// stale list applies to the token as it is now or closes without submitting.
func TestEditorCompletionDecisionsUseCompletionView(t *testing.T) {
	saved := autocompleteDebounceDelay
	autocompleteDebounceDelay = 0
	defer func() { autocompleteDebounceDelay = saved }()

	var requests []struct {
		text  string
		force bool
	}
	var checked []string
	provider := &triggerCompletionProvider{}
	provider.suggestions = func(text string) *AutocompleteSuggestions {
		if text == "@pack" {
			return &AutocompleteSuggestions{Prefix: text, Items: []AutocompleteItem{{Value: "@packages/", Label: "packages/", Trigger: "@"}}}
		}
		if text == "@/tm" {
			return &AutocompleteSuggestions{Prefix: text, Items: []AutocompleteItem{{Value: "@/tmp/", Label: "tmp/", Trigger: "@"}}}
		}
		return nil
	}
	// Recording provider with force and shouldTriggerFileCompletion checks.
	editor := NewEditor(&editorHost{rows: 10}, editorTestTheme(), EditorOptions{})
	recording := &decisionProvider{inner: provider, requests: &requests, checked: &checked}
	editor.SetAutocompleteProvider(recording)
	editor.SetText("@pack")
	editor.HandleInput("\t")
	if got := editor.GetText(); got != "packages/" {
		t.Fatalf("packages text = %q", got)
	}
	editor.HandleInput("@")
	if len(requests) == 0 || requests[len(requests)-1].text != "@packages/@" || requests[len(requests)-1].force {
		t.Fatalf("request inside accepted dir = %#v", requests)
	}
	editor.SetText("@/tm")
	editor.HandleInput("\t")
	if got := editor.GetText(); got != "/tmp/" {
		t.Fatalf("tmp text = %q", got)
	}
	editor.HandleInput("\t")
	if len(checked) == 0 || checked[len(checked)-1] != "@/tmp/" {
		t.Fatalf("shouldTrigger saw %q", checked)
	}
	if len(requests) == 0 || requests[len(requests)-1].text != "@/tmp/" || !requests[len(requests)-1].force {
		t.Fatalf("tab request = %#v", requests)
	}
}

type decisionProvider struct {
	inner    AutocompleteProvider
	requests *[]struct {
		text  string
		force bool
	}
	checked *[]string
}

func (p *decisionProvider) TriggerCharacters() []string { return nil }

func (p *decisionProvider) GetSuggestions(ctx context.Context, lines []string, cursorLine, cursorCol int, force bool) *AutocompleteSuggestions {
	text := ""
	if cursorLine >= 0 && cursorLine < len(lines) {
		line := lines[cursorLine]
		text = line[:min(cursorCol, len(line))]
	}
	*p.requests = append(*p.requests, struct {
		text  string
		force bool
	}{text, force})
	return p.inner.GetSuggestions(ctx, lines, cursorLine, cursorCol, force)
}

func (p *decisionProvider) ApplyCompletion(lines []string, cursorLine, cursorCol int, item AutocompleteItem, prefix string) CompletionResult {
	return p.inner.ApplyCompletion(lines, cursorLine, cursorCol, item, prefix)
}

func (p *decisionProvider) ShouldTriggerFileCompletion(lines []string, cursorLine, cursorCol int) bool {
	text := ""
	if cursorLine >= 0 && cursorLine < len(lines) {
		line := lines[cursorLine]
		text = line[:min(cursorCol, len(line))]
	}
	*p.checked = append(*p.checked, text)
	return strings.HasPrefix(text, "@")
}

// pi v1.11.0 (7d0211f53, 9a8fec8ad) editor.ts: a removed trigger is forgotten
// once the text before its token changes, and on submit, replaced text,
// history, undo and a new provider, so matching text never revives it.
func TestEditorForgetsRemovedCompletionTrigger(t *testing.T) {
	saved := autocompleteDebounceDelay
	autocompleteDebounceDelay = 0
	defer func() { autocompleteDebounceDelay = saved }()

	providerFor := func(requests *[]string) *triggerCompletionProvider {
		return &triggerCompletionProvider{
			requests: requests,
			suggestions: func(text string) *AutocompleteSuggestions {
				if text == "@sr" {
					return &AutocompleteSuggestions{Prefix: "@sr", Items: []AutocompleteItem{{Value: "@src/", Label: "src/", Trigger: "@"}}}
				}
				return nil
			},
		}
	}
	accept := func(editor *Editor) {
		t.Helper()
		editor.SetText("@sr")
		editor.HandleInput("\t")
		if got := editor.GetText(); got != "src/" {
			t.Fatalf("accepted text = %q", got)
		}
	}
	typeX := func(editor *Editor, requests *[]string) {
		t.Helper()
		before := len(*requests)
		editor.HandleInput("x")
		if len(*requests) != before {
			t.Fatalf("provider was asked %q after the trigger was forgotten", (*requests)[before:])
		}
	}
	leaves := map[string]func(*Editor){
		"submit": func(editor *Editor) {
			editor.HandleInput("\r")
			for _, char := range []string{"s", "r", "c", "/"} {
				editor.HandleInput(char)
			}
		},
		"setText": func(editor *Editor) { editor.SetText("src/") },
		"history": func(editor *Editor) {
			editor.AddToHistory("src/")
			editor.HandleInput("\x1b[A")
		},
		"new provider": func(editor *Editor) {
			var dropped []string
			editor.SetAutocompleteProvider(providerFor(&dropped))
		},
	}
	for name, leave := range leaves {
		t.Run(name, func(t *testing.T) {
			var requests []string
			editor := NewEditor(&editorHost{rows: 10}, editorTestTheme(), EditorOptions{})
			editor.SetAutocompleteProvider(providerFor(&requests))
			accept(editor)
			leave(editor)
			typeX(editor, &requests)
		})
	}

	var requests []string
	editor := NewEditor(&editorHost{rows: 10}, editorTestTheme(), EditorOptions{})
	editor.SetAutocompleteProvider(providerFor(&requests))
	accept(editor)
	editor.HandleInput("a")
	if len(requests) != 2 || requests[1] != "@src/a" {
		t.Fatalf("completion inside accepted dir requests = %q", requests)
	}
	editor.HandleInput("\x1f")
	if got := editor.GetText(); got != "src/" {
		t.Fatalf("undo text = %q", got)
	}
	before := len(requests)
	editor.HandleInput("x")
	if len(requests) != before {
		t.Fatalf("undo revived the trigger: requests = %q", requests)
	}
}

// pi v1.11.0 (7d0211f53) editor.ts currentAutocompletePrefix: a key typed
// before the refreshed list arrives applies the item to the token as it is
// now; a cursor that left the token closes the list without submitting.
func TestEditorStaleAutocompleteListAppliesToCurrentToken(t *testing.T) {
	saved := autocompleteDebounceDelay
	autocompleteDebounceDelay = 0
	defer func() { autocompleteDebounceDelay = saved }()

	host := newLoopHost()
	editor := NewEditor(host, editorTestTheme(), EditorOptions{})
	secondStarted := make(chan struct{}, 1)
	releaseSecond := make(chan struct{})
	var calls atomic.Int32
	provider := &blockingStaleProvider{
		onCall: func(call int, text string, started chan<- struct{}, release <-chan struct{}) *AutocompleteSuggestions {
			switch {
			case text == "see @sr":
				return &AutocompleteSuggestions{Prefix: "@sr", Items: []AutocompleteItem{{Value: "@src/", Label: "src/", Trigger: "@"}}}
			case text == "see @src/m":
				return &AutocompleteSuggestions{Prefix: "@src/m", Items: []AutocompleteItem{{Value: "@src/main.ts", Label: "main.ts", Trigger: "@"}}}
			case call >= 3:
				started <- struct{}{}
				<-release
				return nil
			}
			return nil
		},
		secondStarted: secondStarted,
		release:       releaseSecond,
		calls:         &calls,
	}
	editor.SetAutocompleteProvider(provider)
	editor.SetText("see @sr")
	editor.HandleInput("\t")
	host.waitPost(t)
	host.drain()
	if got := editor.GetText(); got != "see src/" {
		t.Fatalf("accepted text = %q", got)
	}
	editor.HandleInput("m")
	host.waitPost(t) // start the request after the previous one finished
	host.drain()
	host.waitPost(t)
	host.drain()
	if !editor.IsShowingAutocomplete() {
		t.Fatal("list did not open for the accepted directory")
	}
	editor.HandleInput("a")
	host.waitPost(t)
	host.drain()
	select {
	case <-secondStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("refreshed request did not start")
	}
	editor.HandleInput("\r")
	if got := editor.GetText(); got != "see src/main.ts " {
		t.Fatalf("stale list text = %q, want the current token replaced", got)
	}
	close(releaseSecond)
	host.waitPost(t)
	host.drain()
	if editor.IsShowingAutocomplete() {
		t.Fatal("list stayed open after applying")
	}

	// Cursor left the token: Enter closes the stale list without submitting.
	editor = NewEditor(host, editorTestTheme(), EditorOptions{})
	submitted := false
	editor.OnSubmit = func(string) { submitted = true }
	secondStarted = make(chan struct{}, 1)
	releaseSecond = make(chan struct{})
	calls.Store(0)
	provider2 := &blockingStaleProvider{
		onCall: func(call int, text string, started chan<- struct{}, release <-chan struct{}) *AutocompleteSuggestions {
			switch {
			case text == "see @sr":
				return &AutocompleteSuggestions{Prefix: "@sr", Items: []AutocompleteItem{{Value: "@src/", Label: "src/", Trigger: "@"}}}
			case text == "see @src/m":
				return &AutocompleteSuggestions{Prefix: "@src/m", Items: []AutocompleteItem{{Value: "@src/main.ts", Label: "main.ts", Trigger: "@"}}}
			case call >= 3:
				started <- struct{}{}
				<-release
				return nil
			}
			return nil
		},
		secondStarted: secondStarted,
		release:       releaseSecond,
		calls:         &calls,
	}
	editor.SetAutocompleteProvider(provider2)
	editor.SetText("see @sr")
	editor.HandleInput("\t")
	host.waitPost(t)
	host.drain()
	editor.HandleInput("m")
	host.waitPost(t)
	host.drain()
	host.waitPost(t)
	host.drain()
	if !editor.IsShowingAutocomplete() {
		t.Fatal("second list did not open")
	}
	editor.HandleInput("\x01")
	editor.HandleInput("\r")
	if got := editor.GetText(); got != "see src/m" {
		t.Fatalf("stale cursor-left text = %q", got)
	}
	if submitted {
		t.Fatal("Enter submitted a stale list")
	}
	if editor.IsShowingAutocomplete() {
		t.Fatal("stale list stayed open")
	}
	close(releaseSecond)
}

type blockingStaleProvider struct {
	onCall        func(call int, text string, started chan<- struct{}, release <-chan struct{}) *AutocompleteSuggestions
	secondStarted chan struct{}
	release       chan struct{}
	calls         *atomic.Int32
}

func (p *blockingStaleProvider) TriggerCharacters() []string { return nil }

func (p *blockingStaleProvider) GetSuggestions(_ context.Context, lines []string, cursorLine, cursorCol int, _ bool) *AutocompleteSuggestions {
	text := ""
	if cursorLine >= 0 && cursorLine < len(lines) {
		line := lines[cursorLine]
		text = line[:min(cursorCol, len(line))]
	}
	call := int(p.calls.Add(1))
	return p.onCall(call, text, p.secondStarted, p.release)
}

func (p *blockingStaleProvider) ApplyCompletion(lines []string, cursorLine, cursorCol int, item AutocompleteItem, prefix string) CompletionResult {
	return NewCombinedAutocompleteProvider(nil, "", "").ApplyCompletion(lines, cursorLine, cursorCol, item, prefix)
}
