package ai

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Port of api/anthropic-messages.ts: wire types, request construction
// (buildParams), and helpers. Streaming/SSE lands with the HTTP client port.

// AnthropicEffort is an adaptive-thinking effort level.
type AnthropicEffort = string

const (
	AnthropicEffortLow    AnthropicEffort = "low"
	AnthropicEffortMedium AnthropicEffort = "medium"
	AnthropicEffortHigh   AnthropicEffort = "high"

	AnthropicEffortMax AnthropicEffort = "max"
)

// AnthropicThinkingDisplay controls how thinking content is returned.
type AnthropicThinkingDisplay = string

const (
	ThinkingDisplaySummarized AnthropicThinkingDisplay = "summarized"
)

// AnthropicOptions extends StreamOptions for the anthropic-messages API.
type AnthropicOptions struct {
	StreamOptions
	// ThinkingEnabled enables extended thinking.
	ThinkingEnabled *bool
	// ThinkingBudgetTokens is the token budget for extended thinking
	// (older models only). Default: 1024 when ThinkingEnabled and unset.
	ThinkingBudgetTokens *int
	// Effort is the adaptive-thinking effort level. effortSet marks an
	// explicitly assigned empty effort (from a thinkingLevelMap entry, D617),
	// which `?? "high"` keeps while an omitted effort defaults to "high".
	Effort    AnthropicEffort
	effortSet bool
	// ThinkingDisplay: "summarized" (default) or "omitted".
	ThinkingDisplay AnthropicThinkingDisplay
	// InterleavedThinking requests the interleaved thinking beta for
	// non-adaptive models. Default: true.
	InterleavedThinking *bool
	// ToolChoice: "auto" | "any" | "none" | {"type":"tool","name":...}.
	ToolChoice json.RawMessage
	// Client is a pre-built client hook (unused in the Go port until the
	// HTTP layer lands; reserved for SDK-compatible injection).
	// ClaudeCodeToolNames sends tools under Claude Code's names (`read` as
	// `Read`) when the request carries an OAuth token, and maps the reply's
	// tool calls back. Default: true. The Claude Code identity line and OAuth
	// headers are unaffected (pi v1.10.0 4377bdf8c).
	ClaudeCodeToolNames *bool
}

// anthropicClaudeCodeToolNames reports whether a request renames tools to
// Claude Code's: only with an OAuth token, and unless the request turns it off
// (pi v1.10.0 4377bdf8c).
// anthropicActiveEffort implements `options?.effort ?? "high"`.
func anthropicActiveEffort(options *AnthropicOptions) AnthropicEffort {
	if options != nil && (options.effortSet || options.Effort != "") {
		return options.Effort
	}
	return AnthropicEffortHigh
}

func anthropicClaudeCodeToolNames(isOAuthToken bool, options *AnthropicOptions) bool {
	if !isOAuthToken {
		return false
	}
	return options == nil || options.ClaudeCodeToolNames == nil || *options.ClaudeCodeToolNames
}

// AnthropicCacheControl is Anthropic's cache_control marker.
type AnthropicCacheControl struct {
	Type string  `json:"type"` // "ephemeral"
	TTL  *string `json:"ttl,omitempty"`
}

// ResolveCacheRetention defaults to "short" and honors PI_CACHE_RETENTION
// for backward compatibility (port of resolveCacheRetention).
func ResolveCacheRetention(cacheRetention CacheRetention, env ProviderEnv) CacheRetention {
	if cacheRetention != "" {
		return cacheRetention
	}
	if v, ok := GetProviderEnvValue("PI_CACHE_RETENTION", env); ok && v == "long" {
		return CacheRetentionLong
	}
	return CacheRetentionShort
}

// GetCacheControl resolves the retention preference and cache_control marker.
func GetCacheControl(model *Model, cacheRetention CacheRetention, env ProviderEnv) (retention CacheRetention, cacheControl *AnthropicCacheControl) {
	retention = ResolveCacheRetention(cacheRetention, env)
	if retention == CacheRetentionNone {
		return retention, nil
	}
	if retention == CacheRetentionLong && GetAnthropicCompat(model).SupportsLongCacheRetention {
		ttl := "1h"
		return retention, &AnthropicCacheControl{Type: "ephemeral", TTL: &ttl}
	}
	return retention, &AnthropicCacheControl{Type: "ephemeral"}
}

// Stealth mode: mimic Claude Code's tool naming exactly.

const claudeCodeVersion = "2.1.322"

var claudeCodeTools = []string{
	"Read", "Write", "Edit", "Bash", "Grep", "Glob", "AskUserQuestion",
	"EnterPlanMode", "ExitPlanMode", "KillShell", "NotebookEdit", "Skill",
	"Task", "TaskOutput", "TodoWrite", "WebFetch", "WebSearch",
}

var ccToolLookup = func() map[string]string {
	m := map[string]string{}
	for _, t := range claudeCodeTools {
		m[strings.ToLower(t)] = t
	}
	return m
}()

// toClaudeCodeName converts a tool name to CC canonical casing when it
// matches case-insensitively.
func toClaudeCodeName(name string) string {
	if canonical, ok := ccToolLookup[JSLower(name)]; ok {
		return canonical
	}
	return name
}

func fromClaudeCodeName(name string, tools []Tool) string {
	if len(tools) > 0 {
		// JavaScript's toLowerCase: U+0130 becomes "i" + U+0307, so a tool named
		// with it must not fold onto the plain-ASCII spelling (D750).
		lower := JSLower(name)
		for _, tool := range tools {
			if JSLower(tool.Name) == lower {
				return tool.Name
			}
		}
	}
	return name
}

// Sanitize surrogates re-exported for the conversion helpers.

// AnthropicCompat is the resolved compatibility surface
// (port of getAnthropicCompat).
type AnthropicCompat struct {
	SupportsEagerToolInputStreaming bool
	SupportsLongCacheRetention      bool
	SendSessionAffinityHeaders      bool
	SessionAffinityFormat           string
	SupportsCacheControlOnTools     bool
	SupportsTemperature             bool
	AllowEmptySignature             bool
	SupportsStrictTools             bool
	SupportsMidConvoSystemMessages  bool
	SupportsMidConvoToolChanges     bool
	SupportsMessageThreads          bool
}

