package interactive

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/tui"
)

// Port of the helper layer of src/modes/interactive/interactive-mode.ts (the
// pure functions and small components above the InteractiveMode class).

// Expandable is implemented by components with an expanded/collapsed state.
type Expandable interface {
	SetExpanded(expanded bool)
}

// WorkingStatusEditor is the editor surface used for the embedded status.
type WorkingStatusEditor interface {
	tui.Component
	EmbedWorkingStatusValue() bool
	SetWorkingStatusIndicator(indicator *StatusIndicator)
	// WorkingBorderColor returns the editor's border color, if any.
	WorkingBorderColor() func(string) string
}

// IsWorkingStatusEditor reports whether a component is a working-status editor.
func IsWorkingStatusEditor(component tui.Component) (WorkingStatusEditor, bool) {
	editor, ok := component.(WorkingStatusEditor)
	if !ok {
		return nil, false
	}
	return editor, editor.EmbedWorkingStatusValue()
}

// IsExpandable reports whether a component supports expansion.
func IsExpandable(value any) (Expandable, bool) {
	expandable, ok := value.(Expandable)
	return expandable, ok
}

// ExpandableText is a Text whose content depends on the expanded state. It
// rebuilds from its builders after every invalidation, so a theme change
// recolors it (upstream's ThemedText for the startup header).
type ExpandableText struct {
	*tui.Text

	getCollapsedText func() string
	getExpandedText  func() string
	expanded         bool
	stale            bool
}

// NewExpandableText creates the component.
func NewExpandableText(getCollapsedText func() string, getExpandedText func() string, expanded bool, paddingX int, paddingY int) *ExpandableText {
	component := &ExpandableText{
		Text:             tui.NewText("", paddingX, paddingY, nil),
		getCollapsedText: getCollapsedText,
		getExpandedText:  getExpandedText,
		expanded:         expanded,
		stale:            true,
	}
	component.refresh()
	return component
}

// SetExpanded switches the text.
func (e *ExpandableText) SetExpanded(expanded bool) {
	e.expanded = expanded
	e.refresh()
}

// Invalidate marks the text for a rebuild on the next render.
func (e *ExpandableText) Invalidate() {
	e.Text.Invalidate()
	e.stale = true
}

// Render rebuilds the text when a theme change invalidated it.
func (e *ExpandableText) Render(width int) []string {
	if e.stale {
		e.refresh()
	}
	return e.Text.Render(width)
}

func (e *ExpandableText) refresh() {
	e.stale = false
	if e.expanded {
		e.Text.SetText(e.getExpandedText())
		return
	}
	e.Text.SetText(e.getCollapsedText())
}

// CompactionQueuedMessage is a queued compaction/steering message.
type CompactionQueuedMessage struct {
	Text string
	Mode string // "steer" | "followUp"
}

// CompactionCostNotice is a compaction/branch-summary cost notice.
type CompactionCostNotice struct {
	Type  string // "compaction_cost"
	Kind  string // "compaction" | "branch_summary"
	Usage ai.Usage
	// Duration is how long a live compaction took, shown before the billed
	// tokens (D406). Replayed notices leave it zero: only the summary usage is
	// persisted, not the run's wall time.
	Duration time.Duration
}

// AnthropicSubscriptionAuthWarning is shown for Anthropic subscription keys.
const AnthropicSubscriptionAuthWarning = "Anthropic subscription auth is active. Third-party harness usage draws from extra usage and is billed per token, not your Claude plan limits. Manage extra usage at https://claude.ai/settings/usage. Disable this warning in /settings."

// IsAnthropicSubscriptionAuthKey reports whether an API key is a Claude
// subscription OAuth token.
func IsAnthropicSubscriptionAuthKey(apiKey string) bool {
	return strings.HasPrefix(apiKey, "sk-ant-oat")
}

// IsUnknownModel reports whether a model is the unknown placeholder.
func IsUnknownModel(model *ai.Model) bool {
	return model != nil && model.Provider == "unknown" && model.ID == "unknown" && model.API == "unknown"
}

