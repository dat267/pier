package interactive

import (
	"context"
	"maps"
	"os/exec"
	"strings"
	"sync"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/coding"
	"github.com/dat267/pier/internal/goal"
	"github.com/dat267/pier/tui"
)

// Port of the remaining in-scope helpers of
// src/modes/interactive/interactive-mode.ts (renderProjectTrustWarningIfNeeded,
// promptForMissingSessionCwd, handleFatalRuntimeError, recordCrash,
// crashReportInstructions, suggestBugReport,
// maybeSaveImplicitProjectTrustAfterReload, createBaseAutocompleteProvider,
// setupAutocompleteProvider).
//
// Divergences: the process-level effects and the resource-loader/extension
// collaborators are injected seams (D90, D41).

// TrustCrashWiring carries the trust/crash helpers.
type TrustCrashWiring struct {
	Chat        *tui.Container
	UI          tui.TUI
	Settings    *coding.SettingsManager
	SessionInfo *coding.SessionManager
	AppName     string
	Display     *DisplayOptions
	AgentDir    string

	// SessionFile is the current session file ("" = in-memory).
	SessionFile func() string
	// ShowError reports an error.
	ShowError func(message string)
	// ShowWarning reports a warning. The reference separates the two: a failed
	// implicit-trust save after /reload is a warning, because the reload itself
	// succeeded (D672).
	ShowWarning func(message string)
	// RequestRender requests a render.
	RequestRender func()
	// StopThemeWatcher stops the theme file watcher.
	StopThemeWatcher func()
	// Stop stops the mode (the fullscreen exit output).
	Stop func(fullscreenExitOutput string)
	// Exit terminates the process.
	Exit func(code int)
	// ShowExtensionConfirm asks a yes/no question; the answer arrives through the
	// callback on the UI loop.
	ShowExtensionConfirm func(ctx context.Context, title string, message string, onAnswer func(confirmed bool))

	// bugReportHintShown dedupes the /bug hint.
}

// RenderProjectTrustWarningIfNeeded warns when the project is untrusted.
func (w *TrustCrashWiring) RenderProjectTrustWarningIfNeeded() {
	if w.Settings == nil || w.SessionInfo == nil {
		return
	}
	if w.Settings.IsProjectTrusted() || !coding.HasTrustRequiringProjectResources(w.SessionInfo.GetCwd()) {
		return
	}
	if w.Chat == nil {
		return
	}
	if len(w.Chat.Children) > 0 {
		w.Chat.AddChild(tui.NewSpacer(1))
	}
	// Upstream's wording also mentions installing project packages and running
	// project extensions; this port does neither (D41), so the warning names only
	// what is actually gated.
	w.Chat.AddChild(NewThemedText(func() string {
		return ActiveTheme().Fg("warning",
			"This project is not trusted. Project "+coding.ConfigDirName+
				" resources are ignored. Use /trust to save a trust decision, then restart pi.")
	}, 1, 0))
}

// PromptForMissingSessionCwd answers a missing-cwd prompt. The fallback asks a
// yes/no confirm, so it can only continue or cancel; fork needs the
// three-option selector app.askMissingSessionCwd shows.
func (w *TrustCrashWiring) PromptForMissingSessionCwd(ctx context.Context, issue coding.SessionCwdIssue, onAnswer func(choice coding.MissingSessionCwdChoice)) {
	if w.ShowExtensionConfirm == nil {
		if onAnswer != nil {
			onAnswer(coding.MissingSessionCwdCancel)
		}
		return
	}
	w.ShowExtensionConfirm(ctx, "Session cwd not found", coding.FormatMissingSessionCwdPrompt(issue), func(confirmed bool) {
		if onAnswer == nil {
			return
		}
		if !confirmed {
			onAnswer(coding.MissingSessionCwdCancel)
			return
		}
		onAnswer(coding.MissingSessionCwdContinue)
	})
}

// HandleFatalRuntimeError reports a fatal error, records the crash and exits.
func (w *TrustCrashWiring) HandleFatalRuntimeError(ctx context.Context, prefix string, err error) {
	message := ""
	if err != nil {
		message = err.Error()
	}
	if w.ShowError != nil {
		w.ShowError(prefix + ": " + message)
	}
	if w.RecordCrash("fatal_error", err) && w.Chat != nil {
		w.Chat.AddChild(NewThemedText(func() string {
			return ActiveTheme().Fg("muted", w.CrashReportInstructions())
		}, w.Display.OutputPad, 0))
	}
	if w.StopThemeWatcher != nil {
		w.StopThemeWatcher()
	}
	if w.Stop != nil {
		w.Stop("transcript")
	}
	if w.Exit != nil {
		w.Exit(1)
	}
}

