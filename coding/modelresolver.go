package coding

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dat267/pier/ai"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// Port of core/model-resolver.ts plus the thinking-level validation from
// core/defaults.ts and cli/args.ts.

// DefaultModelPerProvider maps each known provider to its default model id
// (upstream defaultModelPerProvider).
var DefaultModelPerProvider = map[ai.ProviderId]string{
	"amazon-bedrock":                "us.anthropic.claude-opus-5-5",
	"ant-ling":                      "Ling-3.1-flash",
	"anthropic":                     "claude-opus-5-5",
	"openai":                        "gpt-6.2-sol",
	"azure":                         "gpt-6.2-sol",
	"openai-codex":                  "gpt-6.2-sol",
	"radius":                        "deepseek-v4.1-flash",
	"nvidia":                        "nvidia/nemotron-3.5-super-vl-120b-a12b",
	"deepseek":                      "deepseek-v4-pro",
	"google":                        "gemini-4-argon",
	"google-vertex":                 "gemini-4-argon",
	"google-ai-ultra":               "gemini-4-hydrogen",
	"github-copilot":                "gpt-6.1-sol",
	"openrouter":                    "moonshotai/kimi-k2.7-code",
	"vercel-ai-gateway":             "zai/glm-5.3",
	"xai":                           "grok-4.7",
	"groq":                          "openai/gpt-oss-120b",
	"cerebras":                      "gpt-oss-120b",
	"zai":                           "glm-5.3",
	"zai-coding-cn":                 "glm-5.3",
	"mistral":                       "mistral-medium-latest",
	"minimax":                       "MiniMax-M3",
	"minimax-cn":                    "MiniMax-M3",
	"moonshotai":                    "kimi-k2.7-code",
	"moonshotai-cn":                 "kimi-k2.7-code",
	"huggingface":                   "moonshotai/Kimi-K2.7-Code",
	"fireworks":                     "accounts/fireworks/models/kimi-k3",
	"together":                      "moonshotai/Kimi-K3",
	"baseten":                       "zai-org/GLM-5.3",
	"opencode":                      "kimi-k3.1-pro",
	"opencode-go":                   "kimi-k3.1-pro",
	"kimi-coding":                   "kimi-for-coding",
	"meta":                          "muse-spark-1.3",
	"cloudflare-workers-ai":         "@cf/zai-org/glm-5.3",
	"cloudflare-ai-gateway":         "workers-ai/@cf/zai-org/glm-5.3",
	"qwen-token-plan":               "qwen3.8-max",
	"qwen-token-plan-cn":            "qwen3.8-max",
	"qwen-token-plan-individual":    "qwen3.8-max",
	"qwen-token-plan-individual-cn": "qwen3.8-max",
	"xiaomi":                        "mimo-v2.6-pro",
	"xiaomi-token-plan-cn":          "mimo-v2.6-pro",
	"xiaomi-token-plan-ams":         "mimo-v2.6-pro",
	"xiaomi-token-plan-sgp":         "mimo-v2.6-pro",
}

// IsValidThinkingLevel reports whether a string is a selectable thinking level.
func IsValidThinkingLevel(level string) bool {
	return slices.Contains(ThinkingLevelOptions, ai.ThinkingLevel(level))
}

// ScopedModel is one resolved model pattern.
type ScopedModel struct {
	Model *ai.Model
	// ThinkingLevel is set when the pattern carried one (e.g. "model:high").
	ThinkingLevel ai.ThinkingLevel
	HasThinking   bool
}

// modelRank reports a model's rank, with unset counting as 0.
func modelRank(model *ai.Model) int {
	if model.Rank == nil {
		return 0
	}
	return *model.Rank
}

// IsAlias reports whether a model id looks like an alias (no date suffix).
func IsAlias(id string) bool {
	if strings.HasSuffix(id, "-latest") {
		return true
	}
	// A date suffix is -YYYYMMDD.
	if len(id) >= 9 && id[len(id)-9] == '-' {
		digits := id[len(id)-8:]
		allDigits := true
		for _, char := range digits {
			if char < '0' || char > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return false
		}
	}
	return true
}

// ModelReferenceRequest is one model reference to resolve
// (upstream ModelReferenceRequest).
type ModelReferenceRequest struct {
	// Text is a bare model id or `provider/id`, optionally `:<thinking>`.
	Text string
	// Provider restricts the pool to one provider.
	Provider string
	// ThinkingSuffix is "none", "strict" or "lenient".
	ThinkingSuffix string
	// Fuzzy matches id and name substrings when no exact match exists.
	Fuzzy bool
}