// QuoteIfNeeded shells-quotes a value when it contains unsafe characters.
func QuoteIfNeeded(value string) string {
	if len(value) > 0 && !strings.ContainsFunc(value, func(r rune) bool {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return false
		}
		return !strings.ContainsRune("_-./~:@", r)
	}) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// FormatResumeCommand builds the resume command for the running executable
// (upstream's `pi --session …` with its APP_NAME constant; the port threads
// the executable name), or "" when the session cannot be resumed from the
// shell.
func FormatResumeCommand(manager *coding.SessionManager, appName string, stdoutIsTTY bool) string {
	if !stdoutIsTTY {
		return ""
	}
	args := resumeArgs(manager, appName)
	if args == nil {
		return ""
	}
	for i, arg := range args {
		args[i] = QuoteIfNeeded(arg)
	}
	return strings.Join(args, " ")
}

// resumeArgs is upstream's getResumeArgs (interactive-mode.ts:367): the
// arguments that open the session in a new process, or nil while the session
// has no file to open. Values are unquoted; FormatResumeCommand quotes them
// for the shell and the OSC 7577 report carries them raw.
func resumeArgs(manager *coding.SessionManager, appName string) []string {
	if !manager.IsPersisted() {
		return nil
	}
	sessionFile := manager.GetSessionFile()
	if sessionFile == "" {
		return nil
	}
	if _, err := os.Stat(sessionFile); err != nil {
		return nil
	}
	if appName == "" {
		appName = coding.AppName
	}
	args := []string{appName}
	// Without --agent-dir the resumed session would read another profile's
	// settings and credentials (pi v1.7.0 resume command).
	if !coding.UsesDefaultAgentDir() {
		// getResumeArgs wraps the agent dir in resolvePath, so a relative
		// PI_CODING_AGENT_DIR prints as an absolute path (D688).
		args = append(args, "--agent-dir", resolvedAgentDir())
	}
	if !manager.UsesDefaultSessionDir() {
		args = append(args, "--session-dir", manager.GetSessionDir())
	}
	// An ID only finds files in the session directory; a file opened from
	// elsewhere is resumed by its path (pi v1.8.0 interactive-mode.ts:381-383).
	// Printing the bare ID made the hint open nothing for a session file the
	// lookup could not reach (D785).
	target := manager.GetSessionID()
	if file := manager.GetSessionFile(); file != "" && !coding.PathsEqual(filepath.Dir(file), manager.GetSessionDir()) {
		target = file
	}
	args = append(args, "--session", target)
	return args
}

// GetProgramResumeCommand is upstream's getProgramResumeCommand
// (interactive-mode.ts:399): the command a terminal runs to bring this
// session back (OSC 7577): the printed resume args plus the restriction
// flags pier was started with, run in the session's directory. It reports
// false when there is no session file to open, or when flags were typed in
// another directory than the session's: a relative path in them would point
// elsewhere, and a session without its restrictions must not come back.
// processCwd is the directory pier was started in.
func GetProgramResumeCommand(manager *coding.SessionManager, appName string, resumeFlags []string, processCwd string) (tui.ProgramResumeCommand, bool) {
	args := resumeArgs(manager, appName)
	if args == nil {
		return tui.ProgramResumeCommand{}, false
	}
	cwd := manager.GetCwd()
	if len(resumeFlags) > 0 && !coding.PathsEqual(cwd, processCwd) {
		return tui.ProgramResumeCommand{}, false
	}
	argv := append(append([]string{}, args...), resumeFlags...)
	return tui.ProgramResumeCommand{Argv: argv, Cwd: &cwd}, true
}

// resolvedAgentDir is the agent directory as an absolute path, matching
// paths.resolvePath (interactive-mode.ts:357-373). An error leaves the value
// unchanged, which is what resolvePath does when the cwd is unknown.
func resolvedAgentDir() string {
	dir := coding.GetAgentDir()
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	return absolute
}

// HasDefaultModelProvider reports whether a provider has a default model.
func HasDefaultModelProvider(providerID string) bool {
	_, ok := coding.DefaultModelPerProvider[providerID]
	return ok
}

