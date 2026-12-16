package ai

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of api/bedrock-converse-stream.ts: the Bedrock Converse streaming
// adapter, built on the AWS plumbing in aws_sigv4.go, aws_bedrock.go, and
// aws_eventstream.go.

// Placeholders upstream uses for empty content.
const (
	bedrockEmptyTextPlaceholder = "<empty>"
	redactedThinkingPlaceholder = "[Reasoning redacted]"
)

// bedrockBlock is one streaming content block with its scratch state
// (upstream's `Block` intersection).
type bedrockBlock struct {
	kind              string // "text" | "thinking" | "toolCall"
	contentIndex      int
	text              strings.Builder
	thinking          strings.Builder
	thinkingSignature string
	redacted          bool
	redactedChunks    [][]byte
	toolCall          ToolCall
	args              streamingArguments
}

// content renders the block for the assistant message.
func (b *bedrockBlock) content() Content {
	switch b.kind {
	case "text":
		return TextContent{Text: b.text.String()}
	case "thinking":
		signature := b.thinkingSignature
		var signaturePtr *string
		if signature != "" {
			signaturePtr = &signature
		}
		return ThinkingContent{Thinking: b.thinking.String(), ThinkingSignature: signaturePtr, Redacted: b.redacted}
	default:
		return b.toolCall
	}
}

// flushRedactedContent encodes buffered encrypted reasoning into the signature.
func (b *bedrockBlock) flushRedactedContent() {
	if b.kind != "thinking" || b.redactedChunks == nil {
		return
	}
	b.thinkingSignature = bedrockBytesToBase64(b.redactedChunks)
	b.redactedChunks = nil
}

// finalize clears the streaming scratch state.
func (b *bedrockBlock) finalize() {
	b.args.Reset()
	b.flushRedactedContent()
}

func bedrockBytesToBase64(chunks [][]byte) string {
	var joined []byte
	for _, chunk := range chunks {
		joined = append(joined, chunk...)
	}
	return base64.StdEncoding.EncodeToString(joined)
}

// syncBedrockContent mirrors the block slice into the message content.
func syncBedrockContent(output *AssistantMessage, blocks []*bedrockBlock) {
	content := make([]Content, 0, len(blocks))
	for _, block := range blocks {
		content = append(content, block.content())
	}
	output.Content = content
}

// GetModelMatchCandidates returns the lowercase match candidates for a model
// id/name (upstream getModelMatchCandidates).
func GetModelMatchCandidates(modelID, modelName string) []string {
	values := []string{modelID}
	if modelName != "" {
		values = append(values, modelName)
	}
	var candidates []string
	for _, value := range values {
		// The reference calls value.toLowerCase(); JSLower is that mapping (D518),
		// and strings.ToLower differs on U+0130 and the Greek final sigma.
		lower := JSLower(value)
		candidates = append(candidates, lower, bedrockNormalizeCandidate(lower))
	}
	return candidates
}

// bedrockCandidateSeparators is the reference's `[\s_.:]+`. JSWhitespaceClass
// replaces \s, whose RE2 form is ASCII-only while JavaScript's includes the
// Unicode space separators (CR-069).
var bedrockCandidateSeparators = regexp.MustCompile(`[` + JSWhitespaceClass + `_.:]+`)

func bedrockNormalizeCandidate(value string) string {
	return bedrockCandidateSeparators.ReplaceAllString(value, "-")
}

// SupportsAdaptiveThinking reports whether a Bedrock model supports adaptive
// thinking (Opus 4.6+, Sonnet 4.6, Claude 5).
func SupportsAdaptiveThinking(modelID, modelName string) bool {
	return modelNameContainsAny(modelID, modelName, "opus-4-6", "opus-4-7", "opus-4-8", "opus-5", "sonnet-4-6", "sonnet-5", "haiku-5", "fable-5")
}

// modelNameContainsAny reports whether any of the model's match candidates
// contains one of needles (upstream getModelMatchCandidates(...).some(s =>
// s.includes(...) || ...)).
func modelNameContainsAny(modelID, modelName string, needles ...string) bool {
	for _, candidate := range GetModelMatchCandidates(modelID, modelName) {
		for _, needle := range needles {
			if strings.Contains(candidate, needle) {
				return true
			}
		}
	}
	return false
}

// SupportsThinkingBlockBinding reports whether the model accepts
// thinking.block_binding. Opus 4.6 and Sonnet 4.6 reject it with
// "thinking.adaptive.block_binding: Extra inputs are not permitted"
// (upstream supportsThinkingBlockBinding).
func SupportsThinkingBlockBinding(model *Model) bool {
	return modelNameContainsAny(model.ID, model.Name, "opus-4-7", "opus-4-8", "opus-5", "sonnet-5", "haiku-5", "fable-5")
}

// SupportsNativeXhighEffort reports native xhigh support.
func SupportsNativeXhighEffort(model *Model) bool {
	return modelNameContainsAny(model.ID, model.Name, "opus-4-7", "opus-4-8", "opus-5", "sonnet-5", "haiku-5", "fable-5")
}

// MapThinkingLevelToBedrockEffort maps a level to Bedrock's effort control.
//
// As in the Anthropic mapper, a mapped value that is any string wins, the empty
// string included: the reference tests `typeof mapped === "string"` (D617).
func MapThinkingLevelToBedrockEffort(model *Model, level ThinkingLevel) string {
	if level == ThinkXHigh && SupportsNativeXhighEffort(model) {
		return "xhigh"
	}
	if mapped, ok := model.ThinkingLevelMap[level]; ok && mapped != nil {
		return *mapped
	}
	switch level {
	case ThinkMinimal, ThinkLow:
		return "low"
	case ThinkMedium:
		return "medium"
	default:
		return "high"
	}
}

// ResolveBedrockCacheRetention resolves cache retention, defaulting to short.
func ResolveBedrockCacheRetention(cacheRetention CacheRetention, env ProviderEnv) CacheRetention {
	if cacheRetention != "" {
		return cacheRetention
	}
	if GetProviderEnvValueOr("PI_CACHE_RETENTION", env) == "long" {
		return CacheRetentionLong
	}
	return CacheRetentionShort
}

// IsAnthropicClaudeModel reports whether a Bedrock model is an Anthropic Claude
// model (checking both id and name for inference-profile ARNs).
func IsAnthropicClaudeModel(model *Model) bool {
	// toLowerCase, not strings.ToLower: the same mapping as the match candidates
	// above (D518).
	id := JSLower(model.ID)
	name := JSLower(model.Name)
	// The reference tests the id only for the anthropic-prefixed forms and
	// looks for a bare "claude" in the name alone, so a Bedrock id that merely
	// contains "claude" is not a Claude model.
	return strings.Contains(id, "anthropic.claude") || strings.Contains(id, "anthropic/claude") ||
		strings.Contains(name, "anthropic.claude") || strings.Contains(name, "anthropic/claude") ||
		strings.Contains(name, "claude")
}

// SupportsBedrockPromptCaching reports whether cache points are supported.
func SupportsBedrockPromptCaching(model *Model, env ProviderEnv) bool {
	candidates := GetModelMatchCandidates(model.ID, model.Name)
	hasClaudeRef := slices.ContainsFunc(candidates, func(candidate string) bool {
		return strings.Contains(candidate, "claude")
	})
	if !hasClaudeRef {
		// Inference-profile ARNs carry no model name; allow an explicit override.
		return GetProviderEnvValueOr("AWS_BEDROCK_FORCE_CACHE", env) == "1"
	}
	for _, candidate := range candidates {
		// Claude 5.
		if strings.Contains(candidate, "fable-5") || strings.Contains(candidate, "opus-5") ||
			strings.Contains(candidate, "sonnet-5") || strings.Contains(candidate, "haiku-5") {
			return true
		}
		// Claude 4.x.
		if strings.Contains(candidate, "-4-") {
			return true
		}
		if strings.Contains(candidate, "claude-3-7-sonnet") || strings.Contains(candidate, "claude-3-5-haiku") {
			return true
		}
	}
	return false
}

