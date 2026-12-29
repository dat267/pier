package ai

import (
	"bytes"
	"cmp"
	ctxpkg "context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of api/openai-codex-responses.ts (the SSE transport). The WebSocket
// transport upstream prefers is not ported: `transport: "websocket"` is
// rejected explicitly, while the default "auto" uses the SSE path (upstream
// falls back to SSE on transport failures too).
//
// The WebSocket transport is omitted; only "auto" and "sse" are supported.

// Codex defaults.
const (
	defaultCodexBaseURL    = "https://chatgpt.com/backend-api"
	codexDefaultMaxRetries = 0
	codexBaseDelayMS       = 1000
	codexMaxRetryDelayMS   = 60_000
)

// codexToolCallProviders accepts the `call_id|item_id` tool-call id form.
var codexToolCallProviders = map[string]bool{
	"openai": true, "openai-codex": true, "opencode": true,
}

// codexResponseStatuses are the statuses the Codex backend reports.
var codexResponseStatuses = map[string]bool{
	"completed": true, "incomplete": true, "failed": true,
	"cancelled": true, "queued": true, "in_progress": true,
}

// OpenAICodexResponsesOptions are the Codex Responses options.
type OpenAICodexResponsesOptions struct {
	StreamOptions
	ReasoningEffort  ThinkingLevel // "none" | "minimal" | ... | "max"
	ReasoningSummary string        // "auto" | "concise" | "detailed" | "off" | "on" | ""
	ServiceTier      string
	TextVerbosity    string // "low" | "medium" | "high"
	ToolChoice       string // "auto" | "none" | "required"
	// Transport is "auto" (default) or "sse". "websocket" is unsupported.
	Transport string
}

// ExtractCodexAccountID reads the ChatGPT account id from an access token
// (upstream extractAccountId).
func ExtractCodexAccountID(token string) (string, error) {
	payload := decodeJWT(token)
	if payload == nil {
		return "", errCodexAccountID
	}
	auth, ok := payload[OpenAICodexJWTPath].(map[string]any)
	if !ok {
		return "", errCodexAccountID
	}
	accountID, _ := auth["chatgpt_account_id"].(string)
	if accountID == "" {
		return "", errCodexAccountID
	}
	return accountID, nil
}

// codexTerminalRateLimitPattern matches usage-limit errors that must not retry.
// D823: JavaScript's /i folds ASCII only, so the literals spell their case
// pairs out (D742's rule). Go's (?i) also folds U+017F onto "s", which made
// "in\u017Fufficient_quota" a terminal quota error and suppressed the retry.
var codexTerminalRateLimitPattern = regexp.MustCompile(
	`[gG][oO][uU][sS][aA][gG][eE][lL][iI][mM][iI][tT][eE][rR][rR][oO][rR]|[fF][rR][eE][eE][uU][sS][aA][gG][eE][lL][iI][mM][iI][tT][eE][rR][rR][oO][rR]|[mM][oO][nN][tT][hH][lL][yY] [uU][sS][aA][gG][eE] [lL][iI][mM][iI][tT] [rR][eE][aA][cC][hH][eE][dD]|[aA][vV][aA][iI][lL][aA][bB][lL][eE] [bB][aA][lL][aA][nN][cC][eE]|[iI][nN][sS][uU][fF][fF][iI][cC][iI][eE][nN][tT]_[qQ][uU][oO][tT][aA]|[oO][uU][tT] [oO][fF] [bB][uU][dD][gG][eE][tT]|[qQ][uU][oO][tT][aA] [eE][xX][cC][eE][eE][dD][eE][dD]|[bB][iI][lL][lL][iI][nN][gG]`)

// codexRetryableTextPattern matches transient failures worth retrying. Same
// ASCII-only folding as the terminal pattern (D823); `.?` is a literal dot
// optional, so the class needs no expansion.
var codexRetryableTextPattern = regexp.MustCompile(
	`[rR][aA][tT][eE].?[lL][iI][mM][iI][tT]|[oO][vV][eE][rR][lL][oO][aA][dD][eE][dD]|[sS][eE][rR][vV][iI][cC][eE].?[uU][nN][aA][vV][aA][iI][lL][aA][bB][lL][eE]|[uU][pP][sS][tT][rR][eE][aA][mM].?[cC][oO][nN][nN][eE][cC][tT]|[cC][oO][nN][nN][eE][cC][tT][iI][oO][nN].?[rR][eE][fF][uU][sS][eE][dD]`)

// IsCodexTerminalRateLimitError reports whether a 429 is a terminal quota error.
func IsCodexTerminalRateLimitError(errorText string) bool {
	return codexTerminalRateLimitPattern.MatchString(errorText)
}

// IsCodexRetryableError reports whether a failure is retryable
// (upstream isRetryableError).
func IsCodexRetryableError(status int, errorText string) bool {
	if status == http.StatusTooManyRequests && IsCodexTerminalRateLimitError(errorText) {
		return false
	}
	switch status {
	case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return codexRetryableTextPattern.MatchString(errorText)
}

// retryHeaderDelay converts milliseconds to a duration, saturating instead of
// wrapping so an absurd server delay still trips the cap in
// ValidateCodexRetryDelay (upstream keeps it finite and validates it).
func retryHeaderDelay(milliseconds float64) time.Duration {
	const maxMilliseconds = float64(math.MaxInt64) / float64(time.Millisecond)
	if milliseconds >= maxMilliseconds {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(milliseconds) * time.Millisecond
}

// GetCodexRetryAfterDelayMS reads retry-after-ms/retry-after headers.
func GetCodexRetryAfterDelayMS(headers http.Header) (time.Duration, bool) {
	// Presence, not emptiness: the reference tests headers.get(...) !== null, so an
	// empty retry-after-ms is a header it read and Number("") is a real delay of
	// zero. A Go header map cannot tell the two apart, so ask for the key.
	if millis, present := headerValue(headers, "retry-after-ms"); present {
		if value, ok := jsnum.Number(millis); ok {
			return retryHeaderDelay(max(value, 0)), true
		}
	}
	retryAfter, present := headerValue(headers, "retry-after")
	if !present || retryAfter == "" {
		// Unlike retry-after-ms, the reference tests `!retryAfter`, so an empty
		// retry-after is absent instead of Number("") == 0.
		return 0, false
	}
	if seconds, ok := jsnum.Number(retryAfter); ok {
		return retryHeaderDelay(max(seconds*1000, 0)), true
	}
	if when, err := parseHTTPDateLikeDateParse(retryAfter); err == nil {
		delay := max(time.Until(when), 0)
		return delay, true
	}
	return 0, false
}

// ValidateCodexRetryDelay bounds a server-requested retry delay.
func ValidateCodexRetryDelay(delay time.Duration, options *OpenAICodexResponsesOptions) (time.Duration, error) {
	maxDelay := int64(codexMaxRetryDelayMS)
	if options != nil && options.MaxRetryDelayMs != nil {
		maxDelay = int64(*options.MaxRetryDelayMs)
	}
	if maxDelay > 0 && delay.Milliseconds() > maxDelay {
		return 0, fmt.Errorf("Server requested %ds retry delay (max: %ds)",
			int((delay.Milliseconds()+999)/1000), int((maxDelay+999)/1000))
	}
	return delay, nil
}

// ResolveCodexURL builds the Codex responses endpoint (upstream
// resolveCodexUrl).
func ResolveCodexURL(baseURL string) string {
	raw := baseURL
	if JSTrim(raw) == "" {
		raw = defaultCodexBaseURL
	}
	normalized := strings.TrimRight(raw, "/")
	switch {
	case strings.HasSuffix(normalized, "/codex/responses"):
		return normalized
	case strings.HasSuffix(normalized, "/codex"):
		return normalized + "/responses"
	default:
		return normalized + "/codex/responses"
	}
}

// ResolveCodexWebSocketURL converts the responses URL to a websocket URL
// (upstream resolveCodexWebSocketUrl).
func ResolveCodexWebSocketURL(baseURL string) string {
	parsed, err := url.Parse(ResolveCodexURL(baseURL))
	if err != nil {
		return ResolveCodexURL(baseURL)
	}
	switch parsed.Scheme {
	case "https":
		parsed.Scheme = "wss"
	case "http":
		parsed.Scheme = "ws"
	}
	return parsed.String()
}

// buildCodexBaseHeaders applies the shared Codex auth headers (upstream
// buildBaseCodexHeaders).
func buildCodexBaseHeaders(defaultHeaders, initHeaders map[string]string, additionalHeaders ProviderHeaders, accountID, token string) http.Header {
	// Keep each layer separate until http.Header canonicalizes its names:
	// a lowercase model override must beat an uppercase identity default.
	headers := http.Header{}
	headers.Set("originator", "pi")
	for name, value := range defaultHeaders {
		headers.Set(name, value)
	}
	for name, value := range initHeaders {
		headers.Set(name, value)
	}
	applyProviderHeaders(headers, additionalHeaders)
	headers.Set("Authorization", "Bearer "+token)
	headers.Set("chatgpt-account-id", accountID)
	return headers
}

// BuildCodexSSEHeaders builds the SSE request headers (upstream
// buildSSEHeaders).
func BuildCodexSSEHeaders(initHeaders map[string]string, additionalHeaders ProviderHeaders, accountID, token, sessionID string) http.Header {
	return buildCodexSSEHeaders(IdentityHeaders(nil, nil), initHeaders, additionalHeaders, accountID, token, sessionID)
}

func buildCodexSSEHeaders(defaultHeaders, initHeaders map[string]string, additionalHeaders ProviderHeaders, accountID, token, sessionID string) http.Header {
	headers := buildCodexBaseHeaders(defaultHeaders, initHeaders, additionalHeaders, accountID, token)
	headers.Set("OpenAI-Beta", "responses=experimental")
	headers.Set("accept", "text/event-stream")
	headers.Set("content-type", "application/json")
	if sessionID != "" {
		headers.Set("session-id", sessionID)
		headers.Set("x-client-request-id", sessionID)
	}
	return headers
}

// CodexErrorResponse is a parsed Codex failure body (upstream
// parseErrorResponse).
type CodexErrorResponse struct {
	Message         string
	FriendlyMessage string
}

// ParseCodexErrorResponse parses a failure body, producing the usage-limit
// friendly message when applicable.
func ParseCodexErrorResponse(status int, statusText, raw string) CodexErrorResponse {
	message := cmp.Or(cmp.Or(raw, statusText), "Request failed")
	friendly := ""
	var payload struct {
		Error *struct {
			Code     string `json:"code"`
			Type     string `json:"type"`
			Message  string `json:"message"`
			PlanType string `json:"plan_type"`
			// ResetsAt is a JSON number, not an integer: the reference types it
			// `resets_at?: number` and only ever multiplies it, so a fractional
			// value belongs in the same branch. Decoding it as int64 failed the
			// whole unmarshal and dropped the friendly usage-limit message.
			ResetsAt *float64 `json:"resets_at"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err == nil && payload.Error != nil {
		err := payload.Error
		code := err.Code
		if code == "" {
			code = err.Type
		}
		if codexUsageLimitPattern.MatchString(code) || status == http.StatusTooManyRequests {
			plan := ""
			if err.PlanType != "" {
				plan = " (" + strings.ToLower(err.PlanType) + " plan)"
			}
			when := ""
			if err.ResetsAt != nil && *err.ResetsAt != 0 {
				mins := codexResetWaitMinutes(*err.ResetsAt, time.Now().UnixMilli())
				when = fmt.Sprintf(" Try again in ~%s min.", mins)
			}
			friendly = strings.TrimSpace(fmt.Sprintf("You have hit your ChatGPT usage limit%s.%s", plan, when))
		}
		if err.Message != "" {
			message = err.Message
		} else if friendly != "" {
			message = friendly
		}
	}
	return CodexErrorResponse{Message: message, FriendlyMessage: friendly}
}

// codexResetWaitMinutes converts a reset timestamp to the user-facing minute
// estimate. The value is a JS number, so the arithmetic runs in float64 exactly
// as the reference's `Math.max(0, Math.round((resets_at * 1000 - Date.now()) /
// 60000))` does; an integer path rounded differently (truncating instead of
// rounding, so 61 seconds read as 1 minute where the reference says 1 and 121
// seconds read as 2 where it says 2).
func codexResetWaitMinutes(resetsAt float64, nowUnixMillis int64) string {
	if !(resetsAt > 0) {
		// Zero, negative and NaN all fall in the reference's falsy branch.
		return "0"
	}
	minutes := math.Max(0, math.Round((resetsAt*1000-float64(nowUnixMillis))/60000))
	return JSNumberToString(minutes)
}

// codexUsageLimitPattern matches the usage-limit error codes. D825: the
// reference's /i folds ASCII only, so the literals spell their case pairs out
// (D742's rule). Go's (?i) also folds U+017F onto "s", which made an
// unrecognized code produce the friendly usage-limit message.
var codexUsageLimitPattern = regexp.MustCompile(
	`[uU][sS][aA][gG][eE]_[lL][iI][mM][iI][tT]_[rR][eE][aA][cC][hH][eE][dD]|[uU][sS][aA][gG][eE]_[nN][oO][tT]_[iI][nN][cC][lL][uU][dD][eE][dD]|[rR][aA][tT][eE]_[lL][iI][mM][iI][tT]_[eE][xX][cC][eE][eE][dD][eE][dD]`)

// CodexServiceTierMultiplier is the cost multiplier for a service tier.
func CodexServiceTierMultiplier(model *Model, serviceTier string) float64 {
	switch serviceTier {
	case "flex":
		return 0.5
	case "priority":
		if model != nil && model.ID == "gpt-5.5" {
			return 2.5
		}
		return 2
	default:
		return 1
	}
}

// ResolveCodexServiceTier prefers an explicit flex/priority request when the
// response reports "default" (upstream resolveCodexServiceTier).
func ResolveCodexServiceTier(responseTier *string, requestTier string) string {
	if responseTier != nil && *responseTier == "default" && (requestTier == "flex" || requestTier == "priority") {
		return requestTier
	}
	if responseTier != nil {
		return *responseTier
	}
	return requestTier
}

// codexConfigurationUpdateEffort returns the effort to send in
// configuration_update items for a Codex request, or "" when the level goes in
// reasoning.effort (getConfigurationUpdateEffort, v1.6.0).
func codexConfigurationUpdateEffort(model *Model, options *OpenAICodexResponsesOptions, compat ResolvedOpenAIResponsesCompat) string {
	if !compat.SupportsMidConvoEffort || options == nil || options.ReasoningEffort == "" {
		return ""
	}
	resolved, ok := resolveCodexReasoningEffort(model, options.ReasoningEffort)
	if !ok {
		return ""
	}
	return resolved
}

// resolveCodexReasoningEffort maps a requested level through the model's
// thinkingLevelMap (upstream resolveReasoningEffort). "off" and Codex's "none"
// are the same off sentinel; a null off mapping omits the reasoning field.
func resolveCodexReasoningEffort(model *Model, reasoningEffort string) (string, bool) {
	if reasoningEffort == ThinkOff || reasoningEffort == "none" {
		mapped, ok := model.ThinkingLevelMap[ThinkOff]
		if !ok {
			return "none", true
		}
		if mapped == nil {
			return "", false
		}
		return *mapped, true
	}
	if mapped, ok := model.ThinkingLevelMap[reasoningEffort]; ok && mapped != nil {
		return *mapped, true
	}
	return reasoningEffort, true
}

// BuildCodexRequestBody renders the Codex request body (upstream
// buildRequestBody).
func BuildCodexRequestBody(model *Model, context TranscriptContext, options *OpenAICodexResponsesOptions, cacheSessionID string, grammarToolInputProperties map[string]string) (map[string]any, error) {
	if options == nil {
		options = &OpenAICodexResponsesOptions{}
	}
	compat := GetOpenAIResponsesCompat(model)
	// Codex defaults strict mode on (upstream model.compat?.supportsStrictMode ?? true).
	supportsStrictMode := true
	if model.Compat != nil && model.Compat.OpenAIResponses != nil && model.Compat.OpenAIResponses.SupportsStrictMode != nil {
		supportsStrictMode = *model.Compat.OpenAIResponses.SupportsStrictMode
	}
	supportsAdditionalTools := compat.SupportsAdditionalTools
	supportsToolSearch := compat.SupportsToolSearch
	transcriptTools := ResolveTranscriptTools(context.Messages, GetResponsesToolSupport(
		compat.SupportsMidConvoSystemMessages, supportsAdditionalTools, supportsToolSearch))
	if grammarToolInputProperties == nil {
		grammarToolInputProperties = CreateGrammarToolInputProperties(
			GetDeclaredTools(context.Messages), compat.SupportsOpenAIGrammarTools)
	}
	messages, requestEffortBaseline, err := convertResponsesMessages(model, context, &ConvertResponsesMessagesOptions{
		GrammarToolInputProperties:     grammarToolInputProperties,
		SupportsMidConvoSystemMessages: compat.SupportsMidConvoSystemMessages,
		SupportsAdditionalTools:        supportsAdditionalTools,
		SupportsToolSearch:             supportsToolSearch,
		ToolCallProviders:              codexToolCallProviders,
		ConfigurationUpdateEffort:      codexConfigurationUpdateEffort(model, options, compat),
		// The Codex backend reasons less when the request carries the requested
		// level plus a configuration_update on top of it than when the request
		// carries the earlier level outright (#12361), so the first effort is
		// pinned as the request's reasoning.effort.
		EffortBaselineInitial: true,
		ToolOptions: &ConvertResponsesToolsOptions{
			StrictNull:                 true,
			SupportsStrictMode:         supportsStrictMode,
			SupportsOpenAIGrammarTools: compat.SupportsOpenAIGrammarTools,
		},
	})
	if err != nil {
		return nil, err
	}

	verbosity := cmp.Or(options.TextVerbosity, "low")
	toolChoice := cmp.Or(options.ToolChoice, "auto")
	body := map[string]any{
		"model":               model.ID,
		"store":               false,
		"stream":              true,
		"input":               messages,
		"text":                map[string]any{"verbosity": verbosity},
		"include":             []any{"reasoning.encrypted_content"},
		"tool_choice":         toolChoice,
		"parallel_tool_calls": true,
	}
	// The Responses API rejects max_output_tokens below 16
	// (openai-codex-responses.ts, v1.6.0, #6265).
	const minOutputTokens = 16
	if options.MaxTokens != nil && *options.MaxTokens != 0 && compat.SupportsMaxOutputTokens {
		body["max_output_tokens"] = max(*options.MaxTokens, minOutputTokens)
	}
	if cacheSessionID != "" {
		body["prompt_cache_key"] = cacheSessionID
	}
	if options.Temperature != nil {
		body["temperature"] = *options.Temperature
	}
	if options.ServiceTier != "" {
		body["service_tier"] = options.ServiceTier
	}
	if len(transcriptTools.RequestTools) > 0 {
		converted, err := ConvertResponsesTools(transcriptTools.RequestTools, &ConvertResponsesToolsOptions{
			StrictNull:                 true,
			SupportsStrictMode:         supportsStrictMode,
			SupportsOpenAIGrammarTools: compat.SupportsOpenAIGrammarTools,
		})
		if err != nil {
			return nil, err
		}
		body["tools"] = converted
	}

	if options.ReasoningEffort != "" {
		// A level that travels in configuration_update items keeps the request
		// effort fixed, so the earlier input never changes and the prompt cache
		// survives a thinking-level switch (v1.6.0, fcc33744b). The pinned
		// initial level wins over the requested one (#12361).
		if requestEffortBaseline != nil {
			summary := cmp.Or(options.ReasoningSummary, "auto")
			body["reasoning"] = map[string]any{"effort": *requestEffortBaseline, "summary": summary}
			return body, nil
		}
		if codexConfigurationUpdateEffort(model, options, compat) != "" {
			summary := cmp.Or(options.ReasoningSummary, "auto")
			body["reasoning"] = map[string]any{"effort": configurationUpdateRequestEffort, "summary": summary}
			return body, nil
		}
		effort, ok := resolveCodexReasoningEffort(model, options.ReasoningEffort)
		if !ok {
			return body, nil
		}
		summary := cmp.Or(options.ReasoningSummary, "auto")
		body["reasoning"] = map[string]any{"effort": effort, "summary": summary}
	} else if model.Reasoning {
		if mapped, ok := model.ThinkingLevelMap[ThinkOff]; !ok || mapped != nil {
			effort := "none"
			if ok && mapped != nil {
				effort = *mapped
			}
			body["reasoning"] = map[string]any{"effort": effort}
		}
	}
	return body, nil
}

// codexRequestBodyOrder is the member order of upstream buildRequestBody's
// object literal followed by its later assignments.
var codexRequestBodyOrder = []string{
	"model", "store", "stream", "input", "text", "include", "prompt_cache_key",
	"max_output_tokens", "tool_choice", "parallel_tool_calls", "temperature", "service_tier", "tools", "reasoning",
}

// marshalCodexRequestBody writes the body in upstream's member order; a Go
// map would otherwise sort the keys.
func marshalCodexRequestBody(body map[string]any) ([]byte, error) {
	var fields orderedJSONFields
	for _, key := range codexRequestBodyOrder {
		if value, ok := body[key]; ok {
			if err := fields.setAny(key, value); err != nil {
				return nil, err
			}
		}
	}
	if len(fields.keys) != len(body) {
		return nil, errors.New("codex request body has an unordered member")
	}
	return fields.marshal()
}

// mapCodexSSEEvents translates the Codex event stream into Responses events
// (upstream mapCodexEvents). Events are patched as raw JSON so fields the typed
// subset does not model survive for the shared processor. Like the reference,
// an error event, a failed response and a terminal event stop reading the
// stream.
func mapCodexSSEEvents(
	body io.Reader, output *AssistantMessage, model *Model,
	onProviderStreamEvent func(json.RawMessage, *Model),
) ([]byte, error) {
	var buffer bytes.Buffer
	writeEvent := func(value map[string]any) {
		encoded, err := MarshalJSON(value)
		if err != nil {
			return
		}
		buffer.WriteString("data: ")
		buffer.Write(encoded)
		buffer.WriteString("\n\n")
	}
	err := iterateResponsesEventsImpl(ctxpkg.Background(), body, func(event *responsesStreamEvent) bool {
		if onProviderStreamEvent != nil {
			onProviderStreamEvent(event.Raw, model)
		}
		if event.Type == "" {
			return true
		}
		switch event.Type {
		case "error":
			// Upstream throws a CodexApiError carrying this text alone; it has
			// no status or body, so the surfaced message is unprefixed. The
			// shared processor's `error` event keeps that text verbatim, while
			// a synthesized `response.failed` would gain a `<code>: ` prefix.
			value := decodeSchemaValue(event.Raw)
			code, message := extractCodexEventErrorValue(value)
			text := cmp.Or(message, code)
			if text == "" {
				text = string(encodeSchemaValue(value))
			}
			writeEvent(map[string]any{
				"type":  "error",
				"error": map[string]any{"message": "Codex error: " + text},
			})
			return false
		case "response.failed":
			value := decodeSchemaValue(event.Raw)
			message := "Codex response failed"
			if value.Object != nil {
				if response, ok := value.Object.get("response"); ok && response.Object != nil {
					if errorValue, ok := response.Object.get("error"); ok && errorValue.Object != nil {
						if field, ok := errorValue.Object.get("message"); ok && schemaValueTruthy(field) {
							message = schemaValueJSString(field)
						}
					}
				}
			}
			// Same rule as above: upstream surfaces the provider message alone.
			writeEvent(map[string]any{
				"type":  "error",
				"error": map[string]any{"message": message},
			})
			return false
		case "response.done", "response.completed", "response.incomplete":
			decoded := map[string]any{}
			if len(event.Raw) > 0 {
				_ = json.Unmarshal(event.Raw, &decoded)
			}
			response, _ := decoded["response"].(map[string]any)
			if response == nil {
				response = map[string]any{}
			}
			if endTurn, ok := response["end_turn"].(bool); ok {
				value := endTurn
				output.EndTurn = &value
			}
			// The status is normalized to the Codex vocabulary: a status that
			// is absent, not a string or outside the set becomes undefined and
			// is omitted. Every terminal variant becomes response.completed.
			if status, ok := response["status"].(string); !ok || !codexResponseStatuses[status] {
				delete(response, "status")
			}
			decoded["type"] = "response.completed"
			decoded["response"] = response
			writeEvent(decoded)
			return false
		default:
			if len(event.Raw) > 0 {
				buffer.WriteString("data: ")
				buffer.Write(event.Raw)
				buffer.WriteString("\n\n")
			}
			return true
		}
	}, false, true)
	if err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// extractCodexEventErrorValue applies upstream's typeof checks: a string
// top-level member wins even when empty; otherwise a string nested member is
// used. A differently typed member is ignored rather than failing the event.
func extractCodexEventErrorValue(value *schemaValue) (string, string) {
	if value == nil || value.Object == nil {
		return "", ""
	}
	var nested *schemaObject
	if errorValue, ok := value.Object.get("error"); ok && errorValue.Object != nil {
		nested = errorValue.Object
	}
	code, hasCode := "", false
	if field, ok := value.Object.get("code"); ok && field.IsString {
		code, hasCode = field.String, true
	}
	if !hasCode && nested != nil {
		if field, ok := nested.get("code"); ok && field.IsString {
			code = field.String
		}
	}
	message, hasMessage := "", false
	if field, ok := value.Object.get("message"); ok && field.IsString {
		message, hasMessage = field.String, true
	}
	if !hasMessage && nested != nil {
		if field, ok := nested.get("message"); ok && field.IsString {
			message = field.String
		}
	}
	return code, message
}

// StreamOpenAICodexResponses streams a Codex request (upstream stream).
func StreamOpenAICodexResponses(model *Model, context TranscriptContext, options *OpenAICodexResponsesOptions) *AssistantMessageEventStream {
	stream := NewAssistantMessageEventStream()
	compat := GetOpenAIResponsesCompat(model)
	normalizedContext := ResolveTranscript(context, compat.SupportsMidConvoSystemMessages)

	go func() {
		ctx := bgCtx()
		if options != nil && options.Ctx != nil {
			ctx = options.Ctx
		}
		if options == nil {
			options = &OpenAICodexResponsesOptions{}
		}
		output := &AssistantMessage{
			API: APIOpenAICodexResponses, Provider: model.Provider, Model: model.ID,
			Usage: Usage{Cost: UsageCost{}}, StopReason: StopPending,
			Timestamp: time.Now().UnixMilli(),
		}
		// The level that travels in configuration_update items is recorded on the
		// message, so the next request can replay the change instead of rewriting
		// reasoning.effort (v1.6.0, fcc33744b).
		if effort := codexConfigurationUpdateEffort(model, options, compat); effort != "" {
			output.ProviderThinkingLevel = &effort
		}
		fail := func(err error) {
			for index, block := range output.Content {
				if call, ok := block.(ToolCall); ok {
					call.Arguments = parseStreamingArgs(call.Arguments)
					output.Content[index] = call
				}
			}
			output.StopReason = abortableStopReason(ctx)
			message := FormatProviderError(NormalizeProviderError(err), "")
			endStreamWithMessage(stream, output, message)
		}
		if options.TimeoutMs != nil && *options.TimeoutMs < 0 {
			fail(fmt.Errorf("Invalid timeoutMs: %d", *options.TimeoutMs))
			return
		}
		defer func() {
			if r := recover(); r != nil {
				if err, ok := r.(error); ok {
					fail(err)
				} else {
					fail(JSRecoveredError(r))
				}
			}
		}()

		if options.Transport == TransportWebsocket || options.Transport == TransportWebsocketCached {
			fail(errors.New("The openai-codex WebSocket transport is not supported by the Go port; use transport \"sse\""))
			return
		}
		if options.APIKey == "" {
			fail(errors.New(noAPIKeyMessage(model.Provider)))
			return
		}
		accountID, err := ExtractCodexAccountID(options.APIKey)
		if err != nil {
			fail(err)
			return
		}
		grammarToolInputProperties := CreateGrammarToolInputProperties(
			GetDeclaredTools(normalizedContext.Messages), compat.SupportsOpenAIGrammarTools)
		cacheSessionID := ""
		if options.CacheRetention != CacheRetentionNone {
			cacheSessionID = ClampOpenAIPromptCacheKey(options.SessionID)
		}
		body, err := BuildCodexRequestBody(model, normalizedContext, options, cacheSessionID, grammarToolInputProperties)
		if err != nil {
			fail(err)
			return
		}
		bodyJSON, err := marshalCodexRequestBody(body)
		if err != nil {
			fail(err)
			return
		}
		if options.OnPayload != nil {
			if next := options.OnPayload(bodyJSON, model); next != nil {
				if bodyJSON, err = MarshalJSON(next); err != nil {
					fail(err)
					return
				}
			}
		}
		headers := buildCodexSSEHeaders(IdentityHeaders(model, options.Identity), model.Headers, options.Headers, accountID, options.APIKey, cacheSessionID)

		maxRetries := codexDefaultMaxRetries
		if options.MaxRetries != nil {
			maxRetries = *options.MaxRetries
		}

		var response *http.Response
		var lastErr error
		for attempt := 0; attempt <= maxRetries; attempt++ {
			if ctxErr(ctx) != nil {
				fail(errRequestAborted)
				return
			}
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, ResolveCodexURL(model.BaseURL), bytes.NewReader(bodyJSON))
			if err != nil {
				fail(err)
				return
			}
			request.Header = headers.Clone()
			// Upstream arms the headers timeout around the fetch alone and leaves
			// the body alone; the shared guard bounds the headers wait and keeps
			// the body alive only while it produces data (D254).
			response, err = DoProviderRequestWithAbortSignalTimeoutAndIdle(request, options.TimeoutMs, options.HTTPIdleTimeoutMs)
			if err != nil {
				var idle *idleTimeoutError
				if errors.As(err, &idle) && !idle.afterHeaders && ctxErr(ctx) == nil {
					fail(fmt.Errorf("Codex SSE response headers timed out after %dms", idle.timeout.Milliseconds()))
					return
				}
				if ctxErr(ctx) != nil {
					fail(errRequestAborted)
					return
				}
				lastErr = err
				if attempt < maxRetries {
					if err := AbortableSleep(ctx, time.Duration(codexBaseDelayMS*(1<<attempt))*time.Millisecond, RequestAbortedMessage); err != nil {
						fail(err)
						return
					}
					continue
				}
				fail(lastErr)
				return
			}
			reportResponse(options.OnResponse, response, model)
			if response.StatusCode >= 200 && response.StatusCode < 300 {
				break
			}
			raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
			_ = response.Body.Close()
			errorText := string(raw)
			if attempt < maxRetries && IsCodexRetryableError(response.StatusCode, errorText) {
				delay := time.Duration(codexBaseDelayMS*(1<<attempt)) * time.Millisecond
				if retryAfter, ok := GetCodexRetryAfterDelayMS(response.Header); ok {
					bounded, berr := ValidateCodexRetryDelay(retryAfter, options)
					if berr != nil {
						fail(berr)
						return
					}
					delay = bounded
				}
				if err := AbortableSleep(ctx, delay, RequestAbortedMessage); err != nil {
					fail(err)
					return
				}
				continue
			}
			info := ParseCodexErrorResponse(response.StatusCode, http.StatusText(response.StatusCode), errorText)
			if info.FriendlyMessage != "" {
				fail(errors.New(info.FriendlyMessage))
				return
			}
			fail(errors.New(info.Message))
			return
		}
		if response == nil || response.StatusCode < 200 || response.StatusCode >= 300 {
			if lastErr != nil {
				fail(lastErr)
				return
			}
			fail(errors.New("Failed after retries"))
			return
		}
		defer func() { _ = response.Body.Close() }()

		stream.Push(AssistantMessageEvent{Type: EventStart, Partial: output})
		normalized, err := mapCodexSSEEvents(response.Body, output, model, options.OnProviderStreamEvent)
		if err != nil {
			fail(err)
			return
		}
		processingStreamOptions := options.StreamOptions
		processingStreamOptions.OnProviderStreamEvent = nil
		processingOptions := &OpenAIResponsesOptions{
			StreamOptions:      processingStreamOptions,
			ServiceTier:        options.ServiceTier,
			ResolveServiceTier: ResolveCodexServiceTier,
		}
		if err := ProcessResponsesStream(ctx, bytes.NewReader(normalized), output, stream, model, processingOptions, grammarToolInputProperties); err != nil {
			fail(err)
			return
		}
		if ctxErr(ctx) != nil {
			fail(errRequestAborted)
			return
		}
		if output.StopReason == StopPending {
			fail(errors.New("Codex stream ended without a stop reason"))
			return
		}
		if output.StopReason == StopError || output.StopReason == StopAborted {
			message := "An unknown error occurred"
			if output.ErrorMessage != nil {
				message = *output.ErrorMessage
			}
			fail(errors.New(message))
			return
		}
		stream.Push(AssistantMessageEvent{Type: EventDone, Reason: output.StopReason, Message: output})
		stream.End(&output)
	}()
	return stream
}

// StreamOpenAICodexResponsesSimple maps simple options onto Codex options
// (upstream streamSimple).
func StreamOpenAICodexResponsesSimple(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
	stream, options, ok := startSimpleStream(model, options)
	if !ok {
		return stream
	}
	go func() {
		codexOptions := &OpenAICodexResponsesOptions{StreamOptions: options.StreamOptions}
		if options.ToolChoice != nil {
			codexOptions.ToolChoice = *options.ToolChoice
		}
		clampedReasoning := ThinkingLevel(ThinkOff)
		if options.Reasoning != "" {
			clampedReasoning = ClampThinkingLevel(model, options.Reasoning)
		}
		switch {
		case clampedReasoning != ThinkOff:
			codexOptions.ReasoningEffort = clampedReasoning
		case model.Reasoning:
			// Off is sent as effort none, so configuration_update items keep the cache.
			codexOptions.ReasoningEffort = "none"
		}
		forwardStream(stream, StreamOpenAICodexResponses(model, context, codexOptions))
	}()
	return stream
}

// CodexStreams adapts the Codex Responses implementation.
type CodexStreams struct{}

func (CodexStreams) Stream(model *Model, context TranscriptContext, options *StreamOptions) *AssistantMessageEventStream {
	return StreamOpenAICodexResponses(model, context, &OpenAICodexResponsesOptions{StreamOptions: derefStreamOptionsValue(options)})
}

func (CodexStreams) StreamSimple(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
	return StreamOpenAICodexResponsesSimple(model, context, options)
}

// OpenAICodexProvider builds the built-in Codex provider (upstream
// openaiCodexProvider).
func OpenAICodexProvider() *Provider {
	return CreateProvider(CreateProviderOptions{
		ID:      "openai-codex",
		Name:    "OpenAI Codex",
		BaseURL: defaultCodexBaseURL,
		Auth:    ProviderAuth{OAuth: OpenAICodexOAuth()},
		Models:  GetBuiltinModels("openai-codex"),
		Single:  CodexStreams{},
	})
}

// headerValue reports a header's value and whether the key is present at all:
// http.Header.Get returns "" for both an absent header and an empty one, and the
// reference distinguishes them.
func headerValue(headers http.Header, key string) (string, bool) {
	values, ok := headers[http.CanonicalHeaderKey(key)]
	if !ok || len(values) == 0 {
		return "", false
	}
	return values[0], true
}