// GetAnthropicCompat resolves the compatibility surface for a model, with
// URL-based OpenRouter detection.
func GetAnthropicCompat(model *Model) AnthropicCompat {
	isOpenRouter := model.Provider == "openrouter" || strings.Contains(model.BaseURL, "openrouter.ai")
	boolOr := func(v *bool, d bool) bool {
		if v != nil {
			return *v
		}
		return d
	}
	// Gateways that drop unknown request fields would silently turn a continue
	// into a request without the earlier conversation, so the default is
	// limited to Anthropic's own endpoint. Widen or remove this restriction
	// once proxies generally forward the thread field.
	// The endpoint decides, not the provider id: a gateway on api.anthropic.com
	// forwards threads, and a custom provider pointed elsewhere does not
	// (anthropic-messages.ts, v1.6.0, #12091).
	supportsMessageThreads := strings.Contains(model.BaseURL, "api.anthropic.com")
	compat := AnthropicCompat{
		SupportsEagerToolInputStreaming: true,
		SupportsLongCacheRetention:      true,
		SendSessionAffinityHeaders:      isOpenRouter,
		SupportsCacheControlOnTools:     true,
		SupportsTemperature:             true,
		SupportsMessageThreads:          supportsMessageThreads,
	}
	if model.Compat != nil && model.Compat.AnthropicMessages != nil {
		c := model.Compat.AnthropicMessages
		compat.SupportsEagerToolInputStreaming = boolOr(c.SupportsEagerToolInputStreaming, compat.SupportsEagerToolInputStreaming)
		compat.SupportsLongCacheRetention = boolOr(c.SupportsLongCacheRetention, compat.SupportsLongCacheRetention)
		compat.SendSessionAffinityHeaders = boolOr(c.SendSessionAffinityHeaders, compat.SendSessionAffinityHeaders)
		if c.SessionAffinityFormat != nil {
			compat.SessionAffinityFormat = *c.SessionAffinityFormat
		} else if isOpenRouter {
			compat.SessionAffinityFormat = "openrouter"
		}
		compat.SupportsCacheControlOnTools = boolOr(c.SupportsCacheControlOnTools, compat.SupportsCacheControlOnTools)
		compat.SupportsTemperature = boolOr(c.SupportsTemperature, compat.SupportsTemperature)
		compat.AllowEmptySignature = boolOr(c.AllowEmptySignature, false)
		compat.SupportsStrictTools = boolOr(c.SupportsStrictTools, false)
		compat.SupportsMidConvoSystemMessages = boolOr(c.SupportsMidConvoSystemMessages, false)
		compat.SupportsMidConvoToolChanges = boolOr(c.SupportsMidConvoToolChanges, false)
		compat.SupportsMessageThreads = boolOr(c.SupportsMessageThreads, supportsMessageThreads)
	} else if isOpenRouter {
		compat.SessionAffinityFormat = "openrouter"
	}
	return compat
}

// Anthropic wire types.

// AnthropicContentBlock is one content block param (text | image | thinking |
// redacted_thinking | tool_use | tool_result | tool_addition | tool_removal).
type AnthropicContentBlock struct {
	Type string `json:"type"`
	// text
	Text string `json:"text,omitempty"`
	// image
	Source *AnthropicImageSource `json:"source,omitempty"`
	// thinking
	Thinking  *string `json:"thinking,omitempty"`
	Signature *string `json:"signature,omitempty"`
	// redacted_thinking
	Data *string `json:"data,omitempty"`
	// tool_use
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`
	// tool_result
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"` // string | ContentBlock[]
	IsError   *bool           `json:"is_error,omitempty"`
	// tool_addition / tool_removal
	Tool *AnthropicToolChange `json:"tool,omitempty"`
	// cache_control (injected on selected blocks)
	CacheControl *AnthropicCacheControl `json:"cache_control,omitempty"`
}

// MarshalJSON keeps `"text":""` on a text block, which upstream's literal
// includes even though the struct tag would omit an empty string.
func (b AnthropicContentBlock) MarshalJSON() ([]byte, error) {
	type alias AnthropicContentBlock
	if b.Type != "text" || b.Text != "" {
		return MarshalJSON(alias(b))
	}
	fields := &orderedJSONFields{}
	fields.set("type", mustMarshalJSON(b.Type))
	fields.set("text", json.RawMessage(`""`))
	if b.Source != nil {
		fields.set("source", mustMarshalJSON(b.Source))
	}
	if b.Thinking != nil {
		fields.set("thinking", mustMarshalJSON(*b.Thinking))
	}
	if b.Signature != nil {
		fields.set("signature", mustMarshalJSON(*b.Signature))
	}
	if b.Data != nil {
		fields.set("data", mustMarshalJSON(*b.Data))
	}
	if b.ID != "" {
		fields.set("id", mustMarshalJSON(b.ID))
	}
	if b.Name != "" {
		fields.set("name", mustMarshalJSON(b.Name))
	}
	if len(b.Input) > 0 {
		fields.set("input", b.Input)
	}
	if b.ToolUseID != "" {
		fields.set("tool_use_id", mustMarshalJSON(b.ToolUseID))
	}
	if len(b.Content) > 0 {
		fields.set("content", b.Content)
	}
	if b.IsError != nil {
		fields.set("is_error", mustMarshalJSON(*b.IsError))
	}
	if b.Tool != nil {
		fields.set("tool", mustMarshalJSON(b.Tool))
	}
	if b.CacheControl != nil {
		fields.set("cache_control", mustMarshalJSON(b.CacheControl))
	}
	return fields.marshal()
}

// AnthropicImageSource is a base64 image source.
type AnthropicImageSource struct {
	Type     string `json:"type"` // "base64"
	MimeType string `json:"media_type"`
	Data     string `json:"data"`
}

// "tool_reference"

// AnthropicToolChange is a tool_addition / tool_removal payload: a name
// reference, or (inline-tools-2026-09-15) a later tool defined by value.
type AnthropicToolChange struct {
	Type       string         `json:"type"` // "tool_reference" | "tool_definition"
	Name       string         `json:"name,omitempty"`
	Definition *AnthropicTool `json:"definition,omitempty"`
}