// ModelReferenceTarget is set on a not-found result when a provider is known,
// for building a custom model id.
type ModelReferenceTarget struct {
	Provider       string
	ProviderModels []*ai.Model
	// ModelText is the text after the provider prefix, including any suffix.
	ModelText string
	// ModelID is ModelText without a valid thinking suffix.
	ModelID       string
	ThinkingLevel ai.ThinkingLevel
	HasThinking   bool
}

// ModelReferenceResult is a resolution result (upstream ModelReferenceResult).
type ModelReferenceResult struct {
	Status        string // "resolved" | "ambiguous" | "not-found"
	Model         *ai.Model
	ThinkingLevel ai.ThinkingLevel
	HasThinking   bool
	Warning       string
	Candidates    []*ai.Model
	UsableCount   int
	Target        *ModelReferenceTarget
}

const (
	thinkingSuffixNone    = "none"
	thinkingSuffixStrict  = "strict"
	thinkingSuffixLenient = "lenient"
)

func splitThinkingSuffix(text string) (string, ai.ThinkingLevel, bool) {
	before, after, ok := strings.CutLast(text, ":")
	if !ok {
		return "", "", false
	}
	suffix := after
	if !IsValidThinkingLevel(suffix) {
		return "", "", false
	}
	return before, suffix, true
}

func splitProviderPrefix(text string, models []*ai.Model) (string, string, bool) {
	// Provider ids may contain "/" themselves (URL-derived ids), so match the
	// known ids longest first (pi v1.5.0 model-resolver.ts).
	lowerText := ai.JSLower(text)
	bestProvider, bestModel := "", ""
	bestRaw := -1
	for _, model := range models {
		prefix := ai.JSLower(ai.JSTrim(model.Provider))
		// The reference compares the RAW provider length (model-resolver.ts:136,
		// `best.provider.length >= provider.length`), not the trimmed prefix.
		// D752.
		raw := ai.JSLength(model.Provider)
		if prefix == "" || raw <= bestRaw {
			continue
		}
		slashIndex := strings.Index(lowerText[min(len(prefix), len(lowerText)):], "/")
		if slashIndex == -1 {
			continue
		}
		slashIndex += min(len(prefix), len(lowerText))
		if ai.JSTrim(lowerText[:slashIndex]) != prefix {
			continue
		}
		modelText := ai.JSTrim(text[slashIndex+1:])
		if modelText == "" {
			continue
		}
		bestProvider, bestModel, bestRaw = model.Provider, modelText, raw
	}
	if bestProvider == "" {
		return "", "", false
	}
	return bestProvider, bestModel, true
}

// ResolveModelReference resolves one reference. usable only breaks ties between
// providers, so a unique match resolves even without credentials (`--api-key`
// first-time setup).
func ResolveModelReference(request ModelReferenceRequest, models []*ai.Model, usable func(string) bool) ModelReferenceResult {
	text := ai.JSTrim(request.Text)
	if text == "" {
		return ModelReferenceResult{Status: "not-found"}
	}
	constraint := ai.JSLower(request.Provider)
	pool := models
	if constraint != "" {
		pool = nil
		for _, model := range models {
			if ai.JSLower(model.Provider) == constraint {
				pool = append(pool, model)
			}
		}
	}
	result := resolveReferenceText(text, request, pool, usable)
	if result.Status != "not-found" {
		return result
	}

	provider, modelText, splitOK := splitProviderPrefix(text, pool)
	var anchor *ai.Model
	if constraint != "" {
		if len(pool) > 0 {
			anchor = pool[0]
		}
	} else if splitOK {
		for _, model := range pool {
			if model.Provider == provider {
				anchor = model
				break
			}
		}
	}
	if anchor == nil {
		return result
	}
	if !splitOK {
		modelText = text
	}
	target := &ModelReferenceTarget{Provider: anchor.Provider, ModelText: modelText, ModelID: modelText}
	for _, model := range pool {
		if model.Provider == anchor.Provider {
			target.ProviderModels = append(target.ProviderModels, model)
		}
	}
	if request.ThinkingSuffix != thinkingSuffixNone {
		if base, level, ok := splitThinkingSuffix(modelText); ok {
			target.ModelID = base
			target.ThinkingLevel = level
			target.HasThinking = true
		}
	}
	return ModelReferenceResult{Status: "not-found", Target: target}
}