// LlamaCppPostLoginGuidance formats the post-login guidance for llama.cpp.
func LlamaCppPostLoginGuidance(actionLabel string, loadedModelCount int) string {
	if loadedModelCount == 0 {
		return actionLabel + ". No llama.cpp models are loaded. Use /llama to load a model, then /model to select it."
	}
	return actionLabel + ". Use /model to select a loaded llama.cpp model, or /llama to manage models."
}

// LoginProviderCompletionOption is a deduplicated provider completion entry.
type LoginProviderCompletionOption struct {
	ID        string
	Name      string
	AuthTypes []string
	// Subscription is the first option's flag; it decides the oauth label
	// ("account" when false).
	Subscription *bool
}

// AuthTypeOrder is the ordering of the auth-type labels.
var AuthTypeOrder = map[string]int{"oauth": 0, "api_key": 1}

// CreateFuzzyAutocompleteItems filters items and maps them to autocomplete
// entries, returning nil when nothing matches. The optional getPenalty is
// tui.FuzzyFilter's score penalty (pi v1.10.0 1de78bdf0).
func CreateFuzzyAutocompleteItems[T any](items []T, prefix string, getSearchText func(T) string, toAutocompleteItem func(T) tui.AutocompleteItem, getPenalty ...func(T) float64) []tui.AutocompleteItem {
	filtered := tui.FuzzyFilter(items, prefix, getSearchText, getPenalty...)
	if len(filtered) == 0 {
		return nil
	}
	result := make([]tui.AutocompleteItem, 0, len(filtered))
	for _, item := range filtered {
		result = append(result, toAutocompleteItem(item))
	}
	return result
}

// GetLoginProviderCompletionOptions deduplicates the provider options and
// merges their auth types.
func GetLoginProviderCompletionOptions(providerOptions []AuthSelectorProvider) []LoginProviderCompletionOption {
	byID := map[string]*LoginProviderCompletionOption{}
	var order []string
	for _, provider := range providerOptions {
		existing, ok := byID[provider.ID]
		if ok {
			if !slices.Contains(existing.AuthTypes, provider.AuthType) {
				existing.AuthTypes = append(existing.AuthTypes, provider.AuthType)
				sort.SliceStable(existing.AuthTypes, func(i int, j int) bool {
					return AuthTypeOrder[existing.AuthTypes[i]] < AuthTypeOrder[existing.AuthTypes[j]]
				})
			}
			continue
		}
		byID[provider.ID] = &LoginProviderCompletionOption{
			ID: provider.ID, Name: provider.Name, AuthTypes: []string{provider.AuthType},
			Subscription: provider.Subscription,
		}
		order = append(order, provider.ID)
	}
	result := make([]LoginProviderCompletionOption, 0, len(order))
	for _, id := range order {
		result = append(result, *byID[id])
	}
	// upstream sorts the deduplicated entries with compareProviders: preferred
	// partners first, then by name.
	sort.SliceStable(result, func(i int, j int) bool {
		return coding.ComparePreferredProviders(result[i].ID, result[i].Name, result[j].ID, result[j].Name) < 0
	})
	return result
}

// GetLoginProviderSearchText builds the fuzzy search text for a provider.
func GetLoginProviderSearchText(provider LoginProviderCompletionOption) string {
	parts := make([]string, 0, len(provider.AuthTypes))
	for _, authType := range provider.AuthTypes {
		parts = append(parts, authType+" "+formatAuthSelectorProviderType(authType, provider.Subscription))
	}
	return provider.ID + " " + provider.Name + " " + strings.Join(parts, " ")
}

// FormatLoginProviderCompletionDescription formats the completion description.
func FormatLoginProviderCompletionDescription(provider LoginProviderCompletionOption) string {
	authTypes := make([]string, 0, len(provider.AuthTypes))
	for _, authType := range provider.AuthTypes {
		authTypes = append(authTypes, formatAuthSelectorProviderType(authType, provider.Subscription))
	}
	joined := strings.Join(authTypes, "/")
	if provider.Name == provider.ID {
		return joined
	}
	return provider.Name + " · " + joined
}
