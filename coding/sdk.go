package coding

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/agent"
	"github.com/dat267/pier/ai"
)

// providerRetryMaxRetries converts the stored provider retry budget to the
// integer SimpleStreamOptions field. pi's retryProviderRequest starts with
// retriesRemaining = maxRetries and decrements it by one, so a positive
// fractional budget grants ceil(maxRetries) retries; non-positive budgets grant
// none.
func providerRetryMaxRetries(value *float64) *int {
	if value == nil {
		return nil
	}
	if *value <= 0 {
		zero := 0
		return &zero
	}
	if *value >= float64(math.MaxInt) {
		maxRetries := math.MaxInt
		return &maxRetries
	}
	attempts := int(math.Ceil(*value))
	return &attempts
}

// Port of the extension-free core of core/sdk.ts createAgentSession: the
// programmatic session assembly (model restore and fallback, thinking-level
// restore and clamp, tool selection, the block-images transcript filter, the
// settings-backed request options, cache warming, and the agent/session
// construction).
//
// D41: the resource loader, extension runner, session start events, and custom
// tools are extension mechanics and omitted; the tool set comes from the
// built-in registry filtered by name.

// NoTools values, matching upstream's main.ts.
const (
	// NoToolsAll disables every tool, built-in or otherwise.
	NoToolsAll = "all"
	// NoToolsBuiltin disables the built-in tools while leaving the registry
	// populated, so caller-supplied tools stay available.
	NoToolsBuiltin = "builtin"
)

// CreateAgentSessionOptions are the session assembly inputs.
type CreateAgentSessionOptions struct {
	Cwd      string
	AgentDir string
	// Model pins the model, skipping restore and resolution.
	Model *ai.Model
	// ThinkingLevel pins the thinking level.
	ThinkingLevel ai.ThinkingLevel
	// Tools names the allowed tools. A modifier-only list applies to the configured
	// defaults; nil means the configured defaults.
	Tools []ToolName
	// ExcludeTools removes tools from the selection.
	ExcludeTools []ToolName
	// ExtraTools are caller-supplied tools (MCP servers), registered beside
	// the built-ins and selectable by name through Tools/defaultTools
	// (upstream registers extension tools in the same registry). Not a
	// built-in: process-local seam for the CLI's MCP wiring (D185).
	ExtraTools []agent.AgentTool
	// BeforeFirstTurn runs once before the session's first agent turn
	// (upstream before_agent_start, where the MCP extension waits for the
	// direct-tool servers); print mode installs the MCP wait here.
	BeforeFirstTurn func(ctx context.Context)
	// BackgroundToolCalls reports how long a foreground tool call may run before
	// the harness moves it to the background. Zero disables it.
	BackgroundToolCalls func() time.Duration
	// LoopScheduler supplies the scheduling tools. A nil scheduler registers
	// none, so a caller that does not want /loop leaves it unset.
	LoopScheduler *LoopScheduler
	// LoopMaxAge is a recurring scheduled job's lifetime.
	LoopMaxAge time.Duration
	// NoTools disables the default set. NoToolsAll disables every tool;
	// NoToolsBuiltin disables the built-ins while leaving the registry in
	// place for caller-supplied tools. Any other non-empty value behaves like
	// NoToolsAll (upstream tests the option for truthiness).
	NoTools string
	// ScopedModels seeds the model cycle scope.
	ScopedModels    []ScopedModel
	SessionManager  *SessionManager
	ModelRuntime    *ModelRuntime
	SettingsManager *SettingsManager
	// StreamFn overrides the model stream function (compaction/summaries keep
	// the session's).
	StreamFn agent.StreamFn
	// SystemPrompt replaces the default prefix: a prompt source (text, or a
	// path to read). Nil discovers SYSTEM.md; a non-nil empty value means no
	// custom prompt (upstream systemPromptSource).
	SystemPrompt *string
	// AppendSystemPrompt appends to the system prompt. Each entry is a prompt
	// source; nil discovers APPEND_SYSTEM.md. Multiple entries join with a
	// blank line.
	AppendSystemPrompt []string
	// SkillPaths are extra skill directories from the CLI (--skill), resolved
	// by the caller. They load even under NoSkills: refusing discovery is not
	// refusing what was asked for explicitly (upstream resourceLoader keeps its
	// additionalSkillPaths when noSkills is set).
	SkillPaths []string
	// NoSkills suppresses skill discovery and the settings' skill paths.
	NoSkills bool
	// NoContextFiles suppresses AGENTS.md/CLAUDE.md discovery.
	NoContextFiles bool
	// PromptTemplatePaths are extra prompt-template files or directories from
	// the CLI (--prompt-template), resolved by the caller. They load even under
	// NoPromptTemplates, like skills.
	PromptTemplatePaths []string
	// NoPromptTemplates suppresses prompt-template discovery and the settings'
	// prompt-template paths.
	NoPromptTemplates bool
}