// RecordCrash persists a crash, reporting whether anything was written.
func (w *TrustCrashWiring) RecordCrash(kind string, err error) bool {
	defer func() { _ = recover() }()
	sessionFile := ""
	if w.SessionFile != nil {
		sessionFile = w.SessionFile()
	}
	cwd := ""
	if w.SessionInfo != nil {
		cwd = w.SessionInfo.GetCwd()
	}
	return coding.RecordCrash(coding.CrashInput{
		Kind: kind, Error: err, SessionFile: sessionFile, Cwd: cwd,
	}, coding.GetCrashLogPath(w.AgentDir)) != nil
}

// CrashReportInstructions returns the post-crash report hint. Upstream points
// at its /bug flow; the port has no bug-report flow (D41), so the hint names the
// issue tracker and the crash log the user can attach.
func (w *TrustCrashWiring) CrashReportInstructions() string {
	return "To report this crash: open an issue at " + coding.PortRepositoryURL + "/issues and attach " +
		coding.GetCrashLogPath(w.AgentDir) + "."
}

// MaybeSaveImplicitProjectTrustAfterReload saves the implicit trust decision.
func (w *TrustCrashWiring) MaybeSaveImplicitProjectTrustAfterReload(autoTrustOnReloadCwd string) bool {
	if w.SessionInfo == nil || w.Settings == nil {
		return false
	}
	cwd := w.SessionInfo.GetCwd()
	if autoTrustOnReloadCwd != cwd {
		return false
	}
	if !w.Settings.IsProjectTrusted() || !coding.HasTrustRequiringProjectResources(cwd) {
		return false
	}
	store := coding.NewProjectTrustStore(w.AgentDir)
	existing, err := store.ReadEntry(cwd)
	if err != nil {
		w.warnTrustSave(err)
		return false
	}
	if existing != nil {
		return false
	}
	decision := true
	if err := store.Set(cwd, &decision); err != nil {
		w.warnTrustSave(err)
		return false
	}
	return true
}

// warnTrustSave reports a trust-store failure as a warning, the way the
// reference's showWarning does (D672).
func (w *TrustCrashWiring) warnTrustSave(err error) {
	message := "Could not save project trust after reload: " + err.Error()
	if w.ShowWarning != nil {
		w.ShowWarning(message)
		return
	}
	if w.ShowError != nil {
		w.ShowError(message)
	}
}

// AutocompleteWiring assembles the mode's autocomplete provider.
type AutocompleteWiring struct {
	Session     AutocompleteSession
	Settings    *coding.SettingsManager
	SessionInfo *coding.SessionManager
	UI          tui.TUI
	FdPath      string

	// DefaultEditor is the built-in editor.
	DefaultEditor *CustomEditor
	// Editor is the active editor (may differ).
	Editor tui.Component

	// LoginProviders lists the login provider options ("" auth type).
	LoginProviders func() []AuthSelectorProvider
	// Skills lists the skill commands (the resource loader is out of scope).
	Skills func() []SkillCommand
	// skillCommands maps command names to skill paths.
	skillCommands map[string]string
	// provider is the installed provider.
	provider tui.AutocompleteProvider
}

// SkillCommand is one skill slash command.
type SkillCommand struct {
	Name        string
	Description string
	FilePath    string
	SourceInfo  coding.SourceInfo
}

// AutocompleteSession is the session surface the autocomplete needs.
type AutocompleteSession interface {
	ScopedModels() []coding.ScopedModel
	ModelRuntime() *coding.ModelRuntime
	GetAvailableThinkingLevels() []ai.ThinkingLevel
	PromptTemplates() []coding.PromptTemplate
}

// SkillCommands returns the registered skill commands (test helper).
func (w *AutocompleteWiring) SkillCommands() map[string]string {
	copied := map[string]string{}
	maps.Copy(copied, w.skillCommands)
	return copied
}