// FindExactModelReferenceMatch finds a model by bare id or canonical
// provider/model reference; ambiguous bare ids are rejected and no thinking
// suffix is parsed.
func FindExactModelReferenceMatch(modelReference string, models []*ai.Model) *ai.Model {
	result := ResolveModelReference(ModelReferenceRequest{Text: modelReference, ThinkingSuffix: thinkingSuffixNone}, models, func(string) bool { return true })
	if result.Status == "resolved" {
		return result.Model
	}
	return nil
}

func resolveReferenceText(text string, request ModelReferenceRequest, pool []*ai.Model, usable func(string) bool) ModelReferenceResult {
	if reference, ok := selectReference(text, pool, request.Fuzzy, usable); ok {
		return reference
	}
	if request.Fuzzy {
		if fuzzy, ok := selectFuzzy(fuzzyMatches(text, pool), usable); ok {
			return fuzzy
		}
	}
	if request.ThinkingSuffix == thinkingSuffixNone {
		return ModelReferenceResult{Status: "not-found"}
	}
	if base, level, ok := splitThinkingSuffix(text); ok {
		inner := resolveReferenceText(base, request, pool, usable)
		if inner.Status == "not-found" {
			return inner
		}
		if inner.Warning != "" {
			inner.ThinkingLevel, inner.HasThinking = "", false
		} else {
			inner.ThinkingLevel, inner.HasThinking = level, true
		}
		return inner
	}
	// Keep an invalid suffix as part of the id and fail, rather than resolve a
	// different model.
	if request.ThinkingSuffix == thinkingSuffixStrict {
		return ModelReferenceResult{Status: "not-found"}
	}
	before, after, ok := strings.CutLast(text, ":")
	if !ok {
		return ModelReferenceResult{Status: "not-found"}
	}
	suffix := after
	inner := resolveReferenceText(before, request, pool, usable)
	if inner.Status == "not-found" {
		return inner
	}
	inner.ThinkingLevel, inner.HasThinking = "", false
	inner.Warning = fmt.Sprintf("Invalid thinking level \"%s\" in pattern \"%s\". Using default instead.", suffix, text)
	return inner
}

// selectReference: `provider/rest` is only a hint. The named provider wins when
// usable, since that is what the syntax usually means; otherwise a sole usable
// raw match wins. An unusable named match is still preferred over unusable raw
// matches, so `--api-key` can set up the named provider.
func selectReference(text string, pool []*ai.Model, fuzzy bool, usable func(string) bool) (ModelReferenceResult, bool) {
	lowerText := ai.JSLower(text)
	var raw []*ai.Model
	for _, model := range pool {
		if ai.JSLower(model.ID) == lowerText {
			raw = append(raw, model)
		}
	}
	namedProvider, modelText, splitOK := splitProviderPrefix(text, pool)
	var named *ai.Model
	if splitOK {
		var providerModels []*ai.Model
		for _, model := range pool {
			if model.Provider == namedProvider {
				providerModels = append(providerModels, model)
			}
		}
		lowerModelText := ai.JSLower(modelText)
		for _, model := range providerModels {
			if ai.JSLower(model.ID) == lowerModelText {
				named = model
				break
			}
		}
		if named == nil {
			for _, model := range raw {
				if model.Provider == namedProvider {
					named = model
					break
				}
			}
		}
		if named == nil && fuzzy {
			named = bestFuzzyMatch(fuzzyMatches(modelText, providerModels))
		}
	}

	var others []*ai.Model
	for _, model := range raw {
		if model != named {
			others = append(others, model)
		}
	}
	candidates := others
	if named != nil {
		candidates = append([]*ai.Model{named}, others...)
	}
	if len(candidates) == 0 {
		return ModelReferenceResult{}, false
	}
	if providerSetSize(candidates) == 1 {
		return resolvesTo(candidates[0]), true
	}
	if named != nil && usable(named.Provider) {
		return resolvesTo(named), true
	}
	var usableOthers []*ai.Model
	for _, model := range others {
		if usable(model.Provider) {
			usableOthers = append(usableOthers, model)
		}
	}
	if len(usableOthers) == 1 {
		return resolvesTo(usableOthers[0]), true
	}
	if len(usableOthers) == 0 && named != nil {
		return resolvesTo(named), true
	}
	return ModelReferenceResult{Status: "ambiguous", Candidates: candidates, UsableCount: len(usableOthers)}, true
}

func fuzzyMatches(text string, models []*ai.Model) []*ai.Model {
	lowerText := ai.JSLower(text)
	var matches []*ai.Model
	for _, model := range models {
		if strings.Contains(ai.JSLower(model.ID), lowerText) ||
			(model.Name != "" && strings.Contains(ai.JSLower(model.Name), lowerText)) {
			matches = append(matches, model)
		}
	}
	return matches
}