// AnthropicMessage is one wire message (role + content).
type AnthropicMessage struct {
	Role         string                 `json:"role"`
	Content      json.RawMessage        `json:"content"` // string | ContentBlock[]
	OutputConfig *AnthropicOutputConfig `json:"output_config,omitempty"`
}

// AnthropicOutputConfig carries effort binding for managed-effort models.
type AnthropicOutputConfig struct {
	Effort AnthropicEffort `json:"effort"`
}

// AnthropicTool is one wire tool definition.
type AnthropicTool struct {
	Name                string                 `json:"name"`
	Description         string                 `json:"description"`
	EagerInputStreaming *bool                  `json:"eager_input_streaming,omitempty"`
	Strict              *bool                  `json:"strict,omitempty"`
	InputSchema         json.RawMessage        `json:"input_schema"`
	DeferLoading        *bool                  `json:"defer_loading,omitempty"`
	CacheControl        *AnthropicCacheControl `json:"cache_control,omitempty"`
}

// AnthropicToolChoice is the tool_choice wire shape.
type AnthropicToolChoice struct {
	Type string `json:"type"` // "auto" | "any" | "none" | "tool"
	Name string `json:"name,omitempty"`
}

// AnthropicThinking is the thinking request configuration.
type AnthropicThinking struct {
	Type         string                    `json:"type"` // "adaptive" | "enabled" | "disabled"
	BudgetTokens *int                      `json:"budget_tokens,omitempty"`
	Display      *AnthropicThinkingDisplay `json:"display,omitempty"`
	// CR-214: upstream emits budget-based thinking as type,budget_tokens,display
	// and adaptive thinking as type,display,block_binding.
	BlockBinding *AnthropicThinkingBlockBinding `json:"block_binding,omitempty"`
}

// AnthropicThinkingBlockBinding controls prefix mismatch behavior for
// managed-effort models.
type AnthropicThinkingBlockBinding struct {
	PrefixMismatchBehavior string `json:"prefix_mismatch_behavior"`
}

// AnthropicMessageCreateParams is the streaming request body.
type AnthropicMessageCreateParams struct {
	Model        string                   `json:"model"`
	Messages     []AnthropicMessage       `json:"messages"`
	MaxTokens    int64                    `json:"max_tokens"`
	Stream       bool                     `json:"stream"`
	Betas        []string                 `json:"betas,omitempty"`
	System       json.RawMessage          `json:"system,omitempty"` // string | [{type:"text",...}]
	Temperature  *float64                 `json:"temperature,omitempty"`
	Tools        []AnthropicTool          `json:"tools,omitempty"`
	Thinking     *AnthropicThinking       `json:"thinking,omitempty"`
	OutputConfig *AnthropicOutputConfig   `json:"output_config,omitempty"`
	Metadata     *AnthropicMetadata       `json:"metadata,omitempty"`
	ToolChoice   *AnthropicToolChoice     `json:"tool_choice,omitempty"`
	Fallbacks    []AnthropicFallbackModel `json:"fallbacks,omitempty"`
}

// AnthropicMetadata carries the abuse-tracking user_id.
type AnthropicMetadata struct {
	UserID string `json:"user_id"`
}

// AnthropicFallbackModel is one server-side fallback target.
type AnthropicFallbackModel struct {
	Model string `json:"model"`
}

// Beta feature strings.
const (
	FineGrainedToolStreamingBeta    = "fine-grained-tool-streaming-2025-05-14"
	InterleavedThinkingBeta         = "interleaved-thinking-2025-05-14"
	ServerSideFallbackBeta          = "server-side-fallback-2026-07-01"
	MidConversationOutputConfigBeta = "mid-conversation-output-config-2026-07-01"
	ThinkingBindingControlsBeta     = "thinking-binding-controls-2026-08-01"
	InlineToolsBeta                 = "inline-tools-2026-09-15"
	MessageThreadsBeta              = "message-threads-2026-08-12"
)

// deferredToolPlaceholder is declared whenever native tool changes are in
// use: Anthropic adds hidden prompt scaffolding as soon as any tool has
// defer_loading; declaring this placeholder from the first request keeps
// that scaffolding in the cached prefix.
var deferredToolPlaceholder = AnthropicTool{
	Name:         "__pi_deferred_placeholder__",
	Description:  "Reserved placeholder. Never available. Never call this.",
	InputSchema:  json.RawMessage(`{"type":"object","properties":{},"required":[]}`),
	DeferLoading: new(true),
}

func shouldUseServerSideFallbackBeta(model *Model) bool {
	return model.Compat != nil && model.Compat.AnthropicMessages != nil &&
		len(model.Compat.AnthropicMessages.AllowedFallbackModels) > 0
}

// ConvertAnthropicContentBlocks converts user/tool-result content to wire
// format. Text-only content becomes a concatenated string; images produce a
// block array (with a placeholder when images carry no text).
func ConvertAnthropicContentBlocks(content StringOrBlocks) json.RawMessage {
	if content.Blocks == nil {
		return mustMarshalJSON(content.Text)
	}
	hasImages := false
	for _, block := range content.Blocks {
		switch b := block.(type) {
		case ImageContent:
			hasImages = true
		case *ImageContent:
			if b != nil {
				hasImages = true
			}
		}
	}
	if !hasImages {
		var texts []string
		for _, block := range content.Blocks {
			switch b := block.(type) {
			case TextContent:
				texts = append(texts, b.Text)
			case *TextContent:
				if b != nil {
					texts = append(texts, b.Text)
				}
			}
		}
		return mustMarshalJSON(strings.Join(texts, "\n"))
	}
	var blocks []AnthropicContentBlock
	hasText := false
	for _, block := range content.Blocks {
		switch b := block.(type) {
		case TextContent:
			hasText = true
			blocks = append(blocks, AnthropicContentBlock{Type: "text", Text: b.Text})
		case *TextContent:
			if b != nil {
				hasText = true
				blocks = append(blocks, AnthropicContentBlock{Type: "text", Text: b.Text})
			}
		case ImageContent:
			blocks = append(blocks, AnthropicContentBlock{
				Type:   "image",
				Source: &AnthropicImageSource{Type: "base64", MimeType: b.MimeType, Data: b.Data},
			})
		case *ImageContent:
			if b != nil {
				blocks = append(blocks, AnthropicContentBlock{
					Type:   "image",
					Source: &AnthropicImageSource{Type: "base64", MimeType: b.MimeType, Data: b.Data},
				})
			}
		}
	}
	if !hasText {
		blocks = append([]AnthropicContentBlock{{Type: "text", Text: "(see attached image)"}}, blocks...)
	}
	return mustMarshalJSON(blocks)
}

