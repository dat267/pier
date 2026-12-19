// Package ai is a faithful Go port of @earendil-works/pi-ai's core: the unified
// multi-provider LLM types, the AssistantMessageEvent protocol, and the
// channel-based EventStream.
//
// Ground truth: pi/packages/ai/src/types.ts at the pinned upstream commit.
// JSON field names match upstream byte-for-byte so transcripts and wire
// payloads stay interoperable with pi.
package ai

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
)

// KnownApi enumerates the APIs with concrete implementations upstream.
type KnownApi = string

const (
	APIOpenAICompletions            KnownApi = "openai-completions"
	APIMistralConversations         KnownApi = "mistral-conversations"
	APIOpenAIResponses              KnownApi = "openai-responses"
	APIAzureOpenAIResponses         KnownApi = "azure-openai-responses"
	APIOpenAICodexResponses         KnownApi = "openai-codex-responses"
	APIAnthropicMessages            KnownApi = "anthropic-messages"
	APIBedrockConverse              KnownApi = "bedrock-converse-stream"
	APIGoogleGenerativeAI           KnownApi = "google-generative-ai"
	APIGoogleInteractions           KnownApi = "google-interactions"
	APIGoogleVertex                 KnownApi = "google-vertex"
	APIPiMessages                   KnownApi = "pi-messages"
	APIOpenAIDecisions              KnownApi = "openai-decisions"
	APITypeSafeSystemOne            KnownApi = "typesafe-system-one"
	APICloudflareWorkersAISystemOne KnownApi = "cloudflare-workers-ai-system-one"
)

// Api is a known or custom API identifier.
type Api = string

// ProviderId is a known or custom provider identifier.
type ProviderId = string

// ToolChoice is the provider-neutral tool selection for simple requests.
type ToolChoice = string

const (
	ToolChoiceAuto ToolChoice = "auto"
	ToolChoiceNone ToolChoice = "none"
)

// ThinkingLevel is a pi thinking level.
type ThinkingLevel = string

const (
	ThinkMinimal ThinkingLevel = "minimal"
	ThinkLow     ThinkingLevel = "low"
	ThinkMedium  ThinkingLevel = "medium"
	ThinkHigh    ThinkingLevel = "high"
	ThinkXHigh   ThinkingLevel = "xhigh"
	ThinkMax     ThinkingLevel = "max"
)

// ModelThinkingLevel is a thinking level or "off".
type ModelThinkingLevel = string

const ThinkOff ModelThinkingLevel = "off"

// ThinkingLevelMap maps pi thinking levels to provider/model-specific values.
// Missing keys use provider defaults; nil marks a level as unsupported.
type ThinkingLevelMap map[ModelThinkingLevel]*string

// SamplingParams are provider sampling parameters.
type SamplingParams = map[string]json.RawMessage

// SamplingParamsByThinkingLevel selects sampling parameters by effective pi
// thinking level.
type SamplingParamsByThinkingLevel = map[ModelThinkingLevel]SamplingParams

// CacheRetention is a prompt cache retention preference.
type CacheRetention = string

const (
	CacheRetentionNone  CacheRetention = "none"
	CacheRetentionShort CacheRetention = "short"
	CacheRetentionLong  CacheRetention = "long"
)

// Transport is the preferred transport for providers that support multiple.
type Transport = string

const (
	TransportSSE Transport = "sse"
	// TransportWebsocket and TransportWebsocketCached are WebSocket transports
	// upstream offers where a provider supports them; the port rejects them with
	// the adapter's documented error (see openai_codex_responses.go).
	TransportWebsocket       Transport = "websocket"
	TransportWebsocketCached Transport = "websocket-cached"
	TransportAuto            Transport = "auto"
)

// ProviderEnv is provider-scoped environment overrides. Values take
// precedence over the process environment.
type ProviderEnv map[string]string

// ProviderHeaders maps header names to values. A nil value suppresses a
// provider/API default header with the same name.
type ProviderHeaders map[string]*string