// CreateBaseAutocompleteProvider builds the base provider.
func (w *AutocompleteWiring) CreateBaseAutocompleteProvider() tui.AutocompleteProvider {
	commands := make([]tui.CommandEntry, 0, len(coding.BuiltinSlashCommands)+8)
	for _, command := range coding.BuiltinSlashCommands {
		commands = append(commands, tui.CommandEntry{
			Name: command.Name, Description: command.Description, ArgumentHint: command.ArgumentHint,
		})
	}

	// /model argument completions.
	for index := range commands {
		if commands[index].Name != "model" {
			continue
		}
		modelCache := &modelCompletionCache{}
		commands[index].GetArgumentCompletions = func(prefix string) ([]tui.AutocompleteItem, bool) {
			return w.modelArgumentCompletions(prefix, modelCache)
		}
	}
	// /thinking argument completions.
	for index := range commands {
		if commands[index].Name != "thinking" {
			continue
		}
		commands[index].GetArgumentCompletions = func(prefix string) ([]tui.AutocompleteItem, bool) {
			levels := w.Session.GetAvailableThinkingLevels()
			return CreateFuzzyAutocompleteItems(levels, prefix,
				func(level ai.ThinkingLevel) string { return level },
				func(level ai.ThinkingLevel) tui.AutocompleteItem {
					return tui.AutocompleteItem{Value: level, Label: level}
				}), true
		}
	}
	// /login argument completions.
	for index := range commands {
		if commands[index].Name != "login" {
			continue
		}
		commands[index].GetArgumentCompletions = func(prefix string) ([]tui.AutocompleteItem, bool) {
			if w.LoginProviders == nil {
				return nil, false
			}
			providers := GetLoginProviderCompletionOptions(w.LoginProviders())
			return CreateFuzzyAutocompleteItems(providers, prefix, GetLoginProviderSearchText,
				func(provider LoginProviderCompletionOption) tui.AutocompleteItem {
					return tui.AutocompleteItem{
						Value: provider.ID, Label: provider.ID,
						Description: FormatLoginProviderCompletionDescription(provider),
					}
				}), true
		}
	}

	// /goal argument completions (upstream extension's getArgumentCompletions).
	for index := range commands {
		if commands[index].Name != "goal" {
			continue
		}
		commands[index].GetArgumentCompletions = func(prefix string) ([]tui.AutocompleteItem, bool) {
			items := make([]tui.AutocompleteItem, 0, len(goal.GoalCommandCompletions))
			for _, value := range goal.GoalCommandCompletions {
				if strings.HasPrefix(value, prefix) {
					items = append(items, tui.AutocompleteItem{Value: value, Label: value})
				}
			}
			return items, true
		}
	}

	// /loop argument completions (D537): its subcommands, and the scheduled
	// job ids after "finish ". Other text is a prompt, so it gets none.
	for index := range commands {
		if commands[index].Name != "loop" {
			continue
		}
		commands[index].GetArgumentCompletions = w.loopArgumentCompletions
	}

	// Prompt templates.
	for _, template := range w.Session.PromptTemplates() {
		sourceInfo := template.SourceInfo
		commands = append(commands, tui.CommandEntry{
			Name:         template.Name,
			Description:  PrefixAutocompleteDescription(template.Description, &sourceInfo),
			ArgumentHint: template.ArgumentHint,
		})
	}

	// Skill commands.
	w.skillCommands = map[string]string{}
	if w.Settings != nil && w.Settings.GetEnableSkillCommands() && w.Skills != nil {
		for _, skill := range w.Skills() {
			name := "skill:" + skill.Name
			w.skillCommands[name] = skill.FilePath
			sourceInfo := skill.SourceInfo
			commands = append(commands, tui.CommandEntry{
				Name:        name,
				Description: PrefixAutocompleteDescription(skill.Description, &sourceInfo),
			})
		}
	}

	basePath := ""
	if w.SessionInfo != nil {
		basePath = w.SessionInfo.GetCwd()
	}
	return tui.NewCombinedAutocompleteProvider(commands, basePath, w.FdPath)
}