func selectFuzzy(matches []*ai.Model, usable func(string) bool) (ModelReferenceResult, bool) {
	if len(matches) == 0 {
		return ModelReferenceResult{}, false
	}
	multipleProviders := providerSetSize(matches) > 1
	var usableMatches []*ai.Model
	if multipleProviders {
		for _, model := range matches {
			if usable(model.Provider) {
				usableMatches = append(usableMatches, model)
			}
		}
	}
	pool := matches
	if len(usableMatches) > 0 {
		pool = usableMatches
	}
	best := bestFuzzyMatch(pool)
	if best == nil {
		return ModelReferenceResult{}, false
	}
	var tied []*ai.Model
	for _, model := range pool {
		if model.ID == best.ID {
			tied = append(tied, model)
		}
	}
	if providerSetSize(tied) == 1 {
		return resolvesTo(best), true
	}
	usableCount := 0
	if len(usableMatches) > 0 {
		usableCount = len(tied)
	}
	return ModelReferenceResult{Status: "ambiguous", Candidates: tied, UsableCount: usableCount}, true
}

// bestFuzzyMatch prefers the lowest provider rank, then aliases over dated
// versions, then the latest (pi v1.10.0 93b64ba7f, bestFuzzyMatch). The rank
// keeps a fuzzy --model lookup from picking a secondary entry such as a
// llama.cpp draft model over the preset that uses it.
func bestFuzzyMatch(matches []*ai.Model) *ai.Model {
	if len(matches) == 0 {
		return nil
	}
	lowestRank := modelRank(matches[0])
	for _, model := range matches[1:] {
		if rank := modelRank(model); rank < lowestRank {
			lowestRank = rank
		}
	}
	var ranked []*ai.Model
	var aliases []*ai.Model
	for _, model := range matches {
		if modelRank(model) != lowestRank {
			continue
		}
		ranked = append(ranked, model)
		if IsAlias(model.ID) {
			aliases = append(aliases, model)
		}
	}
	pool := ranked
	if len(aliases) > 0 {
		pool = aliases
	}
	sorted := append([]*ai.Model{}, pool...)
	// D257: use root collation, like the file listing, rather than byte
	// order or the host locale (Swedish sorts model-ä after model-z).
	collator := collate.New(language.Und)
	sort.SliceStable(sorted, func(i, j int) bool { return collator.CompareString(sorted[i].ID, sorted[j].ID) > 0 })
	return sorted[0]
}

func providerSetSize(models []*ai.Model) int {
	set := map[string]struct{}{}
	for _, model := range models {
		set[model.Provider] = struct{}{}
	}
	return len(set)
}

func resolvesTo(model *ai.Model) ModelReferenceResult {
	return ModelReferenceResult{Status: "resolved", Model: model}
}

// buildFallbackModel clones a provider's default model under a custom id.
func buildFallbackModel(providerModels []*ai.Model, modelID string) *ai.Model {
	if len(providerModels) == 0 {
		return nil
	}
	baseModel := providerModels[0]
	if defaultID := DefaultModelPerProvider[baseModel.Provider]; defaultID != "" {
		for _, model := range providerModels {
			if model.ID == defaultID {
				baseModel = model
				break
			}
		}
	}
	cloned := *baseModel
	cloned.ID = modelID
	cloned.Name = modelID
	return &cloned
}

// ModelScopeDiagnostic is one scope warning.
type ModelScopeDiagnostic struct {
	Type    string // "warning"
	Code    string // "no-match" | "invalid-thinking-level"
	Message string
	Pattern string
}

// ResolveModelScopeResult is the scope resolution result.
type ResolveModelScopeResult struct {
	ScopedModels []ScopedModel
	Diagnostics  []ModelScopeDiagnostic
}