// SupportsBedrockThinkingSignature reports whether reasoning signatures are
// accepted (Anthropic Claude only).
func SupportsBedrockThinkingSignature(model *Model) bool { return IsAnthropicClaudeModel(model) }

// BuildBedrockSystemPrompt renders the system content blocks with an optional
// cache point (upstream buildSystemPrompt).
func BuildBedrockSystemPrompt(systemPrompt string, model *Model, cacheRetention CacheRetention, env ProviderEnv) []any {
	if systemPrompt == "" {
		return nil
	}
	blocks := []any{map[string]any{"text": systemPrompt}}
	if cacheRetention != CacheRetentionNone && SupportsBedrockPromptCaching(model, env) {
		cachePoint := map[string]any{"type": "default"}
		if cacheRetention == CacheRetentionLong {
			cachePoint["ttl"] = "1h"
		}
		blocks = append(blocks, map[string]any{"cachePoint": cachePoint})
	}
	return blocks
}

// NormalizeBedrockToolCallID sanitizes and truncates a tool-call id.
func NormalizeBedrockToolCallID(id string) string {
	sanitized := sanitizeID(id)
	if len(sanitized) > 64 {
		sanitized = sanitized[:64]
	}
	return sanitized
}

// bedrockNonBlankTextBlock renders a text block, or nil when blank.
func bedrockNonBlankTextBlock(text string) map[string]any {
	if JSTrim(text) == "" {
		return nil
	}
	return map[string]any{"text": text}
}

func bedrockRequiredTextBlock(text string) map[string]any {
	if block := bedrockNonBlankTextBlock(text); block != nil {
		return block
	}
	return map[string]any{"text": bedrockEmptyTextPlaceholder}
}