// SessionAffinityFormat selects the session-affinity header format.
type SessionAffinityFormat = string

const (
	SessionAffinityOpenAI SessionAffinityFormat = "openai"
	// SessionAffinityOpenAINoSession keeps the request-id and affinity headers
	// but omits session_id; any other format behaves the same way.
	SessionAffinityOpenAINoSession SessionAffinityFormat = "openai-nosession"

	SessionAffinityOpenRouter SessionAffinityFormat = "openrouter"
)

// ProviderResponse is the raw HTTP response surface exposed to onResponse.
type ProviderResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
}

// ThinkingTokenBudgetField names the top-level request field used to cap
// reasoning tokens on OpenAI-compatible servers.
type ThinkingTokenBudgetField = string

const (
	ThinkingTokenBudgetVLLM     ThinkingTokenBudgetField = "thinking_token_budget"
	ThinkingTokenBudgetQwen     ThinkingTokenBudgetField = "thinking_budget"
	ThinkingTokenBudgetLlamaCPP ThinkingTokenBudgetField = "thinking_budget_tokens"
)

// ThinkingBudgets holds token budgets for each thinking level
// (token-based providers only).
type ThinkingBudgets struct {
	Minimal *int `json:"minimal,omitempty"`
	Low     *int `json:"low,omitempty"`
	Medium  *int `json:"medium,omitempty"`
	High    *int `json:"high,omitempty"`
}

// DeferredRequest asks a capable provider to return a durable handle and
// continue the request asynchronously (upstream's `deferred` option).
type DeferredRequest struct {
	// Window is "15m", "1h", or "24h".
	Window string
}

// StreamOptions are the options all providers share.
type StreamOptions struct {
	// Ctx is upstream's AbortSignal: cancel it to abort the request.
	// Nil means context.Background().
	Ctx    context.Context
	APIKey string
	// APIKeySet distinguishes an explicit empty key from an omitted key.
	APIKeySet bool
	Env       ProviderEnv
	// Headers are merged with provider defaults; caller values override
	// default headers. A nil value suppresses a default header.
	Headers ProviderHeaders
	// Identity selects the User-Agent and provider attribution headers.
	// Nil sends the detailed pi user agent with no attribution.
	Identity            *ClientIdentity
	Temperature         *float64
	SamplingParams      SamplingParams
	SamplingParamsOrder []string
	MaxTokens           *int
	Transport           Transport
	CacheRetention      CacheRetention
	SessionID           string
	// DisableContinuation asks the provider not to use or record server-side
	// continuation state for this request (Anthropic message threads). Set it
	// for replays such as cache warming, which must not replace the state of
	// the real conversation. It is a pointer because the reference's field is
	// `disableContinuation?: boolean`: the proxy request forwards an explicit
	// false while an omitted value stays absent (proxy.ts:91).
	DisableContinuation *bool
	// TimeoutMs is the provider request's SDK timeout, when supported.
	TimeoutMs *int
	// HTTPIdleTimeoutMs is the independent global Undici dispatcher timeout.
	HTTPIdleTimeoutMs         *int
	MaxRetries                *int
	MaxRetryDelayMs           *int
	Metadata                  map[string]json.RawMessage
	WebsocketConnectTimeoutMs *int
	// TransformHeaders runs over the merged auth/request header set before the
	// request (upstream ModelsRequestTransforms.transformHeaders, which rides on
	// request options through every layer).
	TransformHeaders func(headers ProviderHeaders) ProviderHeaders
	// OnPayload inspects or replaces provider payloads before sending.
	// Return nil to keep the payload unchanged.
	OnPayload func(payload json.RawMessage, model *Model) json.RawMessage
	// OnResponse is invoked after an HTTP response is received.
	OnResponse func(response ProviderResponse, model *Model)
	// OnProviderStreamEvent observes each parsed provider event before
	// normalization. Treat data as read-only. Unsupported adapters ignore it.
	OnProviderStreamEvent func(data json.RawMessage, model *Model)
	// Deferred asks a capable provider to return a durable handle and
	// continue the request asynchronously.
	Deferred *DeferredRequest
}