// ResolveModelScopeFromModels resolves model patterns over a model list.
func ResolveModelScopeFromModels(patterns []string, models []*ai.Model) ResolveModelScopeResult {
	var scopedModels []ScopedModel
	var diagnostics []ModelScopeDiagnostic
	add := func(model *ai.Model, thinking ai.ThinkingLevel, hasThinking bool) {
		for _, scoped := range scopedModels {
			if ai.ModelsAreEqual(scoped.Model, model) {
				return
			}
		}
		scopedModels = append(scopedModels, ScopedModel{Model: model, ThinkingLevel: thinking, HasThinking: hasThinking})
	}
	noMatch := func(pattern string) {
		diagnostics = append(diagnostics, ModelScopeDiagnostic{
			Type: "warning", Code: "no-match", Message: fmt.Sprintf("No models match pattern \"%s\"", pattern), Pattern: pattern,
		})
	}
	ambiguous := func(pattern string, candidates []*ai.Model) {
		set := map[string]struct{}{}
		for _, model := range candidates {
			set[model.Provider] = struct{}{}
		}
		var providers []string
		for provider := range set {
			providers = append(providers, provider)
		}
		// D257: localeCompare order, as upstream sorts with a.localeCompare(b).
		sort.SliceStable(providers, func(i, j int) bool { return CompareRootCollation(providers[i], providers[j]) < 0 })
		diagnostics = append(diagnostics, ModelScopeDiagnostic{
			Type: "warning", Code: "ambiguous", Pattern: pattern,
			Message: fmt.Sprintf("Pattern \"%s\" matches several providers: %s. Use provider/id to choose one.", pattern, strings.Join(providers, ", ")),
		})
	}

	for _, pattern := range patterns {
		// Check if pattern contains glob characters.
		if strings.ContainsAny(pattern, "*?[") {
			// Extract an optional thinking level suffix (e.g. "provider/*:high").
			globPattern := pattern
			var thinkingLevel ai.ThinkingLevel
			hasThinking := false
			if base, level, ok := splitThinkingSuffix(pattern); ok {
				globPattern = base
				thinkingLevel = level
				hasThinking = true
			}

			// Ids such as `bracketed-model[1m]` are not globs.
			exact := ResolveModelReference(ModelReferenceRequest{Text: globPattern, ThinkingSuffix: thinkingSuffixNone}, models, func(string) bool { return true })
			var matches []*ai.Model
			switch exact.Status {
			case "resolved":
				matches = []*ai.Model{exact.Model}
			case "ambiguous":
				matches = exact.Candidates
				ambiguous(pattern, matches)
			default:
				// Match against "provider/modelId" format OR just model ID.
				for _, model := range models {
					if MatchGlob(globPattern, model.Provider+"/"+model.ID, true) || MatchGlob(globPattern, model.ID, true) {
						matches = append(matches, model)
					}
				}
			}
			if len(matches) == 0 {
				noMatch(pattern)
			}
			for _, model := range matches {
				add(model, thinkingLevel, hasThinking)
			}
			continue
		}

		result := ResolveModelReference(ModelReferenceRequest{Text: pattern, ThinkingSuffix: thinkingSuffixLenient, Fuzzy: true}, models, func(string) bool { return true })
		if result.Status == "not-found" {
			noMatch(pattern)
			continue
		}
		if result.Warning != "" {
			diagnostics = append(diagnostics, ModelScopeDiagnostic{
				Type: "warning", Code: "invalid-thinking-level", Message: result.Warning, Pattern: pattern,
			})
		}
		matches := result.Candidates
		if result.Status == "resolved" {
			matches = []*ai.Model{result.Model}
		} else {
			ambiguous(pattern, result.Candidates)
		}
		for _, model := range matches {
			add(model, result.ThinkingLevel, result.HasThinking)
		}
	}
	return ResolveModelScopeResult{ScopedModels: scopedModels, Diagnostics: diagnostics}
}

// ResolveCliModelResult is the CLI model resolution result.
type ResolveCliModelResult struct {
	Model         *ai.Model
	ThinkingLevel ai.ThinkingLevel
	HasThinking   bool
	Warning       string
	// Error is a CLI-facing error; when set the model is nil.
	Error string
}

// ResolveCliModelOptions configure ResolveCliModel.
type ResolveCliModelOptions struct {
	CLIProvider    string
	CLIModel       string
	CLIThinking    ai.ThinkingLevel
	HasCLIThinking bool
	// InlineAPIKey is set when --api-key was supplied for the selected provider;
	// stored credentials must not choose the provider then.
	InlineAPIKey bool
	ModelRuntime ModelRuntimeSource
}