// SanitizeBedrockDocument strips empty keys from a document value.
func SanitizeBedrockDocument(value any) any {
	switch typed := value.(type) {
	case json.RawMessage:
		parsed, err := decodeOrderedJSON(typed)
		if err != nil {
			return json.RawMessage(`{}`)
		}
		sanitizeBedrockDocumentValue(parsed)
		return encodeSchemaValue(parsed)
	case []any:
		out := make([]any, 0, len(typed))
		for _, item := range typed {
			out = append(out, SanitizeBedrockDocument(item))
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for key, nested := range typed {
			if key == "" {
				continue
			}
			out[key] = SanitizeBedrockDocument(nested)
		}
		return out
	default:
		return value
	}
}

// createBedrockImageBlock renders an image block.
func createBedrockImageBlock(mimeType, data string) (map[string]any, error) {
	var format string
	switch mimeType {
	case "image/jpeg", "image/jpg":
		format = "jpeg"
	case "image/png":
		format = "png"
	case "image/gif":
		format = "gif"
	case "image/webp":
		format = "webp"
	default:
		return nil, fmt.Errorf("Unknown image type: %s", mimeType)
	}
	// upstream's base64ToBytes is atob(data), whose forgiving-base64 skips
	// ASCII whitespace and tolerates missing padding, so a server-supplied
	// image block that omits padding is valid there (D698).
	decoded, ok := atobDecode(data)
	if !ok {
		return nil, fmt.Errorf("Invalid base64 image data for %s", mimeType)
	}
	return map[string]any{"source": map[string]any{"bytes": decoded}, "format": format}, nil
}

// ConvertBedrockToolResultContent renders tool-result content blocks.
func ConvertBedrockToolResultContent(content UserContentList) ([]any, error) {
	var result []any
	for _, block := range content {
		switch typed := block.(type) {
		case ImageContent:
			image, err := createBedrockImageBlock(typed.MimeType, typed.Data)
			if err != nil {
				return nil, err
			}
			result = append(result, map[string]any{"image": image})
		case TextContent:
			if textBlock := bedrockNonBlankTextBlock(typed.Text); textBlock != nil {
				result = append(result, textBlock)
			}
		}
	}
	if len(result) == 0 {
		result = append(result, map[string]any{"text": bedrockEmptyTextPlaceholder})
	}
	return result, nil
}

// ConvertBedrockMessages converts a transcript into Converse messages
// (upstream convertMessages).
func ConvertBedrockMessages(context TranscriptContext, model *Model, cacheRetention CacheRetention, env ProviderEnv) ([]any, error) {
	messages := TransformMessages(WithoutInitialSystemMessage(context.Messages), model,
		func(id string, _ *Model, _ *AssistantMessage) string { return NormalizeBedrockToolCallID(id) })

	result := []any{}
	for index := 0; index < len(messages); index++ {
		message := messages[index]
		switch typed := message.(type) {
		case *UserMessage:
			var content []any
			if typed.Content.String() {
				content = append(content, bedrockRequiredTextBlock(typed.Content.Text))
			} else {
				for _, block := range typed.Content.Blocks {
					switch inner := block.(type) {
					case TextContent:
						if textBlock := bedrockNonBlankTextBlock(inner.Text); textBlock != nil {
							content = append(content, textBlock)
						}
					case ImageContent:
						image, err := createBedrockImageBlock(inner.MimeType, inner.Data)
						if err != nil {
							return nil, err
						}
						content = append(content, map[string]any{"image": image})
					}
				}
				if len(content) == 0 {
					content = append(content, map[string]any{"text": bedrockEmptyTextPlaceholder})
				}
			}
			result = append(result, map[string]any{"role": "user", "content": content})
		case *AssistantMessage:
			// Bedrock rejects empty content arrays.
			if len(typed.Content) == 0 {
				continue
			}
			var contentBlocks []any
			for _, block := range typed.Content {
				switch inner := block.(type) {
				case TextContent:
					if textBlock := bedrockNonBlankTextBlock(inner.Text); textBlock != nil {
						contentBlocks = append(contentBlocks, textBlock)
					}
				case ToolCall:
					contentBlocks = append(contentBlocks, map[string]any{
						"toolUse": map[string]any{
							"toolUseId": inner.ID,
							"name":      inner.Name,
							"input":     SanitizeBedrockDocument(inner.Arguments),
						},
					})
				case ThinkingContent:
					if model.Compat != nil && model.Compat.Bedrock != nil && model.Compat.Bedrock.SupportsReasoningReplay != nil && !*model.Compat.Bedrock.SupportsReasoningReplay {
						continue
					}
					// Encrypted reasoning replays as redactedContent.
					if inner.Redacted {
						if redacted := decodeBedrockRedactedContent(inner.ThinkingSignature); redacted != nil {
							contentBlocks = append(contentBlocks, map[string]any{
								"reasoningContent": map[string]any{"redactedContent": redacted},
							})
						}
						continue
					}
					thinking := inner.Thinking
					if JSTrim(thinking) == "" {
						continue
					}
					if SupportsBedrockThinkingSignature(model) {
						// A missing signature cannot be replayed; fall back to text.
						if inner.ThinkingSignature == nil || JSTrim(*inner.ThinkingSignature) == "" {
							contentBlocks = append(contentBlocks, map[string]any{"text": thinking})
						} else {
							contentBlocks = append(contentBlocks, map[string]any{
								"reasoningContent": map[string]any{
									"reasoningText": map[string]any{"text": thinking, "signature": *inner.ThinkingSignature},
								},
							})
						}
					} else {
						contentBlocks = append(contentBlocks, map[string]any{
							"reasoningContent": map[string]any{"reasoningText": map[string]any{"text": thinking}},
						})
					}
				}
			}
			if len(contentBlocks) == 0 {
				continue
			}
			result = append(result, map[string]any{"role": "assistant", "content": contentBlocks})
		case *ToolResultMessage:
			// Claude rejects error tool results that contain anything but text,
			// so for Claude their images follow all tool results of the turn
			// (#10794). Other models keep them in place. Bedrock requires
			// consecutive tool results in one user message.
			var toolResults []any
			var errorImages []any
			next := index
			for next < len(messages) {
				following, ok := messages[next].(*ToolResultMessage)
				if !ok {
					break
				}
				content := following.Content
				if IsAnthropicClaudeModel(model) {
					if split := SplitErrorToolResultImages(following); split != nil {
						content = contentListToUserContent(split.Content)
						errorImages = append(errorImages, map[string]any{"text": split.Caption})
						for _, image := range split.Images {
							imageBlock, err := createBedrockImageBlock(image.MimeType, image.Data)
							if err != nil {
								return nil, err
							}
							errorImages = append(errorImages, map[string]any{"image": imageBlock})
						}
					}
				}
				toolResult, err := bedrockToolResultBlock(following, content)
				if err != nil {
					return nil, err
				}
				toolResults = append(toolResults, toolResult)
				next++
			}
			index = next - 1
			result = append(result, map[string]any{"role": "user", "content": append(toolResults, errorImages...)})
		}
	}

	// A cache point on the last user message when caching is enabled.
	if cacheRetention != CacheRetentionNone && SupportsBedrockPromptCaching(model, env) && len(result) > 0 {
		last, ok := result[len(result)-1].(map[string]any)
		if ok && last["role"] == "user" {
			if content, ok := last["content"].([]any); ok {
				cachePoint := map[string]any{"type": "default"}
				if cacheRetention == CacheRetentionLong {
					cachePoint["ttl"] = "1h"
				}
				last["content"] = append(content, map[string]any{"cachePoint": cachePoint})
			}
		}
	}
	return result, nil
}

// bedrockToolResultBlock renders one tool result.
func bedrockToolResultBlock(message *ToolResultMessage, content UserContentList) (map[string]any, error) {
	blocks, err := ConvertBedrockToolResultContent(content)
	if err != nil {
		return nil, err
	}
	status := "success"
	if message.IsError {
		status = "error"
	}
	return map[string]any{
		"toolResult": map[string]any{
			"toolUseId": message.ToolCallID,
			"content":   blocks,
			"status":    status,
		},
	}, nil
}

func sanitizeBedrockDocumentValue(value *schemaValue) {
	if value.Object != nil {
		value.Object.delete("")
		for _, key := range value.Object.keys {
			sanitizeBedrockDocumentValue(value.Object.values[key])
		}
	}
	for _, item := range value.Array {
		sanitizeBedrockDocumentValue(item)
	}
}

// decodeBedrockRedactedContent decodes a stored redacted payload; a signature
// that is not base64 is dropped (upstream decodeRedactedContent).
func decodeBedrockRedactedContent(signature *string) []byte {
	if signature == nil || *signature == "" {
		return nil
	}
	// upstream's base64ToBytes is atob, whose forgiving-base64 skips ASCII
	// whitespace and tolerates missing padding; a signature that is not base64
	// at all is dropped rather than failing the request (D699).
	decoded, ok := atobDecode(*signature)
	if !ok {
		return nil
	}
	return decoded
}

// convertBedrockToolConfigWithPreferred renders the tool configuration
// (upstream convertToolConfig) and reports whether any strict tool was only
// preferred, so a strict-limit ValidationException can retry without those
// tools (pi v1.5.0 bedrock-converse-stream.ts). An invalid required strict
// schema is an error, so the stream stops before the payload hook or HTTP.
func convertBedrockToolConfigWithPreferred(tools []Tool, toolChoice string, toolChoiceName string, supportsStrictMode bool, disablePreferredStrictTools bool) (map[string]any, bool, error) {
	if len(tools) == 0 || toolChoice == "none" {
		return nil, false, nil
	}
	hasPreferredStrictTools := false
	bedrockTools := make([]any, 0, len(tools))
	for _, tool := range tools {
		preferred := PrefersJSONSchemaStrictSampling(tool)
		var strict, unset bool
		var err error
		if disablePreferredStrictTools && preferred {
			unset = true
		} else {
			strict, unset, err = ResolveJSONSchemaStrictSampling(tool, supportsStrictMode, nil)
			if err != nil {
				return nil, false, err
			}
		}
		if strict && preferred {
			hasPreferredStrictTools = true
		}
		spec := map[string]any{
			"name":        tool.Name,
			"description": tool.Description,
			"inputSchema": map[string]any{"json": GetJSONSchemaToolParameters(tool, strict)},
		}
		if !unset && strict {
			spec["strict"] = true
		}
		bedrockTools = append(bedrockTools, map[string]any{"toolSpec": spec})
	}

	var choice map[string]any
	switch toolChoice {
	case "auto":
		choice = map[string]any{"auto": map[string]any{}}
	case "any":
		choice = map[string]any{"any": map[string]any{}}
	case "":
	default:
		if toolChoice == "tool" && toolChoiceName != "" {
			choice = map[string]any{"tool": map[string]any{"name": toolChoiceName}}
		}
	}
	config := map[string]any{"tools": bedrockTools}
	if choice != nil {
		config["toolChoice"] = choice
	}
	return config, hasPreferredStrictTools, nil
}

var bedrockOpenAIGPTEffort = map[ThinkingLevel]string{
	ThinkMinimal: "low", ThinkLow: "low", ThinkMedium: "medium",
	ThinkHigh: "high", ThinkXHigh: "xhigh", ThinkMax: "max",
}

var bedrockOpenAIGPTOSSEffort = map[ThinkingLevel]string{
	ThinkMinimal: "low", ThinkLow: "low", ThinkMedium: "medium",
	ThinkHigh: "high", ThinkXHigh: "high", ThinkMax: "high",
}

func buildBedrockOpenAIReasoningFields(model *Model, level ThinkingLevel) map[string]any {
	candidates := GetModelMatchCandidates(model.ID, model.Name)
	for _, candidate := range candidates {
		if strings.Contains(candidate, "gpt-oss") {
			return map[string]any{"reasoning_effort": bedrockOpenAIGPTOSSEffort[level]}
		}
	}
	for _, candidate := range candidates {
		if strings.Contains(candidate, "gpt-") {
			effort := bedrockOpenAIGPTEffort[level]
			if mapped, ok := model.ThinkingLevelMap[level]; ok && mapped != nil {
				effort = *mapped
			}
			return map[string]any{"reasoning": map[string]any{"effort": effort}}
		}
	}
	return nil
}

// BuildBedrockAdditionalModelRequestFields renders the thinking fields
// (upstream buildAdditionalModelRequestFields).
func BuildBedrockAdditionalModelRequestFields(model *Model, options *BedrockOptions) map[string]any {
	if !model.Reasoning {
		return nil
	}
	reasoning := ThinkingLevel("")
	if options != nil {
		reasoning = options.Reasoning
	}
	isOpenAIGPT := false
	for _, candidate := range GetModelMatchCandidates(model.ID, model.Name) {
		if strings.Contains(candidate, "gpt-") {
			isOpenAIGPT = true
		}
	}
	if !IsAnthropicClaudeModel(model) && !isOpenAIGPT {
		// Other families (Kimi K3, GLM 5.3) take a flat reasoning_effort. Converse
		// forwards it without validating it, so send only values the model's
		// thinkingLevelMap lists. Off is sent too: without a value, models such as
		// Kimi K3.1 reason at max (bedrock-converse-stream.ts, pi v1.7.0).
		level := reasoning
		if level == "" {
			level = ThinkOff
		}
		if effort, ok := model.ThinkingLevelMap[level]; ok && effort != nil {
			return map[string]any{"reasoning_effort": *effort}
		}
		return nil
	}
	if reasoning == "" {
		return nil
	}
	if fields := buildBedrockOpenAIReasoningFields(model, options.Reasoning); fields != nil {
		return fields
	}
	if !IsAnthropicClaudeModel(model) {
		return nil
	}
	// GovCloud rejects Claude's thinking.display field.
	display := cmp.Or(options.ThinkingDisplay, "summarized")
	isGovCloud := IsGovCloudBedrockTarget(model, options)
	if isGovCloud {
		display = ""
	}
	// Replayed signed thinking blocks are bound to the system prompt and tools
	// they were created with; Bedrock 400s on replay after either changes unless
	// stale blocks are dropped. Skipped on GovCloud like display.
	useBlockBinding := !isGovCloud && SupportsThinkingBlockBinding(model)

	var result map[string]any
	if SupportsAdaptiveThinking(model.ID, model.Name) {
		thinking := map[string]any{"type": "adaptive"}
		if display != "" {
			thinking["display"] = display
		}
		if useBlockBinding {
			thinking["block_binding"] = map[string]any{"prefix_mismatch_behavior": "drop_block"}
		}
		result = map[string]any{
			"thinking":      thinking,
			"output_config": map[string]any{"effort": MapThinkingLevelToBedrockEffort(model, options.Reasoning)},
		}
		if useBlockBinding {
			result["anthropic_beta"] = []any{ThinkingBindingControlsBeta}
		}
	} else {
		defaultBudgets := map[ThinkingLevel]int{
			ThinkMinimal: 1024, ThinkLow: 2048, ThinkMedium: 8192,
			ThinkHigh: 16384, ThinkXHigh: 16384, ThinkMax: 16384,
		}
		// Custom budgets only cover token-based levels through high.
		level := options.Reasoning
		if level == ThinkXHigh || level == ThinkMax {
			level = ThinkHigh
		}
		budget := defaultBudgets[options.Reasoning]
		if options.ThinkingBudgets != nil {
			switch level {
			case ThinkMinimal:
				if options.ThinkingBudgets.Minimal != nil {
					budget = *options.ThinkingBudgets.Minimal
				}
			case ThinkLow:
				if options.ThinkingBudgets.Low != nil {
					budget = *options.ThinkingBudgets.Low
				}
			case ThinkMedium:
				if options.ThinkingBudgets.Medium != nil {
					budget = *options.ThinkingBudgets.Medium
				}
			case ThinkHigh:
				if options.ThinkingBudgets.High != nil {
					budget = *options.ThinkingBudgets.High
				}
			}
		}
		thinking := map[string]any{"type": "enabled", "budget_tokens": budget}
		if display != "" {
			thinking["display"] = display
		}
		result = map[string]any{"thinking": thinking}
	}

	interleaved := true
	if options.InterleavedThinking != nil {
		interleaved = *options.InterleavedThinking
	}
	if !SupportsAdaptiveThinking(model.ID, model.Name) && interleaved {
		result["anthropic_beta"] = []any{"interleaved-thinking-2025-05-14"}
	}
	return result
}

// bedrockRequestURL builds the ConverseStream endpoint.
func bedrockRequestURL(model *Model, region string, useExplicitEndpoint bool) string {
	base := strings.TrimRight(model.BaseURL, "/")
	if !useExplicitEndpoint || base == "" {
		base = fmt.Sprintf("https://bedrock-runtime.%s.amazonaws.com", region)
	}
	return base + "/model/" + strings.ReplaceAll(url.QueryEscape(model.ID), "+", "%20") + "/converse-stream"
}

// StreamBedrockConverse streams a Bedrock Converse request (upstream stream).
func StreamBedrockConverse(model *Model, context TranscriptContext, options *BedrockOptions) *AssistantMessageEventStream {
	stream := NewAssistantMessageEventStream()
	// Bedrock has no mid-conversation system messages: fold them into the prompt.
	normalizedContext := CollapseSystemMessages(context)

	go func() {
		ctx := bgCtx()
		if options != nil && options.Ctx != nil {
			ctx = options.Ctx
		}
		if options == nil {
			options = &BedrockOptions{}
		}
		output := &AssistantMessage{
			API: APIBedrockConverse, Provider: model.Provider, Model: model.ID,
			Usage: Usage{Cost: UsageCost{}}, StopReason: StopPending,
			Timestamp: time.Now().UnixMilli(),
		}
		var blocks []*bedrockBlock
		finalizeAll := func() {
			for _, block := range blocks {
				block.finalize()
			}
			syncBedrockContent(output, blocks)
		}
		fail := func(err error, requestID string, status int, headers http.Header) {
			finalizeAll()
			output.StopReason = abortableStopReason(ctx)
			message := FormatBedrockError(withBedrockStatus(err, status, headers))
			if output.StopReason == StopError {
				AppendBedrockFailureDiagnostic(output, withBedrockStatus(err, status, headers), requestID)
			}
			endStreamWithMessage(stream, output, message)
		}

		defer func() {
			if recovered := recover(); recovered != nil {
				if err, ok := recovered.(error); ok {
					fail(err, "", 0, nil)
				} else {
					fail(JSRecoveredError(recovered), "", 0, nil)
				}
			}
		}()

		// Region/endpoint resolution. optionsProfile is only the explicitly
		// configured profile (option or scoped credential env), which outranks
		// ambient env access keys. The ambient AWS_PROFILE used by the SDK
		// default chain is read separately.
		optionsProfile := options.Profile
		if optionsProfile == "" && options.Env != nil {
			optionsProfile = options.Env["AWS_PROFILE"]
		}
		configuredRegion := GetConfiguredBedrockRegion(options)
		hasAmbientConfiguredProfile := GetProviderEnvValueOr("AWS_PROFILE", nil) != ""
		endpointRegion := GetStandardBedrockEndpointRegion(model.BaseURL)
		useExplicitEndpoint := ShouldUseExplicitBedrockEndpoint(model.BaseURL, configuredRegion, hasAmbientConfiguredProfile)
		region := ResolveBedrockRegion(model, options, configuredRegion, endpointRegion, useExplicitEndpoint, hasAmbientConfiguredProfile)

		bearerToken, useBearerToken, skipAuth := ResolveBedrockBearerToken(options)
		var credentials AWSCredentials
		if skipAuth {
			credentials = AWSCredentials{AccessKeyID: "dummy-access-key", SecretAccessKey: "dummy-secret-key"}
		} else if configured, ok := GetConfiguredBedrockCredentials(options.Env); ok && optionsProfile == "" {
			credentials = configured
		} else {
			profile := optionsProfile
			if profile == "" {
				profile = GetProviderEnvValueOr("AWS_PROFILE", options.Env)
			}
			if profile != "" {
				if profileCredentials, ok := ResolveAWSProfileCredentials(profile, options.Env); ok {
					credentials = profileCredentials
				}
			}
		}

		// Request construction.
		cacheRetention := ResolveBedrockCacheRetention(options.CacheRetention, options.Env)
		var inferenceMaxTokens *int
		if options.MaxTokens != nil {
			inferenceMaxTokens = options.MaxTokens
		} else if IsAnthropicClaudeModel(model) {
			maxTokens := int(model.MaxTokens)
			inferenceMaxTokens = &maxTokens
		}
		initialSystemMessage := GetInitialSystemMessage(normalizedContext.Messages)
		initialSystemPrompt := ""
		if initialSystemMessage != nil {
			initialSystemPrompt = GetSystemMessageText(initialSystemMessage)
		}
		messages, err := ConvertBedrockMessages(normalizedContext, model, cacheRetention, options.Env)
		if err != nil {
			fail(err, "", 0, nil)
			return
		}
		supportsStrictMode := false
		if model.Compat != nil && model.Compat.Bedrock != nil && model.Compat.Bedrock.SupportsStrictMode != nil {
			supportsStrictMode = *model.Compat.Bedrock.SupportsStrictMode
		}
		inferenceConfig := map[string]any{}
		if inferenceMaxTokens != nil {
			inferenceConfig["maxTokens"] = *inferenceMaxTokens
		}
		if options.Temperature != nil {
			inferenceConfig["temperature"] = *options.Temperature
		}
		commandInput := map[string]any{
			"modelId":  model.ID,
			"messages": messages,
		}
		if system := BuildBedrockSystemPrompt(initialSystemPrompt, model, cacheRetention, options.Env); system != nil {
			commandInput["system"] = system
		}
		commandInput["inferenceConfig"] = inferenceConfig
		toolChoice := options.ToolChoice
		if toolChoice == "tool" && options.ToolChoiceName != "" {
			toolChoice = "tool"
		}
		if additional := BuildBedrockAdditionalModelRequestFields(model, options); additional != nil {
			encoded, err := marshalBedrockAdditionalFields(additional)
			if err != nil {
				fail(err, "", 0, nil)
				return
			}
			commandInput["additionalModelRequestFields"] = json.RawMessage(encoded)
		}
		if options.RequestMetadata != nil {
			metadata, err := marshalBedrockRequestMetadata(options.RequestMetadata, options.RequestMetadataOrder)
			if err != nil {
				fail(err, "", 0, nil)
				return
			}
			commandInput["requestMetadata"] = metadata
		}

		// A preferred strict tool can exceed Bedrock's strict-tool limits, which
		// it reports as a ValidationException before streaming starts. Retry once
		// without declaring those tools strict (pi v1.5.0
		// bedrock-converse-stream.ts).
		// A session that already had its strict tools rejected starts without
		// them (pi v1.5.2 api/strict-tool-limits.ts).
		disablePreferredStrictTools := HasExceededStrictToolLimits(options.SessionID)
		hasPreferredStrictTools := false
		var response *http.Response
		for {
			delete(commandInput, "toolConfig")
			toolConfig, hasPreferred, err := convertBedrockToolConfigWithPreferred(
				GetCurrentTools(normalizedContext.Messages), toolChoice, options.ToolChoiceName,
				supportsStrictMode, disablePreferredStrictTools)
			if err != nil {
				fail(err, "", 0, nil)
				return
			}
			if hasPreferred {
				hasPreferredStrictTools = true
			}
			if toolConfig != nil {
				commandInput["toolConfig"] = toolConfig
			}

			var payload any = commandInput
			requestModel := model
			if options.OnPayload != nil {
				// D-row D268: an image or redacted byte slice is base64 in this
				// JSON hook, where upstream supplies a native Uint8Array.
				hookPayload, err := marshalBedrockCommand(commandInput, true)
				if err != nil {
					fail(err, "", 0, nil)
					return
				}
				if next := options.OnPayload(hookPayload, model); next != nil {
					var target struct {
						ModelID string `json:"modelId"`
					}
					if err := json.Unmarshal(next, &target); err != nil {
						fail(err, "", 0, nil)
						return
					}
					if target.ModelID == "" {
						fail(errors.New("modelId is required"), "", 0, nil)
						return
					}
					copied := *model
					copied.ID = target.ModelID
					requestModel, payload = &copied, next
				}
			}
			body, err := marshalBedrockCommand(payload, false)
			if err != nil {
				fail(err, "", 0, nil)
				return
			}

			requestURL := bedrockRequestURL(requestModel, region, useExplicitEndpoint)
			customHeaders := map[string]string{}
			for name, value := range options.Headers {
				if value == nil {
					continue
				}
				if !IsReservedBedrockHeader(name) {
					customHeaders[name] = *value
				}
			}

			request, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(body))
			if err != nil {
				fail(err, "", 0, nil)
				return
			}
			request.Header.Set("content-type", "application/json")
			// D-row D266: detailed mode sends pi/1.4.0 in both UA headers,
			// without an aws-sdk-js/runtime prefix. The raw Go adapter emits
			// the escaped identity contribution, not fabricated SDK metadata.
			userAgent := bedrockIdentityUserAgent(options.Identity)
			request.Header.Set("User-Agent", userAgent)
			request.Header.Set("x-amz-user-agent", userAgent)
			for name, value := range customHeaders {
				request.Header.Set(name, value)
			}
			if useBearerToken {
				request.Header.Set("Authorization", "Bearer "+bearerToken)
			} else if !skipAuth || !credentials.IsZero() {
				if _, err := SignAWSRequest(request, body, credentials, "bedrock", region, time.Now()); err != nil {
					fail(err, "", 0, nil)
					return
				}
			}

			response, err = DoProviderRequestWithIdleTimeout(request, options.TimeoutMs, options.HTTPIdleTimeoutMs)
			if err != nil {
				fail(err, "", 0, nil)
				return
			}
			if response.StatusCode < 400 {
				break
			}
			raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
			_ = response.Body.Close()
			providerErr := bedrockHTTPError(response.StatusCode, response.Header, raw)
			if !disablePreferredStrictTools && hasPreferredStrictTools && ctxErr(ctx) == nil &&
				isBedrockStrictToolLimitError(providerErr) {
				disablePreferredStrictTools = true
				MarkStrictToolLimitsExceeded(options.SessionID)
				output.Diagnostics = append(output.Diagnostics, AssistantMessageDiagnostic{
					Type: "bedrock_strict_tools_fallback", Timestamp: time.Now().UnixMilli(),
					Error:   &DiagnosticErrorInfo{Message: providerErr.Error()},
					Details: json.RawMessage(`{"reason":"strict_tool_limits_exceeded"}`),
				})
				continue
			}
			fail(providerErr, response.Header.Get("x-amzn-requestid"), response.StatusCode, response.Header)
			return
		}
		defer func() { _ = response.Body.Close() }()
		requestID := response.Header.Get("x-amzn-requestid")
		reportResponse(options.OnResponse, response, model)

		stream.Push(AssistantMessageEvent{Type: EventStart, Partial: output})
		iterErr := readBedrockConverseStream(response.Body, model, output, stream, &blocks, options.OnProviderStreamEvent)
		if iterErr != nil {
			fail(iterErr, requestID, response.StatusCode, response.Header)
			return
		}
		if ctxErr(ctx) != nil {
			fail(errRequestAborted, requestID, response.StatusCode, response.Header)
			return
		}
		if output.StopReason == StopPending {
			fail(errors.New("Bedrock stream ended without a stop reason"), requestID, response.StatusCode, response.Header)
			return
		}
		if output.StopReason == StopError || output.StopReason == StopAborted {
			message := "An unknown error occurred"
			if output.ErrorMessage != nil {
				message = *output.ErrorMessage
			}
			fail(errors.New(message), requestID, response.StatusCode, response.Header)
			return
		}
		// A stream can settle without stopping every block.
		finalizeAll()
		stream.Push(AssistantMessageEvent{Type: EventDone, Reason: output.StopReason, Message: output})
		stream.End(&output)
	}()
	return stream
}