func mustMarshalJSON(v any) json.RawMessage {
	enc, err := MarshalJSON(v)
	if err != nil {
		panic(err)
	}
	return enc
}

// NormalizeAnthropicToolCallID normalizes tool call IDs to Anthropic's
// required pattern and length.
func NormalizeAnthropicToolCallID(id string) string {
	normalized := sanitizeID(id)
	if len(normalized) > 64 {
		normalized = normalized[:64]
	}
	return normalized
}

func convertAnthropicImageBlock(image ImageContent) AnthropicContentBlock {
	return AnthropicContentBlock{
		Type:   "image",
		Source: &AnthropicImageSource{Type: "base64", MimeType: image.MimeType, Data: image.Data},
	}
}

func convertToolResult(msg *ToolResultMessage, content ContentList) AnthropicContentBlock {
	isError := msg.IsError
	return AnthropicContentBlock{
		Type:      "tool_result",
		ToolUseID: msg.ToolCallID,
		Content:   ConvertAnthropicContentBlocks(StringOrBlocks{Blocks: content}),
		IsError:   &isError,
	}
}

// ConvertedAnthropicMessages is the conversion result.
type ConvertedAnthropicMessages struct {
	Messages []AnthropicMessage
	// AssistantLevels maps message index to a replayed provider effort level
	// (managed-effort models only).
	AssistantLevels map[int]AnthropicEffort
}