// SimpleStreamOptions adds reasoning and tool selection to StreamOptions for
// streamSimple()/completeSimple().
type SimpleStreamOptions struct {
	StreamOptions
	// ToolChoice is provider-neutral tool selection. When nil, adapters use
	// provider-specific behavior.
	ToolChoice *ToolChoice
	Reasoning  ThinkingLevel
	// ThinkingBudgets are custom token budgets for thinking levels
	// (token-based providers only).
	ThinkingBudgets *ThinkingBudgets
}

// Usage is token usage and cost for one assistant message.
type Usage struct {
	Input       int64     `json:"input"`
	Output      int64     `json:"output"`
	CacheRead   int64     `json:"cacheRead"`
	CacheWrite  int64     `json:"cacheWrite"`
	TotalTokens int64     `json:"totalTokens"`
	Cost        UsageCost `json:"cost"`
	// The optional splits follow Cost here, which is the shape the Anthropic
	// and Bedrock streams reach by assigning onto a finished literal (D641).
	//
	// CacheWrite1h is the subset of CacheWrite written with 1h retention.
	// Only Anthropic reports this split.
	CacheWrite1h *int64 `json:"cacheWrite1h,omitempty"`
	// Reasoning is the reasoning/thinking token count when the provider
	// reports it. A subset of Output. Nil when the provider doesn't.
	Reasoning *int64 `json:"reasoning,omitempty"`
	// ImageOutput is the image output token count when the provider reports
	// it. A subset of Output (pi v1.7.0 types.ts Usage.imageOutput).
	ImageOutput *int64 `json:"imageOutput,omitempty"`

	// splitOrder records where the producer wrote the optional splits.
	// A stream that assigns them onto a finished literal leaves them after
	// cost (the zero value); one that builds the whole record as a single
	// literal puts `reasoning` before `totalTokens` (D641, D642).
	splitOrder usageSplitOrder
}

// usageSplitOrder is where a producer's literal wrote the optional splits.
type usageSplitOrder uint8

const (
	// usageSplitsAfterCost is the assignment shape: the base literal, then
	// `cost`, then the splits appended in assignment order. Anthropic, Bedrock
	// and Mistral reach it this way.
	usageSplitsAfterCost usageSplitOrder = iota
	// usageSplitsBeforeTotal is the one-literal shape with `reasoning` between
	// `cacheWrite` and `totalTokens`: Google, OpenAI Completions, OpenAI
	// Responses and the OpenRouter image API.
	usageSplitsBeforeTotal
)

// UsageWithSplitsBeforeTotal marks a usage whose producer writes `reasoning`
// before `totalTokens`, as those single-literal producers do.
func UsageWithSplitsBeforeTotal(u Usage) Usage {
	u.splitOrder = usageSplitsBeforeTotal
	return u
}

// UsageCost is the dollar cost breakdown of a Usage.
type UsageCost struct {
	Input      float64 `json:"input"`
	Output     float64 `json:"output"`
	CacheRead  float64 `json:"cacheRead"`
	CacheWrite float64 `json:"cacheWrite"`
	Total      float64 `json:"total"`
	// TotalFromProvider is true when Total is the billed cost a provider
	// reported rather than a catalog estimate. Nil serializes as absent, which
	// means false (pi v1.5.0).
	TotalFromProvider *bool `json:"totalFromProvider,omitempty"`
}

// StopReason explains why an assistant message ended.
type StopReason = string

const (
	StopPending  StopReason = "pending"
	StopStop     StopReason = "stop"
	StopLength   StopReason = "length"
	StopToolUse  StopReason = "toolUse"
	StopError    StopReason = "error"
	StopAborted  StopReason = "aborted"
	StopDeferred StopReason = "deferred"
)