// isBedrockStrictToolLimitError reports Bedrock's pre-stream ValidationException
// for request strict-tool limits (pi v1.5.0 constrained-sampling.ts).
func isBedrockStrictToolLimitError(err error) bool {
	var providerErr *ProviderError
	if !errors.As(err, &providerErr) || providerErr.Status != http.StatusBadRequest || providerErr.Code != "ValidationException" {
		return false
	}
	message := providerErr.Message
	return strings.Contains(message, "The compiled grammar is too large") ||
		strings.Contains(message, "Too many strict tools (") ||
		strings.Contains(message, "Schemas contains too many parameters with union types (")
}

func bedrockHTTPError(status int, headers http.Header, raw []byte) error {
	fields := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
			if _, parseErr := canonicalJavaScriptJSON(raw); parseErr == nil {
				fields = map[string]json.RawMessage{}
			} else {
				// The AWS SDK throws the JSON deserialization SyntaxError here.
				// Keep the Go adapter's status/body diagnostic until the V8
				// wording is deliberately emulated (D270).
				return &ProviderError{
					Status: status, Headers: headers,
					Message: fmt.Sprintf("%d %s: %s", status, http.StatusText(status), string(raw)),
					Body:    string(raw),
				}
			}
		}
	}
	message := "UnknownError"
	for _, key := range []string{"message", "Message"} {
		if value, ok := bedrockErrorMessageText(fields[key]); ok && value != "" {
			message = value
			break
		}
	}
	code := headers.Get("x-amzn-errortype")
	if code == "" {
		for _, key := range []string{"code", "__type"} {
			if value, ok := bedrockHTTPErrorFieldString(fields[key]); ok {
				code = value
				break
			}
		}
	}
	code = sanitizeBedrockHTTPErrorCode(code)
	var body string
	if errorBody, ok := fields["error"]; ok && len(errorBody) > 0 && errorBody[0] == '{' {
		if encoded, err := canonicalJavaScriptJSON(errorBody); err == nil {
			body = string(encoded)
		}
	}
	if code == "" {
		code = "Unknown"
	}
	return &ProviderError{Status: status, Headers: headers, Message: message, Code: code, Body: body}
}