// ResolveCliModel resolves a single model from CLI flags.
func ResolveCliModel(options ResolveCliModelOptions) ResolveCliModelResult {
	cliProvider := options.CLIProvider
	cliModel := options.CLIModel
	modelRuntime := options.ModelRuntime

	if cliModel == "" {
		return ResolveCliModelResult{}
	}

	// Important: use *all* models here, not just models with pre-configured auth.
	// This allows "--api-key" to be used for first-time setup.
	models := modelRuntime.GetModels("")
	if len(models) == 0 {
		return ResolveCliModelResult{Error: "No models available. Check your installation or add models to models.json."}
	}

	provider := ""
	if cliProvider != "" {
		for _, model := range models {
			if ai.JSLower(model.Provider) == ai.JSLower(cliProvider) {
				provider = model.Provider
				break
			}
		}
		if provider == "" {
			return ResolveCliModelResult{Error: fmt.Sprintf("Unknown provider \"%s\". Use --list-models to see available providers/models.", cliProvider)}
		}
	}

	usable := func(providerID string) bool { return modelRuntime.HasConfiguredAuth(providerID) }
	if options.InlineAPIKey {
		// An inline key goes to whichever provider is selected, so stored
		// credentials must not choose it.
		usable = func(string) bool { return false }
	}
	result := ResolveModelReference(ModelReferenceRequest{
		Text: cliModel, Provider: provider, ThinkingSuffix: thinkingSuffixStrict, Fuzzy: true,
	}, models, usable)
	if result.Status == "resolved" {
		return ResolveCliModelResult{
			Model: result.Model, ThinkingLevel: result.ThinkingLevel, HasThinking: result.HasThinking, Warning: result.Warning,
		}
	}
	if result.Status == "ambiguous" {
		var described []string
		for _, model := range result.Candidates {
			described = append(described, model.Provider+"/"+model.ID)
		}
		// D257: localeCompare order, as upstream sorts with a.localeCompare(b).
		sort.SliceStable(described, func(i, j int) bool { return CompareRootCollation(described[i], described[j]) < 0 })
		var authHint string
		switch {
		case options.InlineAPIKey:
			authHint = "--api-key does not choose a provider."
		case result.UsableCount == 0:
			authHint = "No matching provider is authenticated."
		default:
			authHint = "More than one matching provider is authenticated."
		}
		return ResolveCliModelResult{Error: fmt.Sprintf(
			"Model \"%s\" is ambiguous across providers: %s. %s Use --provider or provider/model.",
			cliModel, strings.Join(described, ", "), authHint)}
	}

	target := result.Target
	if target == nil {
		return ResolveCliModelResult{Error: fmt.Sprintf("Model \"%s\" not found. Use --list-models to see available models.", cliModel)}
	}

	// Use the thinking level suffix only when --thinking is not explicitly
	// provided; otherwise it stays part of the custom model id.
	modelID := target.ModelText
	fallbackThinking := target.ThinkingLevel
	hasFallbackThinking := target.HasThinking
	if !options.HasCLIThinking {
		modelID = target.ModelID
	} else {
		fallbackThinking = ""
		hasFallbackThinking = false
	}
	fallbackModel := buildFallbackModel(target.ProviderModels, modelID)
	requestedThinking := options.CLIThinking
	if !options.HasCLIThinking {
		requestedThinking = fallbackThinking
	}
	model := fallbackModel
	if requestedThinking != "" && requestedThinking != ai.ThinkOff {
		cloned := *fallbackModel
		cloned.Reasoning = true
		model = &cloned
	}
	return ResolveCliModelResult{
		Model: model, ThinkingLevel: fallbackThinking, HasThinking: hasFallbackThinking,
		Warning: fmt.Sprintf("Model \"%s\" not found for provider \"%s\". Using custom model id.", modelID, target.Provider),
	}
}

// InitialModelResult is the initial model selection.
//
// Upstream prints a CLI error and exits the process when the explicit
// --provider/--model pair cannot be resolved; the Go port reports it in Error
// so the caller decides (library code must not exit).
type InitialModelResult struct {
	Model           *ai.Model
	ThinkingLevel   ai.ThinkingLevel
	Error           string
	FallbackMessage string
}

// FindInitialModelOptions configure FindInitialModel.
type FindInitialModelOptions struct {
	CLIProvider          string
	CLIModel             string
	ScopedModels         []ScopedModel
	IsContinuing         bool
	SessionModel         *ModelRouteSelection
	DefaultProvider      string
	DefaultModelID       string
	DefaultThinkingLevel ai.ThinkingLevel
	HasDefaultThinking   bool
	ModelThinkingLevels  map[string]ai.ThinkingLevel
	ModelRuntime         ModelRuntimeSource
}

// FindProviderDefault takes a provider's in-memory account recommendation and
// falls back to the built-in provider default. A recommendation may name a
// model the credential does not allow, and a failed getter counts as absent.
func FindProviderDefault(runtime ModelRuntimeSource, provider string, models []*ai.Model) *ai.Model {
	var recommended string
	if runtime != nil {
		if p := runtime.GetProvider(provider); p != nil && p.GetDefaultModelID != nil {
			func() {
				defer func() { _ = recover() }()
				recommended = p.GetDefaultModelID()
			}()
		}
	}
	if recommended != "" {
		for _, model := range models {
			if model != nil && model.ID == recommended {
				return model
			}
		}
	}
	if defaultID, ok := DefaultModelPerProvider[ai.ProviderId(provider)]; ok {
		for _, model := range models {
			if model != nil && model.ID == defaultID {
				return model
			}
		}
	}
	return nil
}