// CreateAgentSessionResult is the assembled session.
type CreateAgentSessionResult struct {
	Session *AgentSession
	// ModelFallbackMessage explains a model restore or resolution fallback.
	ModelFallbackMessage string
	// DefaultSyncMessage is the defaultsync sync notice (D151); empty when
	// the session was already on the default or settings name no default.
	DefaultSyncMessage string
	// DefaultSyncWarning marks DefaultSyncMessage as a warning rather than
	// information (the default could not be applied).
	DefaultSyncWarning bool
}

// CreateAgentSession assembles a configured coding-agent session.
func CreateAgentSession(ctx context.Context, options *CreateAgentSessionOptions) (*CreateAgentSessionResult, error) {
	if options == nil {
		options = &CreateAgentSessionOptions{}
	}
	// Upstream resolves cwd with `resolvePath(options.cwd ??
	// sessionManager?.getCwd() ?? process.cwd())`: the base is Node's physical
	// process.cwd(), and an empty input resolves to it. The previous fallback
	// shadowed cwd, leaving it "" and resolving the session to ".".
	base, baseErr := os.Getwd()
	if baseErr != nil {
		return nil, baseErr
	}
	base = CanonicalizePath(base)
	cwd := options.Cwd
	if cwd == "" && options.SessionManager != nil {
		cwd = options.SessionManager.GetCwd()
	}
	cwd = ResolvePath(cwd, base, PathInputOptions{})
	agentDir := options.AgentDir
	if agentDir == "" {
		agentDir = GetAgentDir()
	} else {
		agentDir = ResolvePath(agentDir, base, PathInputOptions{})
	}
	modelRuntime := options.ModelRuntime
	if modelRuntime == nil {
		created, err := CreateModelRuntime(CreateModelRuntimeOptions{
			AuthPath:   filepath.Join(agentDir, "auth.json"),
			ModelsPath: filepath.Join(agentDir, "models.json"),
		})
		if err != nil {
			return nil, err
		}
		modelRuntime = created
	}
	settingsManager := options.SettingsManager
	if settingsManager == nil {
		settingsManager = NewSettingsManagerFromFiles(cwd, agentDir, SettingsManagerCreateOptions{})
	}
	// Reference: pi v1.10.0 (23b38e60d) core/settings-manager.ts
	// parseTimeoutSetting throws for a present but unparseable timeout, and
	// core/sdk.ts:342-348 builds request options through both getters, so an
	// invalid stored value fails session creation instead of silently
	// defaulting. buildRequestOptions below cannot return the error, so the
	// getters are validated here, once.
	if _, err := settingsManager.GetHTTPIdleTimeoutMS(); err != nil {
		return nil, err
	}
	if _, _, err := settingsManager.GetWebSocketConnectTimeoutMS(); err != nil {
		return nil, err
	}
	sessionManager := options.SessionManager
	if sessionManager == nil {
		sessionManager = NewSessionManager(cwd, &SessionManagerOptions{
			SessionDir: DefaultSessionDir(cwd, agentDir),
		})
	}

	// Restore the model and thinking level from an existing session.
	existingSession := sessionManager.Projection()
	hasExistingSession := len(existingSession.Messages) > 0
	hasThinkingEntry := slices.ContainsFunc(sessionManager.GetBranch(""), func(entry SessionEntry) bool {
		return entry.Type == "thinking_level_change"
	})

	model := options.Model
	var modelFallbackMessage string
	var scopedThinkingLevel ai.ThinkingLevel
	// Upstream reads getBranchSelection, not the projection's model reference:
	// "Assistant messages name the physical model that answered, so a virtual
	// selection is only in model_change entries" (core/sdk.ts:217). A virtual
	// model_change therefore holds over the responses that followed it (D625).
	sessionModel := GetBranchSelection(sessionManager.GetBranch(""), modelRuntime.GetModel)

	// D321: the CLI's main.ts buildSessionOptions model seeding is folded into
	// this shared Go constructor. A pure upstream sdk.ts caller only uses the
	// scope for cycling. With nothing named and a new CLI session, the settings'
	// default model is used when it is inside the scope and
	// the first scoped model otherwise (upstream buildSessionOptions). This runs
	// before the settings-default resolution because a scope is the more specific
	// choice — with no scope at all, nothing here applies and the default wins as
	// it always did.
	if model == nil && len(options.ScopedModels) > 0 && !hasExistingSession {
		chosen := options.ScopedModels[0]
		if savedProvider, savedModel := settingsManager.GetDefaultProvider(), settingsManager.GetDefaultModel(); savedProvider != nil && savedModel != nil {
			if saved := modelRuntime.GetModel(*savedProvider, *savedModel); saved != nil {
				for _, scoped := range options.ScopedModels {
					if scoped.Model.Provider == saved.Provider && scoped.Model.ID == saved.ID {
						chosen = scoped
						break
					}
				}
			}
		}
		model = chosen.Model
		if chosen.HasThinking {
			scopedThinkingLevel = chosen.ThinkingLevel
		}
	}

	// Resolve the model from session restoration, settings defaults or provider
	// recommendations when still unset (pi v1.11.0 1fdd6b30f core/sdk.ts).
	if model == nil {
		defaultThinking := settingsManager.GetDefaultThinkingLevel()
		var previous *ModelRouteSelection
		if hasExistingSession {
			previous = sessionModel
		}
		result := FindInitialModel(FindInitialModelOptions{
			ScopedModels:         options.ScopedModels,
			IsContinuing:         hasExistingSession,
			SessionModel:         previous,
			DefaultProvider:      derefString(settingsManager.GetDefaultProvider()),
			DefaultModelID:       derefString(settingsManager.GetDefaultModel()),
			DefaultThinkingLevel: derefString(defaultThinking),
			HasDefaultThinking:   defaultThinking != nil,
			ModelThinkingLevels:  settingsManager.GetAllModelThinkingLevels(),
			ModelRuntime:         modelRuntime,
		})
		model = result.Model
		modelFallbackMessage = result.FallbackMessage
		if model == nil {
			if modelFallbackMessage != "" {
				modelFallbackMessage += " " + FormatNoModelsAvailableMessage()
			} else {
				modelFallbackMessage = FormatNoModelsAvailableMessage()
			}
		} else if modelFallbackMessage != "" {
			modelFallbackMessage += fmt.Sprintf(" Using %s/%s", model.Provider, model.ID)
		}
	}

	// Thinking level: the pinned level, then a level carried by the model scope,
	// then the session entry, then per-model, then the global default.
	// `set` tracks that a level was resolved, which is the reference's
	// `thinkingLevel !== undefined`: an empty stored level is a value there, so
	// it must not be re-resolved by a later arm.
	thinkingLevel := cmp.Or(options.ThinkingLevel, scopedThinkingLevel)
	set := thinkingLevel != ""
	if !set && hasExistingSession {
		// The reference picks by `hasThinkingEntry` alone: a session that recorded
		// a level takes it as stored, even an unrecognisable one, which
		// ClampThinkingLevel then resolves. Only a session with no such entry
		// falls back to the global default (sdk.ts:255-260). Checking the stored
		// value too made an empty level look absent and substituted the default.
		if hasThinkingEntry {
			thinkingLevel = existingSession.ThinkingLevel
		} else if global := settingsManager.GetDefaultThinkingLevel(); global != nil {
			thinkingLevel = *global
		} else {
			thinkingLevel = DefaultThinkingLevel
		}
		set = true
	}
	if !set && model != nil {
		if perModel := settingsManager.GetModelThinkingLevel(model.Provider, model.ID); perModel != nil {
			thinkingLevel = *perModel
			set = true
		}
	}
	if !set {
		if global := settingsManager.GetDefaultThinkingLevel(); global != nil {
			thinkingLevel = *global
		} else {
			thinkingLevel = DefaultThinkingLevel
		}
	}
	if model == nil {
		thinkingLevel = ai.ThinkOff
	} else {
		thinkingLevel = ai.ClampThinkingLevel(model, thinkingLevel)
	}

	toolModifiers := len(options.Tools) > 0 && overridesOnlyToolModifiers(options.Tools)
	var defaultToolModifiers []string
	if toolModifiers {
		defaultToolModifiers = append(defaultToolModifiers, options.Tools...)
	}
	if message := toolListError(options.Tools); message != "" {
		return nil, fmt.Errorf("Invalid tools option: %s", message)
	}
	// Tool selection: the allowed names, then noTools, then the configured
	// defaults, then the built-in defaults; exclusions apply last. A modifier
	// list changes the defaults in place (upstream ddaa0a034).
	var initialActiveToolNames []ToolName
	var allowedToolNames []string
	if toolModifiers {
		var base []string
		if options.NoTools == "" {
			base = settingsManager.GetDefaultTools()
			if base == nil {
				base = DefaultToolNames
			}
		}
		initialActiveToolNames = append(initialActiveToolNames, applyToolModifiers(base, options.Tools)...)
		if options.NoTools == NoToolsAll {
			allowedToolNames = make([]string, 0, len(initialActiveToolNames))
			allowedToolNames = append(allowedToolNames, initialActiveToolNames...)
		}
	} else if options.Tools != nil {
		initialActiveToolNames = append([]ToolName{}, options.Tools...)
		allowedToolNames = make([]string, 0, len(options.Tools))
		allowedToolNames = append(allowedToolNames, options.Tools...)
	} else if options.NoTools == NoToolsAll {
		initialActiveToolNames = []ToolName{}
		allowedToolNames = []string{}
	} else if options.NoTools != "" {
		initialActiveToolNames = []ToolName{}
		if options.NoTools != NoToolsBuiltin {
			allowedToolNames = []string{}
		}
	} else if configured := settingsManager.GetDefaultTools(); configured != nil {
		// An explicitly empty defaultTools is a value, not an absent one:
		// upstream reads it with nullish coalescing, so `[]` selects no tools
		// and only a missing key falls through to the built-in default.
		initialActiveToolNames = append([]ToolName{}, configured...)
	} else {
		initialActiveToolNames = make([]ToolName, 0, len(DefaultToolNames))
		initialActiveToolNames = append(initialActiveToolNames, DefaultToolNames...)
	}

	// The registry holds every built-in tool (upstream createAllToolDefinitions);
	// the active selection is filtered by name.
	// The read tool resolves its image limits and the non-vision note from the
	// model in play, read per call the way upstream reads ctx.model, so a
	// mid-session model switch takes effect. The session is created below, hence
	// the pointer. AutoResizeImages takes the settings value as upstream does at
	// tool-build time.
	var sessionForTools *AgentSession
	// sessionToolEnvironment is the PI_* environment upstream resolveSpawnContext
	// builds from the tool context on every shell execution.
	sessionToolEnvironment := func() map[string]string {
		if sessionForTools == nil {
			return nil
		}
		env := map[string]string{"PI_SESSION_ID": sessionForTools.SessionID()}
		if file := sessionForTools.SessionFile(); file != "" {
			env["PI_SESSION_FILE"] = file
		}
		if model := sessionForTools.Model(); model != nil {
			env["PI_PROVIDER"] = model.Provider
			env["PI_MODEL"] = model.ID
		}
		if level := sessionForTools.ThinkingLevel(); level != "" {
			env["PI_REASONING_LEVEL"] = string(level)
		}
		return env
	}
	// The upstream tool registry is an insertion-ordered object; keep that order
	// explicitly because Go map iteration would make wildcard selections unstable.
	toolByName := CreateAllTools(cwd, &ToolsOptions{
		Read: &ReadToolOptions{
			AutoResizeImages: new(settingsManager.GetImageAutoResize()),
			Model: func() *ai.Model {
				if sessionForTools == nil {
					return nil
				}
				return sessionForTools.Model()
			},
		},
		Bash: &BashToolOptions{
			commandPrefixFunc: func() string {
				if prefix := settingsManager.GetShellCommandPrefix(); prefix != nil {
					return *prefix
				}
				return ""
			},
			shellPathFunc: func() string {
				if path := settingsManager.GetShellPath(); path != nil {
					return *path
				}
				return ""
			},
			sessionEnvFunc: sessionToolEnvironment,
		},
		PowerShell: &BashToolOptions{sessionEnvFunc: sessionToolEnvironment},
	})
	toolOrder := append([]ToolName{}, AllToolNames...)
	for _, extra := range options.ExtraTools {
		if extra.Name == "" {
			continue
		}
		name := extra.Name
		if _, exists := toolByName[name]; !exists {
			toolOrder = append(toolOrder, name)
		}
		toolByName[name] = extra
	}
	// The full registry is handed to the session at construction so a resumed
	// default-tools session can restore its recorded loadout against it
	// (upstream 6f2f164ab).
	controlTools := make(map[string]AgentToolDefinition, len(toolByName))
	for name, tool := range toolByName {
		controlTools[name] = AgentToolDefinition{Tool: tool}
	}
	// An allowlist entry can be a tool name or a pattern. Exact names retain
	// their input order; patterns expand in registry order, matching upstream's
	// ordered Map walk. Overlapping entries add each tool only once.
	activeTools := make([]agent.AgentTool, 0, len(initialActiveToolNames))
	seenTools := make(map[ToolName]bool, len(initialActiveToolNames))
	patterns := make([]string, 0, len(initialActiveToolNames))
	for _, name := range initialActiveToolNames {
		if tool, ok := toolByName[name]; ok {
			if !seenTools[name] {
				activeTools = append(activeTools, tool)
				seenTools[name] = true
			}
		} else if strings.Contains(name, "*") {
			patterns = append(patterns, name)
		}
	}
	for _, name := range toolOrder {
		if seenTools[name] || !matchesAnyToolPattern(patterns, name) {
			continue
		}
		activeTools = append(activeTools, toolByName[name])
		seenTools[name] = true
	}
	// An exclusion is a name or a pattern too, and it applies to what the selection resolved to.
	if len(options.ExcludeTools) > 0 {
		entries := make([]string, 0, len(options.ExcludeTools))
		entries = append(entries, options.ExcludeTools...)
		filtered := activeTools[:0]
		for _, tool := range activeTools {
			if !matchesAnyToolPattern(entries, tool.Name) {
				filtered = append(filtered, tool)
			}
		}
		activeTools = filtered
	}

	// The transcript filter drops images when block-images is enabled
	// (defense-in-depth; the setting is checked per conversion so mid-session
	// changes take effect).
	convertToLlmWithBlockImages := func(messages []ai.Message) []ai.Message {
		converted := ConvertToLlm(messages)
		if !settingsManager.GetBlockImages() {
			return converted
		}
		const disabledText = "Image reading is disabled."
		out := make([]ai.Message, 0, len(converted))
		for _, message := range converted {
			switch typed := message.(type) {
			case *ai.UserMessage:
				if !hasImageBlocks(typed.Content.Blocks) {
					out = append(out, message)
					continue
				}
				// Upstream keeps every other field (`{ ...msg, content }`).
				copied := *typed
				copied.Content = ai.StringOrBlocks{Blocks: filterImageBlocks(typed.Content.Blocks, disabledText)}
				out = append(out, &copied)
			case *ai.ToolResultMessage:
				if !hasImageBlocks(typed.Content) {
					out = append(out, message)
					continue
				}
				copied := *typed
				copied.Content = filterImageBlocks(typed.Content, disabledText)
				out = append(out, &copied)
			default:
				out = append(out, message)
			}
		}
		return out
	}

	// The session stream function applies the settings-backed request options
	// and restarts cache warming from session requests.
	cacheWarmer := NewCacheWarmer(cacheWarmingStreamFn(modelRuntime), sessionManager, func() CacheWarmingMode {
		return settingsManager.GetCacheWarmingMode()
	})
	buildRequestOptions := func(requestOptions *ai.SimpleStreamOptions) *ai.SimpleStreamOptions {
		merged := ai.SimpleStreamOptions{}
		if requestOptions != nil {
			merged = *requestOptions
		}
		providerRetry := settingsManager.GetProviderRetrySettings()
		idleTimeout, err := settingsManager.GetHTTPIdleTimeoutMS()
		if err != nil {
			idleTimeout = DefaultHTTPIdleTimeoutMS
		}
		effectiveTimeout := cmp.Or(idleTimeout, 2147483647)
		// Preserve the global dispatcher idle bound separately from a
		// provider retry timeout override; SDK deadlines end at response headers.
		if merged.HTTPIdleTimeoutMs == nil {
			idle := int(idleTimeout)
			merged.HTTPIdleTimeoutMs = &idle
		}
		if merged.TimeoutMs == nil {
			timeout := int(effectiveTimeout)
			if providerRetry.TimeoutMS != nil {
				timeout = int(*providerRetry.TimeoutMS)
			}
			merged.TimeoutMs = &timeout
		}
		if merged.MaxRetries == nil && providerRetry.MaxRetries != nil {
			merged.MaxRetries = providerRetryMaxRetries(providerRetry.MaxRetries)
		}
		if merged.MaxRetryDelayMs == nil {
			maxDelay := int(providerRetry.MaxRetryDelayMS)
			merged.MaxRetryDelayMs = &maxDelay
		}
		if connectTimeout, ok, _ := settingsManager.GetWebSocketConnectTimeoutMS(); ok && merged.WebsocketConnectTimeoutMs == nil {
			connect := int(connectTimeout)
			merged.WebsocketConnectTimeoutMs = &connect
		}
		merged.Identity = ClientIdentity()
		return &merged
	}

	providerRetry := settingsManager.GetProviderRetrySettings()
	sessionID := sessionManager.GetSessionID()
	retryResolved := settingsManager.GetRetrySettings()
	retryPolicy := &ai.RetryPolicy{
		Enabled: retryResolved.Enabled, MaxRetries: retryResolved.MaxRetries,
		BaseDelayMS: int(retryResolved.BaseDelayMS), MaxAgentDelayMS: retryResolved.MaxAgentDelayMS, MaxAgentDelayMSSet: true,
	}
	maxRetryDelay := int(providerRetry.MaxRetryDelayMS)
	// The request-options wiring always wraps the transport: the settings-backed
	// timeouts/retries and cache warming apply to any stream function.
	innerStreamFn := options.StreamFn
	if innerStreamFn == nil {
		innerStreamFn = func(requestModel *ai.Model, requestContext ai.TranscriptContext, requestOptions *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
			return modelRuntime.StreamSimple(requestModel, ai.Context{Messages: requestContext.Messages}, &ai.ModelsSimpleStreamOptions{SimpleStreamOptions: *requestOptions})
		}
	}
	streamFn := func(requestModel *ai.Model, requestContext ai.TranscriptContext, requestOptions *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		merged := buildRequestOptions(requestOptions)
		// Compaction and summaries use their own routing ids; only session
		// requests replace the cache entry, so warming restarts from them.
		if merged.SessionID == sessionManager.GetSessionID() {
			cacheWarmer.Start(CacheWarmRequest{
				Model: requestModel, Context: ai.Context{Messages: requestContext.Messages}, Options: merged,
			}, sessionForTools.Agent.MessagePrefixIsCurrent(requestModel))
		}
		return innerStreamFn(requestModel, requestContext, merged)
	}

	projectTrusted := settingsManager.IsProjectTrusted()
	resources := resourceOptions{
		SkillPaths:          options.SkillPaths,
		NoSkills:            options.NoSkills,
		NoContextFiles:      options.NoContextFiles,
		PromptTemplatePaths: options.PromptTemplatePaths,
		NoPromptTemplates:   options.NoPromptTemplates,
	}

	// The base/append system prompt follows the same rule as upstream's
	// resource loader: an explicit --system-prompt / --append-system-prompt
	// source wins, otherwise the project's (trusted) or agent-dir file.
	promptSources := PromptFileSources{
		Cwd: cwd, AgentDir: agentDir, ProjectTrusted: projectTrusted,
		SystemPrompt: options.SystemPrompt, AppendSystemPrompt: options.AppendSystemPrompt,
	}

	// Context files and skills feed the system prompt (upstream
	// agent-session._buildRuntime reads them from the resource loader):
	// the global agent-dir context file plus every workspace ancestor's, and
	// skills from the settings paths plus a trusted project's .pi/skills. The
	// switches behind them are kept on the session because /reload re-reads
	// with the same options. These four discovery passes read disjoint file
	// sets and do not depend on each other, so they run concurrently: startup
	// pays for all of them on the critical path (PI_TIMING's
	// createAgentSession), and on a high-latency filesystem the cost is the
	// slowest walk rather than their sum. Each pass keeps its own order and the
	// results are consumed below in the same order as when the passes ran
	// sequentially, so the assembled session is unchanged; only the reads
	// overlap. The settings getters they call take the manager's lock and
	// return copies, so sharing the manager is safe.
	var (
		contextFiles    []ContextFile
		skillsResult    LoadSkillsResult
		promptTemplates LoadPromptTemplatesResult
		promptOverrides PromptOverrides
	)
	var resourceWait sync.WaitGroup
	resourceWait.Add(4)
	go func() { defer resourceWait.Done(); contextFiles = resources.contextFiles(cwd, agentDir) }()
	go func() {
		defer resourceWait.Done()
		skillsResult = resources.skills(cwd, agentDir, settingsManager, projectTrusted)
	}()
	go func() {
		defer resourceWait.Done()
		promptTemplates = resources.promptTemplates(cwd, agentDir, settingsManager, projectTrusted)
	}()
	go func() { defer resourceWait.Done(); promptOverrides = LoadPromptOverrides(promptSources) }()
	resourceWait.Wait()

	session, err := NewAgentSession(&SessionConfig{
		Cwd:      cwd,
		Model:    model,
		StreamFn: streamFn,
		// This stream resolves auth through modelRuntime, so summaries must not
		// pre-resolve it (pi v1.5.0 6fed3cfb9).
		StreamFnResolvesAuth: true,
		Tools:                activeTools,
		Sessions:             sessionManager,
		Settings:             SessionSettings{Retry: retryPolicy, Compaction: compactionSettingsOf(settingsManager, model)},
		ThinkingLevel:        thinkingLevel,
		// The builtin goal features are disabled by --no-tools,
		// --no-builtin-tools and the goal-feature setting (upstream always has the
		// extension host available; the setting is pier-only, D496).
		Goal:          options.NoTools == "" && len(activeTools) > 0 && settingsManager.GetGoalFeatureEnabled(),
		LoopScheduler: options.LoopScheduler,
		LoopMaxAge:    options.LoopMaxAge,
		// Automatic backgrounding of long tool calls (D538). A print-mode run keeps
		// it off too: there is no later turn to wake.
		BackgroundToolCalls:   options.BackgroundToolCalls,
		BackgroundOutputPath:  BackgroundToolOutputPath,
		ClaimBackgroundOutput: ClaimBackgroundToolOutput,
		Skills:                skillsResult.Skills,
		ContextFiles:          contextFiles,
		SkillDiagnostics:      skillsResult.Diagnostics,
		PromptDiagnostics:     promptTemplates.Diagnostics,
		SystemPrompt:          promptOverrides.SystemPrompt,
		AppendSystemPrompt:    promptOverrides.AppendSystemPrompt,
		PromptSourcePaths:     promptOverrides.SourcePaths,
		AgentDir:              agentDir,
		PromptSources:         &promptSources,
		Control: &AgentSessionControl{
			ModelRuntime: modelRuntime, Settings: settingsManager,
			Tools: controlTools, autoCompaction: true, autoRetry: true,
			PromptTemplates: promptTemplates.Templates,
		},
		ConvertToLlm: convertToLlmWithBlockImages,
		SessionID:    sessionID,
		// Reload treats modifier-only --tools lists as settings-derived defaults
		// and reapplies their changes as the settings change (upstream ddaa0a034).
		UsesDefaultTools:     (options.Tools == nil || toolModifiers) && options.NoTools == "",
		DefaultToolModifiers: defaultToolModifiers,
		AllowedToolNames:     allowedToolNames,
		ExcludedToolNames:    options.ExcludeTools,
		SteeringMode:         settingsManager.GetSteeringMode(),
		FollowUpMode:         settingsManager.GetFollowUpMode(),
		Transport:            settingsManager.GetTransport(),
		ThinkingBudgets:      thinkingBudgetsOf(settingsManager.GetThinkingBudgets()),
		BeforeFirstTurn:      options.BeforeFirstTurn,
		MaxRetryDelayMS:      &maxRetryDelay,
	})
	sessionForTools = session
	if err != nil {
		return nil, err
	}

	// Restore messages or record the initial model/thinking state so resume can
	// restore it.
	if hasExistingSession {
		session.Agent.SetMessages(existingSession.Messages)
		// D869: record the model chosen when the stored selection could not be
		// restored, so opening the session next time restores it without warning
		// again.
		if modelFallbackMessage != "" && model != nil {
			sessionManager.AppendModelChange(model.Provider, model.ID)
		}
		if !hasThinkingEntry {
			sessionManager.AppendThinkingLevelChange(thinkingLevel)
		}
	} else {
		if model != nil {
			sessionManager.AppendModelChange(model.Provider, model.ID)
		}
		sessionManager.AppendThinkingLevelChange(thinkingLevel)
	}

	session.streamFn = streamFn
	session.resources = resources
	session.Agent.OnResponse = func(response ai.ProviderResponse, model *ai.Model) {
		if warning := HandleBillingResponse(session, model, response); warning != "" {
			session.emit(&SessionEvent{Type: SessionWarning, Warning: warning})
		}
	}
	session.SetScopedModels(options.ScopedModels)
	// defaultsync (D151): a restored session would otherwise keep the model it
	// chose in an earlier run, leaving the settings default unreachable for it.
	// An explicit --model/--provider choice is the caller saying "this session,
	// this model", so the sync defers to it.
	var defaultSync DefaultSyncResult
	if options.Model == nil {
		defaultSync = session.SyncSessionModelToDefault(ctx, "session start")
		session.recordDefaultSync(defaultSync)
	} else {
		session.suspendDefaultSync()
	}
	session.CacheWarmer = cacheWarmer
	if cacheWarmer != nil {
		// Upstream wires the warmed usage entry into an entry_appended event.
		cacheWarmer.OnWarmed = func(entry *SessionEntry) {
			session.emit(&SessionEvent{Type: SessionEntryAppended, Entry: entry})
		}
	}

	session.modelFallbackMessage = modelFallbackMessage
	return &CreateAgentSessionResult{
		Session:              session,
		ModelFallbackMessage: modelFallbackMessage,
		DefaultSyncMessage:   defaultSync.Message,
		DefaultSyncWarning:   defaultSync.Warning,
	}, nil
}