func bedrockHTTPErrorFieldString(raw json.RawMessage) (string, bool) {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, text != ""
	}
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		return number.String(), true
	}
	return "", false
}

func sanitizeBedrockHTTPErrorCode(code string) string {
	if index := strings.IndexAny(code, ",:"); index >= 0 {
		code = code[:index]
	}
	if index := strings.LastIndex(code, "#"); index >= 0 {
		code = code[index+1:]
	}
	return code
}

// withBedrockStatus attaches HTTP metadata to an error for formatting and
// diagnostics.
func withBedrockStatus(err error, status int, headers http.Header) error {
	providerErr, ok := errors.AsType[*ProviderError](err)
	if !ok {
		if status == 0 {
			return err
		}
		return &ProviderError{
			Status: status, Headers: headers, Message: err.Error(),
			Code: bedrockExceptionCode(err),
		}
	}
	if providerErr.Code == "" {
		providerErr.Code = bedrockExceptionCode(err)
	}
	return providerErr
}

// readBedrockConverseStream decodes and folds the event stream.
func readBedrockConverseStream(
	body io.Reader, model *Model, output *AssistantMessage, stream *AssistantMessageEventStream,
	blocks *[]*bedrockBlock, onProviderStreamEvent func(json.RawMessage, *Model),
) error {
	for {
		message, err := ReadAWSEventStreamMessage(body)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		messageType := awsHeaderValueString(message.Headers[":message-type"])
		eventType := awsHeaderValueString(message.Headers[":event-type"])
		exceptionType := awsHeaderValueString(message.Headers[":exception-type"])
		if onProviderStreamEvent != nil {
			eventKey := eventType
			if messageType == "exception" || messageType == "error" {
				eventKey = exceptionType
			}
			if eventKey != "" {
				data, err := MarshalJSON(map[string]json.RawMessage{eventKey: message.Payload})
				if err != nil {
					return err
				}
				onProviderStreamEvent(data, model)
			}
		}
		switch messageType {
		case "exception", "error":
			var payload struct {
				Message string `json:"message"`
			}
			_ = json.Unmarshal(message.Payload, &payload)
			return &BedrockServiceError{Code: bedrockExceptionClassName(exceptionType), Message: payload.Message}
		}
		if err := applyBedrockConverseEvent(eventType, message.Payload, model, output, stream, blocks); err != nil {
			return err
		}
	}
}