// DeferredHandle identifies an in-flight deferred response.
type DeferredHandle struct {
	Provider string `json:"provider"`
	ModelID  string `json:"modelId"`
	API      string `json:"api"`
	// ID is the provider token, such as a response id or batch id plus row id.
	ID          string `json:"id"`
	ExpiresAt   *int64 `json:"expiresAt,omitempty"`
	PollAfterMs *int64 `json:"pollAfterMs,omitempty"`
	// Data is provider conversion data required to reconstruct the final
	// assistant message.
	Data json.RawMessage `json:"data,omitempty"`
}

// MarshalJSON emits the members in the order the reference's producer assigns
// them: the base six, then the splits appended by an assignment (D641), or
// `reasoning` inserted before `totalTokens` for the providers whose literal
// writes it there (D642).
func (u Usage) MarshalJSON() ([]byte, error) {
	buf := make([]byte, 0, 200)
	buf = append(buf, `{"input":`...)
	buf = strconv.AppendInt(buf, u.Input, 10)
	buf = append(buf, `,"output":`...)
	buf = strconv.AppendInt(buf, u.Output, 10)
	buf = append(buf, `,"cacheRead":`...)
	buf = strconv.AppendInt(buf, u.CacheRead, 10)
	buf = append(buf, `,"cacheWrite":`...)
	buf = strconv.AppendInt(buf, u.CacheWrite, 10)
	early := u.splitOrder == usageSplitsBeforeTotal
	if early && u.Reasoning != nil {
		buf = append(buf, `,"reasoning":`...)
		buf = strconv.AppendInt(buf, *u.Reasoning, 10)
	}
	if early && u.ImageOutput != nil {
		buf = append(buf, `,"imageOutput":`...)
		buf = strconv.AppendInt(buf, *u.ImageOutput, 10)
	}
	buf = append(buf, `,"totalTokens":`...)
	buf = strconv.AppendInt(buf, u.TotalTokens, 10)
	buf = append(buf, `,"cost":{"input":`...)
	buf = appendJSNumberString(buf, u.Cost.Input)
	buf = append(buf, `,"output":`...)
	buf = appendJSNumberString(buf, u.Cost.Output)
	buf = append(buf, `,"cacheRead":`...)
	buf = appendJSNumberString(buf, u.Cost.CacheRead)
	buf = append(buf, `,"cacheWrite":`...)
	buf = appendJSNumberString(buf, u.Cost.CacheWrite)
	buf = append(buf, `,"total":`...)
	buf = appendJSNumberString(buf, u.Cost.Total)
	if u.Cost.TotalFromProvider != nil {
		buf = append(buf, `,"totalFromProvider":`...)
		buf = strconv.AppendBool(buf, *u.Cost.TotalFromProvider)
	}
	buf = append(buf, '}')
	if u.CacheWrite1h != nil {
		buf = append(buf, `,"cacheWrite1h":`...)
		buf = strconv.AppendInt(buf, *u.CacheWrite1h, 10)
	}
	if u.Reasoning != nil && !early {
		buf = append(buf, `,"reasoning":`...)
		buf = strconv.AppendInt(buf, *u.Reasoning, 10)
	}
	if u.ImageOutput != nil && !early {
		buf = append(buf, `,"imageOutput":`...)
		buf = strconv.AppendInt(buf, *u.ImageOutput, 10)
	}
	return append(buf, '}'), nil
}

// appendJSNumberString writes a number the way JSON.stringify writes a double:
// non-finite values become null and finite ones use String(number). The common
// range appends straight into buf; only the exponential form needs
// JSNumberToString, whose string building would otherwise allocate on every
// usage serialized.
func appendJSNumberString(buf []byte, f float64) []byte {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		// JSON.stringify writes non-finite numbers as null.
		return append(buf, "null"...)
	}
	if f != 0 {
		abs := math.Abs(f)
		if abs >= 1e-6 && abs < 1e21 {
			return strconv.AppendFloat(buf, f, 'f', -1, 64)
		}
	}
	return append(buf, JSNumberToString(f)...)
}