// FindInitialModel picks the initial model with upstream's priority order.
func FindInitialModel(options FindInitialModelOptions) InitialModelResult {
	var model *ai.Model
	thinkingLevel := DefaultThinkingLevel

	if options.CLIProvider != "" && options.CLIModel != "" {
		resolved := ResolveCliModel(ResolveCliModelOptions{
			CLIProvider:  options.CLIProvider,
			CLIModel:     options.CLIModel,
			ModelRuntime: options.ModelRuntime,
		})
		if resolved.Error != "" {
			return InitialModelResult{Error: resolved.Error, ThinkingLevel: DefaultThinkingLevel}
		}
		if resolved.Model != nil {
			return InitialModelResult{Model: resolved.Model, ThinkingLevel: DefaultThinkingLevel}
		}
	}

	if len(options.ScopedModels) > 0 && !options.IsContinuing {
		scoped := options.ScopedModels[0]
		perModel, hasPerModel := options.ModelThinkingLevels[scoped.Model.Provider+"/"+scoped.Model.ID]
		switch {
		case scoped.HasThinking:
			thinkingLevel = scoped.ThinkingLevel
		case hasPerModel:
			thinkingLevel = perModel
		case options.HasDefaultThinking:
			thinkingLevel = options.DefaultThinkingLevel
		default:
			thinkingLevel = DefaultThinkingLevel
		}
		return InitialModelResult{Model: scoped.Model, ThinkingLevel: thinkingLevel}
	}

	// Only dynamic recommendations need an authenticated catalog, possibly
	// before the provider has any cached models. Share one deadline and one
	// attempt per provider across restoration, saved preferences and automatic
	// selection (pi v1.11.0 1fdd6b30f model-resolver.ts).
	pending := map[string]string{}
	var pendingOrder []string
	if _, offline := os.LookupEnv("PI_OFFLINE"); !offline {
		for _, provider := range options.ModelRuntime.GetProviders() {
			if provider == nil || provider.GetDefaultModelID == nil || provider.RefreshModels == nil {
				continue
			}
			if !options.ModelRuntime.HasConfiguredAuth(provider.ID) {
				continue
			}
			if _, exists := pending[provider.ID]; exists {
				continue
			}
			pending[provider.ID] = provider.Name
			pendingOrder = append(pendingOrder, provider.ID)
		}
	}
	var warnings []string
	var discoverCtx context.Context
	var discoverCancel context.CancelFunc
	defer func() {
		if discoverCancel != nil {
			discoverCancel()
		}
	}()
	discover := func(id string) {
		name, ok := pending[id]
		if !ok {
			return
		}
		if discoverCtx != nil && discoverCtx.Err() != nil {
			return
		}
		delete(pending, id)
		if discoverCtx == nil {
			discoverCtx, discoverCancel = context.WithTimeout(context.Background(), 5*time.Second)
		}
		result, err := options.ModelRuntime.Refresh(discoverCtx, &ModelsRefreshCallOptions{Providers: []string{id}})
		if result.Aborted {
			warnings = append(warnings, "The "+name+" model catalog refresh timed out.")
		} else if _, failed := result.Errors[id]; failed || err != nil {
			warnings = append(warnings, "Could not refresh the "+name+" model catalog.")
		}
	}
	restore := func(provider, id string) *ai.Model {
		if !options.ModelRuntime.HasConfiguredAuth(provider) {
			return nil
		}
		cached := options.ModelRuntime.GetModel(provider, id)
		if cached != nil {
			return cached
		}
		if _, isPending := pending[provider]; !isPending {
			return nil
		}
		discover(provider)
		for _, entry := range options.ModelRuntime.GetAvailableSnapshot() {
			if entry != nil && entry.Provider == provider && entry.ID == id {
				return entry
			}
		}
		return nil
	}

	if previous := options.SessionModel; previous != nil {
		model = restore(previous.Provider, previous.ModelID)
		if model == nil {
			warnings = append(warnings, fmt.Sprintf("Could not restore model %s/%s.", previous.Provider, previous.ModelID))
		}
	}
	if model == nil && options.DefaultProvider != "" && options.DefaultModelID != "" {
		model = restore(options.DefaultProvider, options.DefaultModelID)
	}

	if model == nil {
		availableModels := options.ModelRuntime.GetAvailableSnapshot()
		byProvider := map[string][]*ai.Model{}
		var catalogOrder []string
		for _, candidate := range availableModels {
			if candidate == nil {
				continue
			}
			if _, seen := byProvider[candidate.Provider]; !seen {
				catalogOrder = append(catalogOrder, candidate.Provider)
			}
			byProvider[candidate.Provider] = append(byProvider[candidate.Provider], candidate)
		}
		providers := make([]string, 0, len(DefaultProviderOrder)+len(catalogOrder)+len(pendingOrder))
		seen := map[string]bool{}
		appendProvider := func(id string) {
			if id == "" || seen[id] {
				return
			}
			seen[id] = true
			providers = append(providers, id)
		}
		for _, providerID := range DefaultProviderOrder {
			appendProvider(string(providerID))
		}
		for _, id := range catalogOrder {
			appendProvider(id)
		}
		for _, id := range pendingOrder {
			appendProvider(id)
		}
		for _, providerID := range providers {
			models := byProvider[providerID]
			if _, isPending := pending[providerID]; isPending {
				discover(providerID)
				models = nil
				for _, entry := range options.ModelRuntime.GetAvailableSnapshot() {
					if entry != nil && entry.Provider == providerID {
						models = append(models, entry)
					}
				}
			}
			if len(models) == 0 {
				continue
			}
			if found := FindProviderDefault(options.ModelRuntime, providerID, models); found != nil {
				model = found
				break
			}
		}
		if model == nil {
			if available := options.ModelRuntime.GetAvailableSnapshot(); len(available) > 0 {
				model = available[0]
			}
		}
	}

	thinkingLevel = DefaultThinkingLevel
	if model != nil {
		if perModel, ok := options.ModelThinkingLevels[model.Provider+"/"+model.ID]; ok {
			thinkingLevel = perModel
		} else if options.HasDefaultThinking {
			thinkingLevel = options.DefaultThinkingLevel
		}
	} else if options.HasDefaultThinking {
		thinkingLevel = options.DefaultThinkingLevel
	}
	return InitialModelResult{
		Model:           model,
		ThinkingLevel:   thinkingLevel,
		FallbackMessage: strings.Join(warnings, " "),
	}
}