func awsHeaderValueString(value any) string {
	text, _ := value.(string)
	return text
}

// applyBedrockConverseEvent folds one Converse stream event into the output.
func applyBedrockConverseEvent(eventType string, payload []byte, model *Model, output *AssistantMessage, stream *AssistantMessageEventStream, blocks *[]*bedrockBlock) error {
	switch eventType {
	case "messageStart":
		var event struct {
			Role string `json:"role"`
		}
		if err := json.Unmarshal(payload, &event); err != nil {
			return err
		}
		if event.Role != "assistant" {
			return errors.New("Unexpected assistant message start but got user message start instead")
		}
		stream.Push(AssistantMessageEvent{Type: EventStart, Partial: output})
	case "contentBlockStart":
		var event struct {
			ContentBlockIndex int `json:"contentBlockIndex"`
			Start             *struct {
				ToolUse *struct {
					ToolUseID string `json:"toolUseId"`
					Name      string `json:"name"`
				} `json:"toolUse"`
			} `json:"start"`
		}
		if err := json.Unmarshal(payload, &event); err != nil {
			return err
		}
		if event.Start != nil && event.Start.ToolUse != nil {
			block := &bedrockBlock{
				kind: "toolCall", contentIndex: event.ContentBlockIndex,
				toolCall: ToolCall{
					ID: event.Start.ToolUse.ToolUseID, Name: event.Start.ToolUse.Name,
					Arguments: json.RawMessage(`{}`),
				},
			}
			*blocks = append(*blocks, block)
			syncBedrockContent(output, *blocks)
			stream.Push(AssistantMessageEvent{
				Type: EventToolcallStart, ContentIndex: len(*blocks) - 1, Partial: output,
			})
		}
	case "contentBlockDelta":
		var event struct {
			ContentBlockIndex int `json:"contentBlockIndex"`
			Delta             struct {
				Text    *string `json:"text"`
				ToolUse *struct {
					Input string `json:"input"`
				} `json:"toolUse"`
				ReasoningContent *struct {
					Text            *string `json:"text"`
					Signature       *string `json:"signature"`
					RedactedContent []byte  `json:"redactedContent"`
				} `json:"reasoningContent"`
			} `json:"delta"`
		}
		if err := json.Unmarshal(payload, &event); err != nil {
			return err
		}
		index := slices.IndexFunc(*blocks, func(block *bedrockBlock) bool {
			return block.contentIndex == event.ContentBlockIndex
		})
		switch {
		case event.Delta.Text != nil:
			if index == -1 {
				// Bedrock sends no contentBlockStart for text blocks.
				*blocks = append(*blocks, &bedrockBlock{kind: "text", contentIndex: event.ContentBlockIndex})
				index = len(*blocks) - 1
				syncBedrockContent(output, *blocks)
				stream.Push(AssistantMessageEvent{Type: EventTextStart, ContentIndex: index, Partial: output})
			}
			block := (*blocks)[index]
			if block.kind == "text" {
				block.text.WriteString(*event.Delta.Text)
				syncBedrockContent(output, *blocks)
				stream.Push(AssistantMessageEvent{
					Type: EventTextDelta, ContentIndex: index, Delta: *event.Delta.Text, Partial: output,
				})
			}
		case event.Delta.ToolUse != nil && index != -1 && (*blocks)[index].kind == "toolCall":
			block := (*blocks)[index]
			block.toolCall.Arguments = block.args.Append(event.Delta.ToolUse.Input)
			syncBedrockContent(output, *blocks)
			stream.Push(AssistantMessageEvent{
				Type: EventToolcallDelta, ContentIndex: index, Delta: event.Delta.ToolUse.Input, Partial: output,
			}.withArguments(&block.args))
		case event.Delta.ReasoningContent != nil:
			if index == -1 {
				*blocks = append(*blocks, &bedrockBlock{kind: "thinking", contentIndex: event.ContentBlockIndex})
				index = len(*blocks) - 1
				syncBedrockContent(output, *blocks)
				stream.Push(AssistantMessageEvent{Type: EventThinkingStart, ContentIndex: index, Partial: output})
			}
			block := (*blocks)[index]
			if block.kind == "thinking" {
				reasoning := event.Delta.ReasoningContent
				if reasoning.Text != nil && *reasoning.Text != "" {
					block.thinking.WriteString(*reasoning.Text)
					syncBedrockContent(output, *blocks)
					stream.Push(AssistantMessageEvent{
						Type: EventThinkingDelta, ContentIndex: index, Delta: *reasoning.Text, Partial: output,
					})
				}
				// The signature holds either an Anthropic signature or an opaque
				// redacted payload, never both.
				if reasoning.Signature != nil && !block.redacted {
					block.thinkingSignature += *reasoning.Signature
				}
				if len(reasoning.RedactedContent) > 0 {
					if !block.redacted {
						block.redacted = true
						block.thinkingSignature = ""
						block.thinking.WriteString(redactedThinkingPlaceholder)
						syncBedrockContent(output, *blocks)
						stream.Push(AssistantMessageEvent{
							Type: EventThinkingDelta, ContentIndex: index,
							Delta: redactedThinkingPlaceholder, Partial: output,
						})
					}
					block.redactedChunks = append(block.redactedChunks, reasoning.RedactedContent)
				}
			}
		}
	case "contentBlockStop":
		var event struct {
			ContentBlockIndex int `json:"contentBlockIndex"`
		}
		if err := json.Unmarshal(payload, &event); err != nil {
			return err
		}
		index := slices.IndexFunc(*blocks, func(block *bedrockBlock) bool {
			return block.contentIndex == event.ContentBlockIndex
		})
		if index == -1 {
			return nil
		}
		block := (*blocks)[index]
		block.contentIndex = -1
		switch block.kind {
		case "text":
			stream.Push(AssistantMessageEvent{
				Type: EventTextEnd, ContentIndex: index, Content: block.text.String(), Partial: output,
			})
		case "thinking":
			block.flushRedactedContent()
			syncBedrockContent(output, *blocks)
			stream.Push(AssistantMessageEvent{
				Type: EventThinkingEnd, ContentIndex: index, Content: block.thinking.String(), Partial: output,
			})
		case "toolCall":
			block.toolCall.Arguments, block.toolCall.ArgumentsError = block.args.Finish()
			block.args.Reset()
			syncBedrockContent(output, *blocks)
			call := block.toolCall
			stream.Push(AssistantMessageEvent{
				Type: EventToolcallEnd, ContentIndex: index, ToolCall: &call, Partial: output,
			})
		}
	case "messageStop":
		var event struct {
			StopReason string `json:"stopReason"`
		}
		if err := json.Unmarshal(payload, &event); err != nil {
			return err
		}
		output.RawStopReason = &event.StopReason
		stopReason, errorMessage := MapBedrockStopReason(event.StopReason)
		output.StopReason = stopReason
		if errorMessage != "" {
			output.ErrorMessage = &errorMessage
		}
	case "metadata":
		var event struct {
			Usage *struct {
				InputTokens           *int64 `json:"inputTokens"`
				OutputTokens          *int64 `json:"outputTokens"`
				CacheReadInputTokens  *int64 `json:"cacheReadInputTokens"`
				CacheWriteInputTokens *int64 `json:"cacheWriteInputTokens"`
				TotalTokens           *int64 `json:"totalTokens"`
				// A pointer keeps "no cacheDetails" distinct from an empty
				// list: upstream leaves cacheWrite1h undefined in the first
				// case and writes 0 in the second.
				CacheDetails *[]struct {
					TTL         string `json:"ttl"`
					InputTokens *int64 `json:"inputTokens"`
				} `json:"cacheDetails"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(payload, &event); err != nil {
			return err
		}
		if event.Usage != nil {
			usage := event.Usage
			output.Usage.Input = deref(usage.InputTokens)
			output.Usage.Output = deref(usage.OutputTokens)
			output.Usage.CacheRead = deref(usage.CacheReadInputTokens)
			output.Usage.CacheWrite = deref(usage.CacheWriteInputTokens)
			if usage.CacheDetails != nil {
				var oneHourNumber float64
				for _, detail := range *usage.CacheDetails {
					if detail.TTL == "1h" {
						oneHourNumber += float64(deref(detail.InputTokens))
					}
				}
				oneHour := jsnum.ToInt64(oneHourNumber)
				output.Usage.CacheWrite1h = &oneHour
			}
			output.Usage.TotalTokens = deref(usage.TotalTokens)
			if output.Usage.TotalTokens == 0 {
				output.Usage.TotalTokens = jsnum.ToInt64(float64(output.Usage.Input) + float64(output.Usage.Output))
			}
			CalculateCost(model, &output.Usage)
		}
	}
	return nil
}

// bedrockExceptionClassName maps the event stream's exception member name to
// the modeled exception class name, which is what upstream reads as the AWS
// SDK error's name: `throttlingException` becomes `ThrottlingException`. The
// prefix table and the diagnostic errorCode are keyed on the class name.
func bedrockExceptionClassName(member string) string {
	if member == "" {
		return ""
	}
	first, size := utf8.DecodeRuneInString(member)
	return string(unicode.ToUpper(first)) + member[size:]
}

// bedrockErrorMessageText renders an error body's message field the way the
// AWS SDK does on the reference, where JavaScript stringifies whatever the body
// held: 123 reports "123", true reports "true", an object reports
// "[object Object]" and an array joins its items with commas. A null value is
// absent, so the caller keeps its placeholder.
func bedrockErrorMessageText(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return "", false
	}
	switch trimmed[0] {
	case '"':
		var text string
		if json.Unmarshal(trimmed, &text) != nil {
			return "", false
		}
		return text, true
	case 't':
		return "true", true
	case 'f':
		return "false", true
	case '{':
		return "[object Object]", true
	case '[':
		var items []json.RawMessage
		if json.Unmarshal(trimmed, &items) != nil {
			return "", false
		}
		parts := make([]string, 0, len(items))
		for _, item := range items {
			text, ok := bedrockErrorMessageText(item)
			if !ok {
				text = "null"
			}
			parts = append(parts, text)
		}
		return strings.Join(parts, ","), true
	}
	var number float64
	if json.Unmarshal(trimmed, &number) != nil {
		return "", false
	}
	return JSNumberToString(number), true
}

// bedrockExceptionCode carries the AWS modeled exception name.
func bedrockExceptionCode(err error) string {
	if awsErr, ok := errors.AsType[*BedrockServiceError](err); ok {
		return awsErr.Code
	}
	return ""
}

// BedrockServiceError is one modeled Bedrock exception from a stream event.
type BedrockServiceError struct {
	Code    string
	Message string
}

func (e *BedrockServiceError) Error() string { return e.Message }

// StreamBedrockConverseSimple maps simple options onto Bedrock options
// (upstream streamSimple).
func StreamBedrockConverseSimple(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
	if options == nil {
		options = &SimpleStreamOptions{}
	}
	bedrockOptions := &BedrockOptions{StreamOptions: withSimpleMaxTokens(model, context, options.StreamOptions)}
	if options.ToolChoice != nil {
		switch *options.ToolChoice {
		case ToolChoiceAuto:
			bedrockOptions.ToolChoice = "auto"
		case ToolChoiceNone:
			bedrockOptions.ToolChoice = "none"
		}
	}
	if options.Reasoning == "" {
		return StreamBedrockConverse(model, context, bedrockOptions)
	}
	bedrockOptions.Reasoning = options.Reasoning
	bedrockOptions.ThinkingBudgets = options.ThinkingBudgets

	if !IsAnthropicClaudeModel(model) {
		return StreamBedrockConverse(model, context, bedrockOptions)
	}
	if SupportsAdaptiveThinking(model.ID, model.Name) {
		return StreamBedrockConverse(model, context, bedrockOptions)
	}

	// Token-budget thinking: fit the budget under the model's output cap, then
	// under the context window.
	baseMaxTokens := bedrockOptions.MaxTokens
	adjustedMaxTokens, thinkingBudget := AdjustMaxTokensForThinking(
		baseMaxTokens, int(model.MaxTokens), options.Reasoning, options.ThinkingBudgets)
	maxTokens := ClampMaxTokensToContext(model, context, adjustedMaxTokens)
	bedrockOptions.MaxTokens = new(maxTokens)

	budgets := ThinkingBudgets{}
	if options.ThinkingBudgets != nil {
		budgets = *options.ThinkingBudgets
	}
	clampedReasoning := ClampReasoning(options.Reasoning)
	room := max(0, maxTokens-1024)
	budget := min(thinkingBudget, room)
	switch clampedReasoning {
	case ThinkMinimal:
		budgets.Minimal = new(budget)
	case ThinkLow:
		budgets.Low = new(budget)
	case ThinkMedium:
		budgets.Medium = new(budget)
	case ThinkHigh, ThinkXHigh, ThinkMax:
		budgets.High = new(budget)
	}
	bedrockOptions.ThinkingBudgets = &budgets
	return StreamBedrockConverse(model, context, bedrockOptions)
}

// BedrockAPIKeyAuth is the Bedrock auth that accepts a bearer token, an AWS
// profile, or the ambient credential chain (upstream bedrockAuth).
func BedrockAPIKeyAuth() *ApiKeyAuth {
	return &ApiKeyAuth{
		Name: "AWS credentials or bearer token",
		Login: func(interaction *AuthInteraction) (*ApiKeyCredential, error) {
			method, err := interaction.Prompt(AuthPrompt{
				Type:    AuthPromptSelect,
				Message: "Select Amazon Bedrock authentication method:",
				SelectOptions: []AuthSelectOption{
					{ID: "bearer-token", Label: "Bearer token"},
					{ID: "aws-profile", Label: "AWS profile"},
					{ID: "credential-chain", Label: "Existing AWS credential chain"},
				},
			})
			if err != nil {
				return nil, err
			}
			if method == "bearer-token" {
				key, perr := interaction.Prompt(AuthPrompt{Type: AuthPromptSecret, Message: "Enter Amazon Bedrock bearer token"})
				if perr != nil {
					return nil, perr
				}
				return NewApiKeyCredential(key), nil
			}
			// Every AWS method, and an unknown one before it fails, sees the
			// credential notice first, as upstream notifies before branching.
			if interaction.Notify != nil {
				interaction.Notify(AuthEvent{
					Type:    AuthEventInfo,
					Message: "Amazon Bedrock supports AWS profiles, IAM credentials, and role-based credentials.",
					Links: []AuthInfoLink{{
						Label: "AWS credential provider chain",
						URL:   "https://docs.aws.amazon.com/sdkref/latest/guide/standardized-credentials.html",
					}},
				})
			}
			switch method {
			case "aws-profile":
				profile, perr := interaction.Prompt(AuthPrompt{Type: AuthPromptText, Message: "Enter AWS profile name"})
				if perr != nil {
					return nil, perr
				}
				return &ApiKeyCredential{Env: ProviderEnv{"AWS_PROFILE": profile}}, nil
			case "credential-chain":
				if _, perr := interaction.Prompt(AuthPrompt{
					Type:    AuthPromptText,
					Message: "Configure AWS credentials, then press Enter to continue",
				}); perr != nil {
					return nil, perr
				}
				return &ApiKeyCredential{}, nil
			default:
				return nil, fmt.Errorf("Unknown Amazon Bedrock auth method: %s", method)
			}
		},
		Resolve: func(input AuthResolveInput) (*AuthResult, error) {
			if err := ctxErr(input.Ctx2); err != nil {
				return nil, err
			}
			if input.Credential != nil && input.Credential.Key != "" {
				return &AuthResult{
					Auth: ModelAuth{APIKey: input.Credential.Key}, Env: input.Credential.Env,
					Source: "stored credential",
				}, nil
			}
			if _, ok := input.Ctx.Env("AWS_BEARER_TOKEN_BEDROCK"); ok {
				return &AuthResult{Source: "AWS_BEARER_TOKEN_BEDROCK"}, nil
			}
			storedProfile := ""
			if input.Credential != nil && input.Credential.Env != nil {
				storedProfile = input.Credential.Env["AWS_PROFILE"]
			}
			_, hasAmbientProfile := input.Ctx.Env("AWS_PROFILE")
			if storedProfile != "" || hasAmbientProfile {
				source := "AWS_PROFILE"
				if storedProfile != "" {
					source = "stored credential"
				}
				var env ProviderEnv
				if input.Credential != nil {
					env = input.Credential.Env
				}
				return &AuthResult{Env: env, Source: source}, nil
			}
			_, hasAccessKey := input.Ctx.Env("AWS_ACCESS_KEY_ID")
			_, hasSecret := input.Ctx.Env("AWS_SECRET_ACCESS_KEY")
			if hasAccessKey && hasSecret {
				return &AuthResult{Source: "AWS access keys"}, nil
			}
			if _, ok := input.Ctx.Env("AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"); ok {
				return &AuthResult{Source: "ECS task role"}, nil
			}
			if _, ok := input.Ctx.Env("AWS_CONTAINER_CREDENTIALS_FULL_URI"); ok {
				return &AuthResult{Source: "ECS task role"}, nil
			}
			if _, ok := input.Ctx.Env("AWS_WEB_IDENTITY_TOKEN_FILE"); ok {
				return &AuthResult{Source: "web identity token"}, nil
			}
			return nil, nil
		},
	}
}

// BedrockStreams adapts the Bedrock Converse implementation.
type BedrockStreams struct{}

func (BedrockStreams) Stream(model *Model, context TranscriptContext, options *StreamOptions) *AssistantMessageEventStream {
	return StreamBedrockConverse(model, context, &BedrockOptions{StreamOptions: derefStreamOptionsValue(options)})
}

func (BedrockStreams) StreamSimple(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
	return StreamBedrockConverseSimple(model, context, options)
}

// AmazonBedrockProvider builds the built-in Bedrock provider (upstream
// amazonBedrockProvider).
func AmazonBedrockProvider() *Provider {
	return CreateProvider(CreateProviderOptions{
		ID:     "amazon-bedrock",
		Name:   "Amazon Bedrock",
		Auth:   ProviderAuth{APIKey: BedrockAPIKeyAuth()},
		Models: GetBuiltinModels("amazon-bedrock"),
		Single: BedrockStreams{},
	})
}