// cacheWarmingStreamFn streams a refresh through the model runtime. pi v1.5.2
// core/sdk.ts:334 gives the warmer the runtime itself, so a refresh never
// restarts warming and ignores a session's StreamFn override.
func cacheWarmingStreamFn(runtime *ModelRuntime) func(*ai.Model, ai.TranscriptContext, *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
	return func(model *ai.Model, context ai.TranscriptContext, options *ai.SimpleStreamOptions) *ai.AssistantMessageEventStream {
		return runtime.StreamSimple(model, ai.Context{Messages: context.Messages}, &ai.ModelsSimpleStreamOptions{SimpleStreamOptions: *options})
	}
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func thinkingBudgetsOf(settings *SettingsThinkingBudgets) *ai.ThinkingBudgets {
	if settings == nil {
		return nil
	}
	budgets := &ai.ThinkingBudgets{}
	if settings.Minimal != nil {
		minimal := int(*settings.Minimal)
		budgets.Minimal = &minimal
	}
	if settings.Low != nil {
		low := int(*settings.Low)
		budgets.Low = &low
	}
	if settings.Medium != nil {
		medium := int(*settings.Medium)
		budgets.Medium = &medium
	}
	if settings.High != nil {
		high := int(*settings.High)
		budgets.High = &high
	}
	return budgets
}

func compactionSettingsOf(settingsManager *SettingsManager, model *ai.Model) CompactionSettings {
	resolved, err := settingsManager.GetCompactionSettings(model)
	if err != nil {
		return DefaultCompactionSettings
	}
	return CompactionSettings(resolved)
}

// hasImageBlocks reports whether any block is an image. It serves both
// assistant/user content lists and tool-result content.
func hasImageBlocks[L ~[]C, C any](blocks L) bool {
	for _, block := range blocks {
		switch image := any(block).(type) {
		case ai.ImageContent:
			return true
		case *ai.ImageContent:
			if image != nil {
				return true
			}
		}
	}
	return false
}

// filterImageBlocks replaces images with the disabled text and drops a
// placeholder whose preceding mapped block is also that placeholder, matching
// core/sdk.ts convertToLlmWithBlockImages' map-then-filter. It serves both
// user/assistant content lists and tool-result content.
func filterImageBlocks[L ~[]C, C any](blocks L, disabledText string) L {
	filtered := make(L, 0, len(blocks))
	previousWasDisabled := false
	for _, block := range blocks {
		switch typed := any(block).(type) {
		case ai.ImageContent:
			if !previousWasDisabled {
				filtered = append(filtered, any(ai.TextContent{Text: disabledText}).(C))
			}
			previousWasDisabled = true
		case *ai.ImageContent:
			if typed == nil {
				continue
			}
			if !previousWasDisabled {
				filtered = append(filtered, any(ai.TextContent{Text: disabledText}).(C))
			}
			previousWasDisabled = true
		case ai.TextContent:
			if typed.Text == disabledText && previousWasDisabled {
				continue
			}
			filtered = append(filtered, block)
			previousWasDisabled = typed.Text == disabledText
		case *ai.TextContent:
			if typed == nil {
				continue
			}
			if typed.Text == disabledText && previousWasDisabled {
				continue
			}
			filtered = append(filtered, block)
			previousWasDisabled = typed.Text == disabledText
		default:
			filtered = append(filtered, block)
			previousWasDisabled = false
		}
	}
	return filtered
}