// ConvertAnthropicMessages converts transcript messages to wire messages.
// Later system messages are held back and emitted directly before the next
// assistant message (or at the end): Anthropic requires tool_result blocks
// to immediately follow their tool_use. Cache control lands on the last
// user/system block to cache conversation history.
func ConvertAnthropicMessages(
	transformedMessages []Message,
	claudeCodeToolNames bool,
	cacheControl *AnthropicCacheControl,
	allowEmptySignature bool,
	managedProvider string,
	// convertToolDefinitions converts the tools a later system message adds;
	// nil when tool changes are not native.
	convertToolDefinitions func([]Tool) ([]AnthropicTool, error),
) (ConvertedAnthropicMessages, error) {
	params := []AnthropicMessage{}
	assistantLevels := map[int]AnthropicEffort{}
	var pendingSystemMessages []AnthropicMessage
	flushPending := func() {
		params = append(params, pendingSystemMessages...)
		pendingSystemMessages = nil
	}

	for i := 0; i < len(transformedMessages); i++ {
		msg := transformedMessages[i]
		switch m := msg.(type) {
		case *SystemMessage:
			text := RenderSystemMessageUpdate(m)
			var blocks []AnthropicContentBlock
			if len(text) > 0 {
				blocks = append(blocks, AnthropicContentBlock{Type: "text", Text: text})
			}
			if convertToolDefinitions != nil {
				added := m.ToolsAdded
				redefined := map[string]bool{}
				for _, tool := range added {
					redefined[tool.Name] = true
				}
				for _, tool := range m.ToolsRemoved {
					// A new definition under the same name replaces the old one, so
					// no removal is needed.
					if redefined[tool.Name] {
						continue
					}
					name := tool.Name
					if claudeCodeToolNames {
						name = toClaudeCodeName(name)
					}
					blocks = append(blocks, AnthropicContentBlock{
						Type: "tool_removal",
						Tool: &AnthropicToolChange{Type: "tool_reference", Name: name},
					})
				}
				definitions, err := convertToolDefinitions(added)
				if err != nil {
					return ConvertedAnthropicMessages{}, err
				}
				for _, definition := range definitions {
					decision := definition
					blocks = append(blocks, AnthropicContentBlock{
						Type: "tool_addition",
						Tool: &AnthropicToolChange{Type: "tool_definition", Definition: &decision},
					})
				}
			}
			if len(blocks) > 0 {
				pendingSystemMessages = append(pendingSystemMessages, AnthropicMessage{
					Role:    "system",
					Content: mustMarshalJSON(blocks),
				})
			}
		case *UserMessage:
			if m.Content.Blocks == nil {
				if !JSTrimIsEmpty(m.Content.Text) {
					params = append(params, AnthropicMessage{
						Role:    "user",
						Content: mustMarshalJSON(m.Content.Text),
					})
				}
				continue
			}
			var blocks []AnthropicContentBlock
			for _, item := range m.Content.Blocks {
				switch b := item.(type) {
				case TextContent:
					blocks = append(blocks, AnthropicContentBlock{Type: "text", Text: b.Text})
				case *TextContent:
					if b != nil {
						blocks = append(blocks, AnthropicContentBlock{Type: "text", Text: b.Text})
					}
				case ImageContent:
					blocks = append(blocks, AnthropicContentBlock{
						Type:   "image",
						Source: &AnthropicImageSource{Type: "base64", MimeType: b.MimeType, Data: b.Data},
					})
				case *ImageContent:
					if b != nil {
						blocks = append(blocks, AnthropicContentBlock{
							Type:   "image",
							Source: &AnthropicImageSource{Type: "base64", MimeType: b.MimeType, Data: b.Data},
						})
					}
				}
			}
			var filtered []AnthropicContentBlock
			for _, b := range blocks {
				if b.Type == "text" && JSTrimIsEmpty(b.Text) {
					continue
				}
				filtered = append(filtered, b)
			}
			if len(filtered) == 0 {
				continue
			}
			params = append(params, AnthropicMessage{Role: "user", Content: mustMarshalJSON(filtered)})
		case *AssistantMessage:
			var blocks []AnthropicContentBlock
			for _, block := range m.Content {
				switch b := block.(type) {
				case *TextContent:
					if b != nil {
						block = *b
					}
				case *ThinkingContent:
					if b != nil {
						block = *b
					}
				case *ToolCall:
					if b != nil {
						block = *b
					}
				}
				switch b := block.(type) {
				case TextContent:
					if JSTrimIsEmpty(b.Text) {
						continue
					}
					blocks = append(blocks, AnthropicContentBlock{Type: "text", Text: b.Text})
				case ThinkingContent:
					// Redacted thinking: pass the opaque payload back.
					if b.Redacted {
						blocks = append(blocks, AnthropicContentBlock{Type: "redacted_thinking", Data: b.ThinkingSignature})
						continue
					}
					thinkingSignature := deref(b.ThinkingSignature)
					hasThinkingSignature := thinkingSignature != "" && !JSTrimIsEmpty(thinkingSignature)
					if JSTrimIsEmpty(b.Thinking) && !hasThinkingSignature {
						continue
					}
					// Missing/empty signature (e.g. from aborted stream):
					// convert to plain text unless the model allows empty ones.
					if !hasThinkingSignature {
						if allowEmptySignature {
							sig := ""
							blocks = append(blocks, AnthropicContentBlock{
								Type: "thinking", Thinking: new(b.Thinking), Signature: &sig,
							})
						} else {
							blocks = append(blocks, AnthropicContentBlock{
								Type: "text", Text: b.Thinking,
							})
						}
					} else {
						blocks = append(blocks, AnthropicContentBlock{
							Type: "thinking", Thinking: new(b.Thinking), Signature: &thinkingSignature,
						})
					}
				case ToolCall:
					name := b.Name
					if claudeCodeToolNames {
						name = toClaudeCodeName(name)
					}
					args := b.Arguments
					if len(args) == 0 || bytes.Equal(bytes.TrimSpace(args), []byte("null")) {
						args = json.RawMessage("{}")
					}
					blocks = append(blocks, AnthropicContentBlock{
						Type: "tool_use", ID: b.ID, Name: name, Input: args,
					})
				}
			}
			if len(blocks) == 0 {
				// Dropped, so a held system message waits for the next message
				// that is sent: flushing here would land an update ahead of the
				// user message that follows (upstream #11091).
				continue
			}
			flushPending()
			messageIndex := len(params)
			params = append(params, AnthropicMessage{Role: "assistant", Content: mustMarshalJSON(blocks)})
			if managedProvider != "" && m.API == APIAnthropicMessages && m.Provider == managedProvider &&
				isAnthropicEffort(deref(m.ProviderThinkingLevel)) {
				assistantLevels[messageIndex] = *m.ProviderThinkingLevel
			}
		case *ToolResultMessage:
			// Collect consecutive toolResult messages into one user message
			// (needed for z.ai's Anthropic endpoint). Anthropic rejects error tool
			// results that contain anything but text, so their images follow all
			// tool results of the turn, which must come first in the user message
			// (upstream #10794).
			var toolResults []AnthropicContentBlock
			var errorImages []AnthropicContentBlock
			j := i
			for j < len(transformedMessages) {
				tr, ok := transformedMessages[j].(*ToolResultMessage)
				if !ok {
					break
				}
				resultContent := userToContentList(tr.Content)
				if split := SplitErrorToolResultImages(tr); split != nil {
					resultContent = split.Content
					errorImages = append(errorImages, AnthropicContentBlock{Type: "text", Text: split.Caption})
					for _, image := range split.Images {
						errorImages = append(errorImages, convertAnthropicImageBlock(image))
					}
				}
				toolResults = append(toolResults, convertToolResult(tr, resultContent))
				j++
			}
			i = j - 1
			params = append(params, AnthropicMessage{Role: "user", Content: mustMarshalJSON(append(toolResults, errorImages...))})
		}
	}

	flushPending()

	// Cache conversation history: cache_control on the last user or system
	// message block.
	if cacheControl != nil && len(params) > 0 {
		last := &params[len(params)-1]
		if last.Role == "user" || last.Role == "system" {
			var blocks []AnthropicContentBlock
			if err := json.Unmarshal(last.Content, &blocks); err == nil && len(blocks) > 0 {
				lastBlock := &blocks[len(blocks)-1]
				switch lastBlock.Type {
				case "text", "image", "tool_result", "tool_addition", "tool_removal":
					lastBlock.CacheControl = cacheControl
					last.Content = mustMarshalJSON(blocks)
				}
			} else {
				// String content: convert to a block array with cache_control.
				var text string
				if err := json.Unmarshal(last.Content, &text); err == nil {
					last.Content = mustMarshalJSON([]AnthropicContentBlock{{
						Type: "text", Text: text, CacheControl: cacheControl,
					}})
				}
			}
		}
	}

	return ConvertedAnthropicMessages{Messages: params, AssistantLevels: assistantLevels}, nil
}

// deref is *value, or the zero value for nil.
func deref[T any](value *T) T {
	if value == nil {
		var zero T
		return zero
	}
	return *value
}