func (w *AutocompleteWiring) modelArgumentCompletions(prefix string, cache *modelCompletionCache) ([]tui.AutocompleteItem, bool) {
	emptyPrefix := strings.TrimSpace(prefix) == ""
	versionSource, versioned := w.Session.(scopedModelsVersionSource)
	if versioned {
		version := versionSource.ScopedModelsRevision()
		if items, scoped, ok := cache.scopedSnapshot(version); ok && versionSource.ScopedModelsRevision() == version {
			if scoped {
				return CreateFuzzyAutocompleteItems(items, prefix, modelCompletionSearchText, modelCompletionToAutocompleteItem, modelCompletionPenalty), true
			}
			return w.runtimeModelArgumentCompletions(prefix, cache, version, true)
		}
	}

	scopedModels, scopeVersion, hasScopeVersion := w.scopedModelsSnapshot(versionSource, versioned)
	if len(scopedModels) > 0 {
		if emptyPrefix {
			return CreateFuzzyAutocompleteItems(scopedModels, prefix,
				scopedModelSearchText, scopedModelAutocompleteItem,
				func(scoped coding.ScopedModel) float64 { return GetModelSearchPenalty(scoped.Model) }), true
		}
		items := cache.fromScopedModels(scopedModels, scopeVersion, hasScopeVersion)
		return CreateFuzzyAutocompleteItems(items, prefix, modelCompletionSearchText, modelCompletionToAutocompleteItem, modelCompletionPenalty), true
	}
	return w.runtimeModelArgumentCompletions(prefix, cache, scopeVersion, hasScopeVersion)
}

func (w *AutocompleteWiring) scopedModelsSnapshot(versionSource scopedModelsVersionSource, versioned bool) ([]coding.ScopedModel, uint64, bool) {
	if !versioned {
		return w.Session.ScopedModels(), 0, false
	}
	models, revision := versionSource.ScopedModelsWithRevision()
	return models, revision, true
}

func (w *AutocompleteWiring) runtimeModelArgumentCompletions(prefix string, cache *modelCompletionCache, scopeVersion uint64, hasScopeVersion bool) ([]tui.AutocompleteItem, bool) {
	modelRuntime := w.Session.ModelRuntime()
	if modelRuntime == nil {
		cache.clear()
		return nil, false
	}
	models := modelRuntime.GetAvailableSnapshot()
	if len(models) == 0 {
		cache.clear()
		return nil, false
	}
	if strings.TrimSpace(prefix) == "" {
		return CreateFuzzyAutocompleteItems(models, prefix, modelSearchText, modelAutocompleteItem, GetModelSearchPenalty), true
	}
	items := cache.fromModels(models, scopeVersion, hasScopeVersion)
	return CreateFuzzyAutocompleteItems(items, prefix, modelCompletionSearchText, modelCompletionToAutocompleteItem, modelCompletionPenalty), true
}

func modelSearchText(model *ai.Model) string {
	return GetModelSearchText(ModelSearchItemFromModel(model))
}

// modelCompletionDescription shows the model's provider, then its label when
// one is set (pi v1.10.0 1de78bdf0).
func modelCompletionDescription(provider, label string) string {
	if label != "" {
		return provider + " · " + label
	}
	return provider
}

func modelAutocompleteItem(model *ai.Model) tui.AutocompleteItem {
	label := ""
	if model.Label != nil {
		label = *model.Label
	}
	return tui.AutocompleteItem{
		Value: model.Provider + "/" + model.ID, Label: model.ID,
		Description: modelCompletionDescription(model.Provider, label),
	}
}

func scopedModelSearchText(scoped coding.ScopedModel) string {
	return modelSearchText(scoped.Model)
}

func scopedModelAutocompleteItem(scoped coding.ScopedModel) tui.AutocompleteItem {
	return modelAutocompleteItem(scoped.Model)
}

type scopedModelsVersionSource interface {
	ScopedModelsRevision() uint64
	ScopedModelsWithRevision() ([]coding.ScopedModel, uint64)
}

type modelCompletionCache struct {
	mu              sync.Mutex
	items           []modelCompletionItem
	scopeVersion    uint64
	hasScopeVersion bool
	hasScopedModels bool
}

// scopedSnapshot returns a cached slice only while the session's scope revision
// remains unchanged. Published item slices are immutable.
func (c *modelCompletionCache) scopedSnapshot(version uint64) ([]modelCompletionItem, bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasScopeVersion || c.scopeVersion != version {
		return nil, false, false
	}
	return c.items, c.hasScopedModels, true
}

type modelCompletionItem struct {
	id         string
	provider   string
	name       string
	label      string
	note       string
	searchText string
	penalty    float64
}