// DefaultProviderOrder is the order built-in providers are considered for
// defaults. Upstream iterates the object keys of defaultModelPerProvider
// (insertion order); Go maps have no order, so the declaration order is kept
// explicitly. Custom providers follow in catalog order (1b602e5b5).
var DefaultProviderOrder = []ai.ProviderId{
	"amazon-bedrock", "ant-ling", "anthropic", "openai", "azure", "openai-codex",
	"radius", "nvidia", "deepseek", "google", "google-vertex", "google-ai-ultra", "github-copilot",
	"openrouter",
	"vercel-ai-gateway", "xai", "groq", "cerebras", "zai", "zai-coding-cn", "mistral", "minimax",
	"minimax-cn", "moonshotai", "moonshotai-cn", "huggingface", "fireworks", "together", "baseten",
	"opencode", "opencode-go", "kimi-coding", "meta", "cloudflare-workers-ai", "cloudflare-ai-gateway",
	"qwen-token-plan", "qwen-token-plan-cn", "qwen-token-plan-individual",
	"qwen-token-plan-individual-cn", "xiaomi",
	"xiaomi-token-plan-cn", "xiaomi-token-plan-ams", "xiaomi-token-plan-sgp",
}

// ModelRuntimeSource is the model-runtime surface the resolver needs (the Go
// subset of upstream ModelRuntime, satisfied by *ModelRuntime).
type ModelRuntimeSource interface {
	GetModels(providerID string) []*ai.Model
	GetModel(providerID, modelID string) *ai.Model
	GetProvider(providerID string) *ai.Provider
	GetProviders() []*ai.Provider
	GetAvailable(ctx context.Context, providerID string) ([]*ai.Model, error)
	GetAvailableSnapshot() []*ai.Model
	HasConfiguredAuth(providerID string) bool
	Refresh(ctx context.Context, options *ModelsRefreshCallOptions) (ai.ModelsRefreshResult, error)
}

// ResolveModelScopeWithDiagnostics resolves patterns against the runtime.
func ResolveModelScopeWithDiagnostics(ctx context.Context, patterns []string, runtime ModelRuntimeSource) (ResolveModelScopeResult, error) {
	models, err := runtime.GetAvailable(ctx, "")
	if err != nil {
		return ResolveModelScopeResult{}, err
	}
	return ResolveModelScopeFromModels(patterns, models), nil
}