func isAnthropicEffort(value string) bool {
	switch value {
	case "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

// InsertThinkingLevelMessages injects per-turn effort bindings for
// managed-effort models.
func InsertThinkingLevelMessages(converted ConvertedAnthropicMessages, activeEffort AnthropicEffort) []AnthropicMessage {
	var messages []AnthropicMessage
	for index, message := range converted.Messages {
		if historicalEffort, ok := converted.AssistantLevels[index]; ok {
			messages = append(messages, AnthropicMessage{
				Role:         "system",
				Content:      json.RawMessage("[]"),
				OutputConfig: &AnthropicOutputConfig{Effort: historicalEffort},
			})
		}
		messages = append(messages, message)
	}
	messages = append(messages, AnthropicMessage{
		Role:         "system",
		Content:      json.RawMessage("[]"),
		OutputConfig: &AnthropicOutputConfig{Effort: activeEffort},
	})
	return messages
}

// ConvertAnthropicTools converts tool declarations to wire format. The last
// tool carries the cache_control breakpoint.
func ConvertAnthropicTools(
	tools []Tool,
	claudeCodeToolNames bool,
	supportsEagerToolInputStreaming bool,
	supportsStrictTools bool,
	cacheControl *AnthropicCacheControl,
) ([]AnthropicTool, error) {
	var out []AnthropicTool
	for index, tool := range tools {
		strict, unset, err := ResolveJSONSchemaStrictSampling(tool, supportsStrictTools, AnthropicStrictUnsupportedKeyword)
		if err != nil {
			return nil, err
		}
		isStrict := strict && !unset
		parameters := GetJSONSchemaToolParameters(tool, isStrict)
		// legacyInputSchema: {type, properties, required}.
		legacy, err := legacyInputSchema(parameters)
		if err != nil {
			return nil, err
		}
		var inputSchema json.RawMessage
		if isStrict {
			// Strict: full parameters overlaid with the legacy fields
			// (spread order: parameters first, legacy wins).
			merged, merr := overlaySchema(parameters, legacy)
			if merr != nil {
				return nil, merr
			}
			inputSchema = merged
		} else {
			inputSchema = legacy
		}

		name := tool.Name
		if claudeCodeToolNames {
			name = toClaudeCodeName(name)
		}
		wire := AnthropicTool{
			Name:        name,
			Description: tool.Description,
			InputSchema: inputSchema,
		}
		if supportsEagerToolInputStreaming {
			wire.EagerInputStreaming = new(true)
		}
		if isStrict {
			wire.Strict = new(true)
		}
		if cacheControl != nil && index == len(tools)-1 {
			wire.CacheControl = cacheControl
		}
		out = append(out, wire)
	}
	return out, nil
}

// legacyInputSchema reduces a schema to the root members a non-strict Anthropic
// tool needs: type, properties and required, plus the members that carry
// meaning, `additionalProperties` (whatever its value, so the model learns
// whether extra arguments are allowed), `$defs` and `definitions` (so property
// $refs resolve). Other root keywords stay out: Anthropic rejects root
// anyOf/oneOf/allOf with a 400 (anthropic-messages.ts convertTools, #12100).
func legacyInputSchema(parameters json.RawMessage) (json.RawMessage, error) {
	var schema struct {
		Properties           json.RawMessage            `json:"properties"`
		Required             []string                   `json:"required"`
		AdditionalProperties json.RawMessage            `json:"additionalProperties"`
		Schema               json.RawMessage            `json:"$schema"`
		Defs                 json.RawMessage            `json:"$defs"`
		Definitions          json.RawMessage            `json:"definitions"`
		Extra                map[string]json.RawMessage `json:"-"`
	}
	if err := json.Unmarshal(parameters, &schema); err != nil {
		return nil, err
	}
	props := schema.Properties
	if len(props) == 0 || strings.TrimSpace(string(props)) == "null" {
		props = json.RawMessage("{}")
	}
	required := schema.Required
	if required == nil {
		required = []string{}
	}
	var out orderedJSONFields
	out.set("type", mustMarshalJSON("object"))
	out.set("properties", props)
	out.set("required", mustMarshalJSON(required))
	for _, member := range []struct {
		name  string
		value json.RawMessage
	}{
		{"additionalProperties", schema.AdditionalProperties},
		{"$schema", schema.Schema},
		{"$defs", schema.Defs},
		{"definitions", schema.Definitions},
	} {
		if len(member.value) == 0 {
			continue
		}
		out.set(member.name, member.value)
	}
	encoded, err := out.marshal()
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

// overlaySchema merges a strict parameters object with the legacy fields,
// legacy winning (upstream spread order).
func overlaySchema(parameters, legacy json.RawMessage) (json.RawMessage, error) {
	p, err := decodeOrderedJSONFields(parameters)
	if err != nil {
		return nil, err
	}
	l, err := decodeOrderedJSONFields(legacy)
	if err != nil {
		return nil, err
	}
	for _, key := range l.keys {
		p.set(key, l.values[key])
	}
	return p.marshal()
}

// GetBetaFeatures resolves the anthropic-beta list (port of getBetaFeatures).
func GetBetaFeatures(model *Model, context TranscriptContext, isOAuthToken, nativeToolChanges, messageThreads bool, options *AnthropicOptions) []string {
	if options == nil {
		options = &AnthropicOptions{}
	}
	// A configured anthropic-beta header overrides the defaults; null
	// suppresses all betas. Later header sources win (model.headers, then
	// options.headers), and within one source every case spelling is a
	// candidate. The reference reads them with Object.entries, so the last
	// spelling in the JSON document wins; a Go map has no document order, so
	// the spellings are visited in sorted order and the later one in that
	// order wins. That keeps a config with two spellings from deciding the
	// beta set by map iteration (D613).
	var configured *string
	configuredNull := false
	for _, headers := range []ProviderHeaders{headersOf(model.Headers), options.Headers} {
		for _, name := range sortedHeaderNames(headers, "anthropic-beta") {
			value := headers[name]
			if value == nil {
				configured, configuredNull = nil, true
			} else {
				configured, configuredNull = value, false
			}
		}
	}
	if configuredNull {
		return []string{}
	}
	if configured != nil {
		seen := map[string]bool{}
		var out []string
		for feature := range strings.SplitSeq(*configured, ",") {
			// String.prototype.trim, not strings.TrimSpace (D810): the two sets
			// disagree on U+0085 (Go-only) and U+FEFF (JS-only).
			feature = JSTrim(feature)
			if feature == "" || seen[feature] {
				continue
			}
			seen[feature] = true
			out = append(out, feature)
		}
		return out
	}

	var features []string
	add := func(f string) {
		if slices.Contains(features, f) {
			return
		}
		features = append(features, f)
	}
	if isOAuthToken {
		add("claude-code-20250219")
		add("oauth-2025-04-20")
	}
	if len(GetCurrentTools(context.Messages)) > 0 && !GetAnthropicCompat(model).SupportsEagerToolInputStreaming {
		add(FineGrainedToolStreamingBeta)
	}
	interleaved := options.InterleavedThinking == nil || *options.InterleavedThinking
	forcedAdaptive := model.Compat != nil && model.Compat.AnthropicMessages != nil &&
		model.Compat.AnthropicMessages.ForceAdaptiveThinking != nil && *model.Compat.AnthropicMessages.ForceAdaptiveThinking
	if model.Reasoning && options.ThinkingEnabled != nil && *options.ThinkingEnabled && interleaved && !forcedAdaptive {
		add(InterleavedThinkingBeta)
	}
	if shouldUseServerSideFallbackBeta(model) {
		add(ServerSideFallbackBeta)
	}
	if model.Compat != nil && model.Compat.AnthropicMessages != nil &&
		model.Compat.AnthropicMessages.SupportsMidConvoEffort != nil && *model.Compat.AnthropicMessages.SupportsMidConvoEffort {
		add(MidConversationOutputConfigBeta)
		add(ThinkingBindingControlsBeta)
	}
	if nativeToolChanges {
		add(InlineToolsBeta)
	}
	if messageThreads {
		add(MessageThreadsBeta)
	}
	return features
}

// sortedHeaderNames returns the keys of headers that name target, compared
// case-insensitively, in the order a case-folded lookup should try them: the
// exact lower-case spelling last, since that is the one the caller most likely
// meant, and the remaining spellings before it in ascending byte order. A Go
// map has no document order, so this is the port's own rule for choosing among
// several spellings of one header instead of map order (D613).
func sortedHeaderNames(headers ProviderHeaders, target string) []string {
	var names []string
	for name := range headers {
		if strings.EqualFold(name, target) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	// The exact spelling is the most specific intent, so visit it last and let
	// it win over a differently-cased sibling.
	if index := slices.Index(names, target); index >= 0 {
		names = append(append(names[:index:index], names[index+1:]...), target)
	}
	return names
}

// anthropicBuildFlags are the per-request build flags (upstream's
// BuildParamsFlags).
type anthropicBuildFlags struct {
	// messageThreads means the session uses message threads, so the threads
	// beta is sent.
	messageThreads bool
}

// BuildAnthropicParams builds the streaming request body
// (port of buildParams).
func BuildAnthropicParams(model *Model, context TranscriptContext, isOAuthToken bool, options *AnthropicOptions) (*AnthropicMessageCreateParams, error) {
	return buildAnthropicParams(model, context, isOAuthToken, options, anthropicBuildFlags{})
}

func buildAnthropicParams(model *Model, context TranscriptContext, isOAuthToken bool, options *AnthropicOptions, flags anthropicBuildFlags) (*AnthropicMessageCreateParams, error) {
	if options == nil {
		options = &AnthropicOptions{}
	}
	claudeCodeToolNames := anthropicClaudeCodeToolNames(isOAuthToken, options)
	_, cacheControl := GetCacheControl(model, options.CacheRetention, options.Env)
	compat := GetAnthropicCompat(model)
	initialSystemMessage := GetInitialSystemMessage(context.Messages)
	initialSystemText := ""
	if initialSystemMessage != nil {
		initialSystemText = GetSystemMessageText(initialSystemMessage)
	}
	transformedMessages := TransformMessages(context.Messages, model, func(id string, model *Model, source *AssistantMessage) string {
		return NormalizeAnthropicToolCallID(id)
	})
	conversationMessages := transformedMessages
	if initialSystemMessage != nil {
		conversationMessages = transformedMessages[1:]
	}
	// Native tool changes keep the request-level tool list fixed and define every
	// later tool by value in a tool_addition block, which also expresses same-name
	// redefinitions. Anthropic rejects a tool list where every tool is deferred,
	// so there must be an initial active tool to anchor the placeholder.
	initialTools := []Tool{}
	if initialSystemMessage != nil {
		initialTools = initialSystemMessage.ToolsAdded
	}
	nativeToolChanges := compat.SupportsMidConvoSystemMessages && compat.SupportsMidConvoToolChanges &&
		len(initialTools) > 0

	// Effort cannot change between messages while thinking is disabled, so
	// "off" sends no effort markers (upstream v1.4.0 thinkingDisabled).
	offVal, hasOff := model.ThinkingLevelMap[ThinkOff]
	thinkingDisabled := model.Reasoning && options.ThinkingEnabled != nil && !*options.ThinkingEnabled &&
		(!hasOff || offVal != nil)
	supportsMidConvoEffort := model.Compat != nil && model.Compat.AnthropicMessages != nil &&
		model.Compat.AnthropicMessages.SupportsMidConvoEffort != nil && *model.Compat.AnthropicMessages.SupportsMidConvoEffort
	effortMessages := supportsMidConvoEffort && !thinkingDisabled
	managedProvider := ""
	if effortMessages {
		managedProvider = model.Provider
	}
	var convertToolDefinitions func([]Tool) ([]AnthropicTool, error)
	if nativeToolChanges {
		convertToolDefinitions = func(tools []Tool) ([]AnthropicTool, error) {
			return ConvertAnthropicTools(tools, claudeCodeToolNames, compat.SupportsEagerToolInputStreaming, compat.SupportsStrictTools, nil)
		}
	}
	converted, err := ConvertAnthropicMessages(conversationMessages, claudeCodeToolNames, cacheControl, compat.AllowEmptySignature, managedProvider, convertToolDefinitions)
	if err != nil {
		return nil, err
	}

	activeEffort := anthropicActiveEffort(options)
	betaFeatures := GetBetaFeatures(model, context, isOAuthToken, nativeToolChanges, flags.messageThreads, options)

	var messages []AnthropicMessage
	if managedProvider != "" {
		messages = InsertThinkingLevelMessages(converted, activeEffort)
	} else {
		messages = converted.Messages
	}

	maxTokens := model.MaxTokens
	if options.MaxTokens != nil {
		maxTokens = int64(*options.MaxTokens)
	}
	params := &AnthropicMessageCreateParams{
		Model:     model.ID,
		Messages:  messages,
		MaxTokens: maxTokens,
		Stream:    true,
	}
	if len(betaFeatures) > 0 {
		params.Betas = betaFeatures
	}

	// For OAuth tokens, we MUST include Claude Code identity.
	if isOAuthToken {
		system := []AnthropicContentBlock{{
			Type: "text", Text: "You are Claude Code, Anthropic's official CLI for Claude.",
			CacheControl: cacheControl,
		}}
		if initialSystemText != "" {
			system = append(system, AnthropicContentBlock{
				Type: "text", Text: initialSystemText, CacheControl: cacheControl,
			})
		}
		params.System = mustMarshalJSON(system)
	} else if initialSystemText != "" {
		params.System = mustMarshalJSON([]AnthropicContentBlock{{
			Type: "text", Text: initialSystemText, CacheControl: cacheControl,
		}})
	}

	// Temperature is incompatible with extended thinking and unsupported on
	// Claude Opus 4.7+. A managed-effort model never carries it, even when
	// thinking is disabled and no effort markers are sent: upstream tests the
	// compat flag, not whether effort messages are emitted.
	if options.Temperature != nil && (options.ThinkingEnabled == nil || !*options.ThinkingEnabled) &&
		!supportsMidConvoEffort && compat.SupportsTemperature {
		params.Temperature = options.Temperature
	}

	toolCacheControl := cacheControl
	if !compat.SupportsCacheControlOnTools {
		toolCacheControl = nil
	}
	if nativeToolChanges {
		// Initial tools stay active with the cache breakpoint on the last one,
		// followed by the placeholder. The list never changes afterwards: later
		// tools are defined by value in tool_addition blocks and withdrawn by
		// tool_removal, so the cached prefix survives every tool change.
		initial, err := ConvertAnthropicTools(initialTools, claudeCodeToolNames, compat.SupportsEagerToolInputStreaming, compat.SupportsStrictTools, toolCacheControl)
		if err != nil {
			return nil, err
		}
		params.Tools = append(params.Tools, initial...)
		params.Tools = append(params.Tools, deferredToolPlaceholder)
	} else {
		tools := GetCurrentTools(context.Messages)
		if len(tools) > 0 {
			converted, err := ConvertAnthropicTools(tools, claudeCodeToolNames, compat.SupportsEagerToolInputStreaming, compat.SupportsStrictTools, toolCacheControl)
			if err != nil {
				return nil, err
			}
			params.Tools = converted
		}
	}

	forcedAdaptive := model.Compat != nil && model.Compat.AnthropicMessages != nil &&
		model.Compat.AnthropicMessages.ForceAdaptiveThinking != nil && *model.Compat.AnthropicMessages.ForceAdaptiveThinking
	if thinkingDisabled {
		// No effort is sent, so the model default applies. Anthropic rejects
		// block_binding with disabled thinking.
		params.Thinking = &AnthropicThinking{Type: "disabled"}
	} else if managedProvider != "" {
		// Managed effort models use adaptive thinking so prefix mismatches can
		// be dropped instead of surfacing as persistent 400 responses.
		display := cmp.Or(options.ThinkingDisplay, ThinkingDisplaySummarized)
		params.Thinking = &AnthropicThinking{
			Type:         "adaptive",
			Display:      &display,
			BlockBinding: &AnthropicThinkingBlockBinding{PrefixMismatchBehavior: "drop_block"},
		}
		// Effort markers set the level for every reply. The top-level effort is
		// part of the cached prompt, so it stays fixed at "low": organizations
		// can cap effort and reject requests containing any level above the cap.
		params.OutputConfig = &AnthropicOutputConfig{Effort: AnthropicEffortLow}
	} else if model.Reasoning && options.ThinkingEnabled != nil && *options.ThinkingEnabled {
		display := cmp.Or(options.ThinkingDisplay, ThinkingDisplaySummarized)
		if forcedAdaptive {
			params.Thinking = &AnthropicThinking{Type: "adaptive", Display: &display}
			if options.Effort != "" {
				params.OutputConfig = &AnthropicOutputConfig{Effort: options.Effort}
			}
		} else {
			budget := 1024
			if options.ThinkingBudgetTokens != nil && *options.ThinkingBudgetTokens != 0 {
				budget = *options.ThinkingBudgetTokens
			}
			params.Thinking = &AnthropicThinking{Type: "enabled", BudgetTokens: &budget, Display: &display}
		}
	}

	if userIDRaw, ok := options.Metadata["user_id"]; ok {
		// typeof userId === "string": null is not a string, and "" is kept.
		var userID *string
		if err := json.Unmarshal(userIDRaw, &userID); err == nil && userID != nil {
			params.Metadata = &AnthropicMetadata{UserID: *userID}
		}
	}

	if len(options.ToolChoice) > 0 {
		var strChoice string
		if err := json.Unmarshal(options.ToolChoice, &strChoice); err == nil {
			// if (options.toolChoice): "" and JSON null are falsy.
			if strChoice != "" {
				params.ToolChoice = &AnthropicToolChoice{Type: strChoice}
			}
		} else {
			var obj AnthropicToolChoice
			if err := json.Unmarshal(options.ToolChoice, &obj); err == nil {
				params.ToolChoice = &obj
			}
		}
	}

	var allowedFallbackModels []AnthropicAllowedFallbackModel
	if model.Compat != nil && model.Compat.AnthropicMessages != nil {
		allowedFallbackModels = model.Compat.AnthropicMessages.AllowedFallbackModels
	}
	for _, fallback := range allowedFallbackModels {
		params.Fallbacks = append(params.Fallbacks, AnthropicFallbackModel{Model: fallback.Model})
	}

	return params, nil
}

// MapAnthropicStopReason maps an Anthropic stop reason to pi's
// (port of mapStopReason). An unknown reason is an error, matching upstream.
func MapAnthropicStopReason(reason string, refusalExplanation string) (stopReason StopReason, errorMessage string, err error) {
	switch reason {
	case "end_turn":
		return StopStop, "", nil
	case "max_tokens":
		return StopLength, "", nil
	case "tool_use":
		return StopToolUse, "", nil
	case "refusal":
		if refusalExplanation != "" {
			return StopError, refusalExplanation, nil
		}
		return StopError, "The model refused to complete the request", nil
	case "pause_turn": // Stop is good enough -> resubmit
		return StopStop, "", nil
	case "stop_sequence":
		return StopStop, "", nil
	case "sensitive":
		return StopError, "Provider stopped with: sensitive", nil
	case "schema_enforcement_failed":
		return StopError, "Claude's output did not match a strict schema (schema_enforcement_failed); the request can be sent again", nil
	default:
		return "", "", fmt.Errorf("Unhandled stop reason: %s", reason)
	}
}