func (c *modelCompletionCache) fromScopedModels(models []coding.ScopedModel, version uint64, versioned bool) []modelCompletionItem {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) == len(models) {
		matches := true
		for index, scoped := range models {
			if !c.items[index].matches(scoped.Model) {
				matches = false
				break
			}
		}
		if matches {
			c.scopeVersion = version
			c.hasScopeVersion = versioned
			c.hasScopedModels = true
			return c.items
		}
	}
	items := make([]modelCompletionItem, 0, len(models))
	for _, scoped := range models {
		items = append(items, modelCompletionItemFor(scoped.Model))
	}
	c.items = items
	c.scopeVersion = version
	c.hasScopeVersion = versioned
	c.hasScopedModels = true
	return items
}

func (c *modelCompletionCache) fromModels(models []*ai.Model, version uint64, versioned bool) []modelCompletionItem {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) == len(models) {
		matches := true
		for index, model := range models {
			if !c.items[index].matches(model) {
				matches = false
				break
			}
		}
		if matches {
			c.scopeVersion = version
			c.hasScopeVersion = versioned
			c.hasScopedModels = false
			return c.items
		}
	}
	items := make([]modelCompletionItem, 0, len(models))
	for _, model := range models {
		items = append(items, modelCompletionItemFor(model))
	}
	c.items = items
	c.scopeVersion = version
	c.hasScopeVersion = versioned
	c.hasScopedModels = false
	return items
}

func (c *modelCompletionCache) clear() {
	c.mu.Lock()
	c.items = nil
	c.scopeVersion = 0
	c.hasScopeVersion = false
	c.hasScopedModels = false
	c.mu.Unlock()
}

func modelCompletionItemFor(model *ai.Model) modelCompletionItem {
	note := ""
	if model.Label != nil {
		note = *model.Label
	}
	return modelCompletionItem{
		id: model.ID, provider: model.Provider, name: model.Name,
		label: model.Provider + "/" + model.ID, note: note,
		searchText: GetModelSearchText(ModelSearchItemFromModel(model)),
		penalty:    GetModelSearchPenalty(model),
	}
}

func (item modelCompletionItem) matches(model *ai.Model) bool {
	note := ""
	if model.Label != nil {
		note = *model.Label
	}
	return item.id == model.ID && item.provider == model.Provider && item.name == model.Name &&
		item.note == note && item.penalty == GetModelSearchPenalty(model)
}

func modelCompletionSearchText(item modelCompletionItem) string { return item.searchText }

func modelCompletionPenalty(item modelCompletionItem) float64 { return item.penalty }

func modelCompletionToAutocompleteItem(item modelCompletionItem) tui.AutocompleteItem {
	return tui.AutocompleteItem{
		Value: item.label, Label: item.id,
		Description: modelCompletionDescription(item.provider, item.note),
	}
}

// SetupAutocompleteProvider builds and installs the provider. Upstream wraps it
// with the extension-provided autocomplete wrappers; extensions are out of scope
// (D41), so there is no wrapper list to apply.
func (w *AutocompleteWiring) SetupAutocompleteProvider() {
	provider := w.CreateBaseAutocompleteProvider()

	w.provider = provider
	if w.DefaultEditor != nil {
		w.DefaultEditor.SetAutocompleteProvider(provider)
	}
	if w.Editor != nil && w.Editor != tui.Component(w.DefaultEditor) {
		if editor, ok := w.Editor.(interface {
			SetAutocompleteProvider(tui.AutocompleteProvider)
		}); ok {
			editor.SetAutocompleteProvider(provider)
		}
	}
}

// Provider returns the installed provider (test helper).
func (w *AutocompleteWiring) Provider() tui.AutocompleteProvider { return w.provider }

// PrefixAutocompleteDescription prefixes a description with its source.
// autocompleteSourceTag is upstream's getAutocompleteSourceTag: built-in
// sources are untagged, local/cli/auto sources tag with the scope prefix, and
// npm packages include their source. A git source would tag
// `${scope}:git:...`; the package manager and its git URL parser are out of
// scope, so it falls back to the scope prefix.
func autocompleteSourceTag(sourceInfo *coding.SourceInfo) (string, bool) {
	if sourceInfo == nil || sourceInfo.Source == "builtin" {
		return "", false
	}
	scopePrefix := "t"
	switch sourceInfo.Scope {
	case coding.SourceScopeUser:
		scopePrefix = "u"
	case coding.SourceScopeProject:
		scopePrefix = "p"
	}
	source := ai.JSTrim(sourceInfo.Source)
	if source == "auto" || source == "local" || source == "cli" {
		return scopePrefix, true
	}
	if strings.HasPrefix(source, "npm:") {
		return scopePrefix + ":" + source, true
	}
	return scopePrefix, true
}

func PrefixAutocompleteDescription(description string, sourceInfo *coding.SourceInfo) string {
	sourceTag, ok := autocompleteSourceTag(sourceInfo)
	if !ok {
		return description
	}
	if description == "" {
		return "[" + sourceTag + "]"
	}
	return "[" + sourceTag + "] " + description
}

// newTrustCrashWiring assembles the TrustCrashWiring (port of the corresponding InteractiveMode wiring).
func newTrustCrashWiring(app *App) *TrustCrashWiring {
	return &TrustCrashWiring{
		// The trust prompt's confirm, same dialog again.
		ShowExtensionConfirm: func(ctx context.Context, title string, message string, onAnswer func(confirmed bool)) {
			app.askConfirm(title, message, onAnswer)
		},
		Chat:             app.chat,
		UI:               app.ui,
		Settings:         app.settings,
		SessionInfo:      app.sessionMgr,
		AppName:          app.options.AppName,
		Display:          app.display,
		AgentDir:         app.options.AgentDir,
		SessionFile:      func() string { return app.session.SessionFile() },
		ShowError:        func(message string) { app.showError(message) },
		ShowWarning:      func(message string) { app.showWarning(message) },
		RequestRender:    func() { app.ui.RequestRender(false) },
		StopThemeWatcher: func() { StopThemeWatcher() },
		// The fatal path passes "transcript" explicitly, so the crash transcript
		// is replayed even when the fullscreenExitOutput setting says otherwise
		// (upstream handleFatalRuntimeError calls stop("transcript")).
		Stop: func(output string) { app.StopMode(output) },
		Exit: app.options.Exit,
	}
}

// ResolveAutocompleteFdPath locates the `fd` binary the fuzzy file completion
// uses. An empty result disables the fd-backed completion paths rather than
// failing: the provider guards on it, so path completion still works through
// the in-process directory listing. Hidden entries are not filtered by either
// path — fd runs with --hidden, and the in-process listing applies only a
// prefix filter — so `.pi` is offered after `~/` without typing the dot.
func ResolveAutocompleteFdPath() string {
	// Upstream looks for "fd" only. Debian and Ubuntu ship the same binary as
	// "fdfind", so the port accepts either rather than leaving @-file completion
	// silently unavailable on those systems.
	for _, name := range []string{"fd", "fdfind"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return ""
}

// loopArgumentCompletions completes /loop's subcommands (D577). What is already
// typed in full is not offered again, so Enter runs it instead of applying a
// no-op completion. There are no ids to complete: a session runs one loop.
func (w *AutocompleteWiring) loopArgumentCompletions(prefix string) ([]tui.AutocompleteItem, bool) {
	var items []tui.AutocompleteItem
	for _, sub := range []struct{ value, description string }{
		{"start", "Start the loop, replacing the one that is running or paused"},
		{"pause", "Stop the loop firing, keeping its prompt"},
		{"resume", "Re-arm a paused loop"},
		{"status", "Show the loop"},
	} {
		// A subcommand typed in full gets no menu, so Enter runs it: in an
		// argument menu Enter only applies the completion (upstream editor.ts).
		if strings.HasPrefix(sub.value, prefix) && sub.value != prefix {
			items = append(items, tui.AutocompleteItem{Value: sub.value, Label: sub.value, Description: sub.description})
		}
	}
	return items, true
}

// newAutocompleteWiring assembles the AutocompleteWiring (port of the corresponding InteractiveMode wiring).
func newAutocompleteWiring(app *App) *AutocompleteWiring {
	return &AutocompleteWiring{
		Session:        app.session,
		Settings:       app.settings,
		SessionInfo:    app.sessionMgr,
		UI:             app.ui,
		DefaultEditor:  app.defaultEditor,
		Editor:         app.defaultEditor,
		FdPath:         ResolveAutocompleteFdPath(),
		LoginProviders: func() []AuthSelectorProvider { return app.auth.GetLoginProviderOptions("") },
		Skills:         app.skillCommands}
}
