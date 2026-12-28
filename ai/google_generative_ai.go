package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of api/google-generative-ai.ts: the Gemini API stream adapter.

// GoogleOptions extends StreamOptions for google-generative-ai.
type GoogleOptions struct {
	StreamOptions
	// ToolChoice: "auto" | "none" | "any".
	ToolChoice string
	// Thinking configures extended thinking.
	Thinking *GoogleThinkingOption
}

// GoogleThinkingOption is the thinking request input.
type GoogleThinkingOption struct {
	Enabled bool
	// BudgetTokens: -1 for dynamic, 0 to disable (token-based models only).
	BudgetTokens *int
	// Level selects the discrete Gemini 3 control.
	Level GoogleApiThinkingLevel
}

// GoogleGenerateContentParams is the streaming request body.
type GoogleGenerateContentParams struct {
	Contents          []GoogleContent          `json:"contents"`
	SystemInstruction *GoogleSystemInstruction `json:"systemInstruction,omitempty"`
	Tools             []GoogleToolGroup        `json:"tools,omitempty"`
	ToolConfig        *GoogleToolConfig        `json:"toolConfig,omitempty"`
	GenerationConfig  *GoogleGenerationConfig  `json:"generationConfig,omitempty"`
}

// GoogleToolConfig is the tool configuration.
type GoogleToolConfig struct {
	FunctionCallingConfig *GoogleFunctionCallingConfig `json:"functionCallingConfig,omitempty"`
}

// GoogleFunctionCallingConfig selects the calling mode.
type GoogleFunctionCallingConfig struct {
	Mode string `json:"mode"`
}

// GoogleSystemInstruction carries the system prompt.
type GoogleSystemInstruction struct {
	Parts []GooglePart `json:"parts"`
	Role  string       `json:"role"`
}

// GoogleGenerationConfig is the generation configuration.
type GoogleGenerationConfig struct {
	Temperature     *float64              `json:"temperature,omitempty"`
	MaxOutputTokens *int64                `json:"maxOutputTokens,omitempty"`
	ThinkingConfig  *GoogleThinkingConfig `json:"thinkingConfig,omitempty"`
}

// BuildGoogleParams builds the streaming request body
// (port of buildParams).
func BuildGoogleParams(model *Model, context TranscriptContext, options *GoogleOptions) (*GoogleGenerateContentParams, error) {
	if options == nil {
		options = &GoogleOptions{}
	}
	contents, err := ConvertGoogleMessages(model, context)
	if err != nil {
		return nil, err
	}
	initialSystemMessage := GetInitialSystemMessage(context.Messages)
	currentTools := GetCurrentTools(context.Messages)

	if options.Ctx != nil && ctxErr(options.Ctx) != nil {
		return nil, errors.New("Request aborted")
	}

	supportsStrictMode := SupportsGoogleStrictToolSampling(model)
	functionCallingMode := ""
	if len(currentTools) > 0 {
		functionCallingMode = ResolveGoogleFunctionCallingMode(currentTools, options.ToolChoice, supportsStrictMode)
	}
	systemInstruction := ""
	if initialSystemMessage != nil {
		systemInstruction = GetSystemMessageText(initialSystemMessage)
	}

	params := &GoogleGenerateContentParams{Contents: contents}
	if systemInstruction != "" {
		params.SystemInstruction = &GoogleSystemInstruction{
			Parts: []GooglePart{{Text: systemInstruction}},
			Role:  "user",
		}
	}
	if len(currentTools) > 0 {
		tools, err := ConvertGoogleTools(currentTools, false, supportsStrictMode)
		if err != nil {
			return nil, err
		}
		params.Tools = tools
	}
	if functionCallingMode != "" {
		params.ToolConfig = &GoogleToolConfig{
			FunctionCallingConfig: &GoogleFunctionCallingConfig{Mode: functionCallingMode},
		}
	}

	generationConfig := &GoogleGenerationConfig{}
	if options.Temperature != nil {
		generationConfig.Temperature = options.Temperature
	}
	if options.MaxTokens != nil {
		tokens := int64(*options.MaxTokens)
		generationConfig.MaxOutputTokens = &tokens
	}

	if options.Thinking != nil && options.Thinking.Enabled && model.Reasoning {
		includeThoughts := true
		thinkingConfig := &GoogleThinkingConfig{IncludeThoughts: &includeThoughts}
		if options.Thinking.Level != "" {
			thinkingConfig.ThinkingLevel = options.Thinking.Level
		} else if options.Thinking.BudgetTokens != nil {
			thinkingConfig.ThinkingBudget = options.Thinking.BudgetTokens
		}
		generationConfig.ThinkingConfig = thinkingConfig
	} else if model.Reasoning && options.Thinking != nil && !options.Thinking.Enabled {
		disabled, err := GetDisabledGoogleThinkingConfig(model)
		if err != nil {
			return nil, err
		}
		generationConfig.ThinkingConfig = disabled
	}
	params.GenerationConfig = generationConfig
	return params, nil
}

// GetGoogleBudget resolves the token budget for a level
// (port of getGoogleBudget).
func GetGoogleBudget(model *Model, level ResolvedGoogleThinkingLevel, customBudgets *ThinkingBudgets) int {
	// Budgets stop at high, so xhigh uses the high budget (pi v1.7.0
	// google-shared.ts getGoogleBudget).
	if level == ThinkXHigh {
		level = ThinkHigh
	}
	budgetFor := func(level ThinkingLevel) (int, bool) {
		if customBudgets == nil {
			return 0, false
		}
		switch level {
		case ThinkMinimal:
			if customBudgets.Minimal != nil {
				return *customBudgets.Minimal, true
			}
		case ThinkLow:
			if customBudgets.Low != nil {
				return *customBudgets.Low, true
			}
		case ThinkMedium:
			if customBudgets.Medium != nil {
				return *customBudgets.Medium, true
			}
		case ThinkHigh:
			if customBudgets.High != nil {
				return *customBudgets.High, true
			}
		}
		return 0, false
	}
	if value, ok := budgetFor(level); ok {
		return value
	}
	budgetTable := func(minimal, low, medium, high int) int {
		switch level {
		case ThinkMinimal:
			return minimal
		case ThinkLow:
			return low
		case ThinkMedium:
			return medium
		case ThinkHigh:
			return high
		default:
			return -1
		}
	}
	switch {
	case strings.Contains(model.ID, "2.5-pro"):
		return budgetTable(128, 2048, 8192, 32768)
	case strings.Contains(model.ID, "2.5-flash-lite"):
		return budgetTable(512, 2048, 8192, 24576)
	case strings.Contains(model.ID, "2.5-flash"):
		return budgetTable(128, 2048, 8192, 24576)
	default:
		return -1
	}
}

// googleToolCallCounter generates unique tool-call ids when the provider
// omits or duplicates them.
var googleToolCallCounter atomic.Int64

// googleChunk is one streamed GenerateContentResponse.
type googleChunk struct {
	ResponseID *string         `json:"responseId"`
	Raw        json.RawMessage `json:"-"`
	Candidates []struct {
		Content *struct {
			Roles string       `json:"role"`
			Parts []GooglePart `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	PromptFeedback *struct {
		BlockReason        string `json:"blockReason"`
		BlockReasonMessage string `json:"blockReasonMessage"`
		SafetyRatings      []struct {
			Category    string `json:"category"`
			Probability string `json:"probability"`
		} `json:"safetyRatings"`
	} `json:"promptFeedback"`
	UsageMetadata *struct {
		PromptTokenCount        *int64 `json:"promptTokenCount"`
		CandidatesTokenCount    *int64 `json:"candidatesTokenCount"`
		ThoughtsTokenCount      *int64 `json:"thoughtsTokenCount"`
		CachedContentTokenCount *int64 `json:"cachedContentTokenCount"`
		TotalTokenCount         *int64 `json:"totalTokenCount"`
	} `json:"usageMetadata"`
}

// StreamGoogleGenerativeAI implements the google-generative-ai stream
// function.
func StreamGoogleGenerativeAI(model *Model, context TranscriptContext, options *GoogleOptions) *AssistantMessageEventStream {
	return streamGoogle(model, context, options, nil)
}

// googleStreamConfig parameterizes the shared Google streaming loop for the
// Gemini and Vertex API dialects.
type googleStreamConfig struct {
	// api is stamped on the assistant message.
	api Api
	// preflight validates the request configuration before building params.
	preflight func(model *Model, options *GoogleOptions) error
	// request issues the streaming call.
	request func(ctx context.Context, model *Model, body []byte, options *GoogleOptions) (*http.Response, error)
	// noFinishReasonMessage is reported when the stream ends without a finish
	// reason.
	noFinishReasonMessage string
	// providerName prefixes a prompt-block error ("Google", "Google Vertex").
	providerName string
}

// googlePromptBlockError formats prompt-block metadata returned instead of
// response candidates (google-shared.ts formatGooglePromptBlockError, pi v1.7.0).
func googlePromptBlockError(providerName, reason, message string, ratings []string) string {
	if reason == "" {
		reason = "unknown reason"
	}
	details := []string{providerName + " prompt blocked: " + reason}
	if message != "" {
		details = append(details, message)
	}
	if len(ratings) > 0 {
		label := "Safety rating"
		if len(ratings) != 1 {
			label += "s"
		}
		details = append(details, label+": "+strings.Join(ratings, ", "))
	}
	return strings.Join(details, ". ")
}

var googleGenerativeAIConfig = &googleStreamConfig{
	api: APIGoogleGenerativeAI,
	preflight: func(model *Model, options *GoogleOptions) error {
		if options.APIKey == "" {
			return errors.New(noAPIKeyMessage(model.Provider))
		}
		return nil
	},
	request:               requestGoogleStream,
	noFinishReasonMessage: "Google stream ended without a finish reason",
	providerName:          "Google",
}

// streamGoogle runs one Google streaming request through the shared loop.
func streamGoogle(model *Model, context TranscriptContext, options *GoogleOptions, config *googleStreamConfig) *AssistantMessageEventStream {
	if config == nil {
		config = googleGenerativeAIConfig
	}
	stream := NewAssistantMessageEventStream()
	normalizedContext := CollapseSystemMessages(context)

	go func() {
		ctx := bgCtx()
		if options != nil && options.Ctx != nil {
			ctx = options.Ctx
		}
		if options == nil {
			options = &GoogleOptions{}
		}
		output := &AssistantMessage{
			API: config.api, Provider: model.Provider, Model: model.ID,
			Usage: Usage{Cost: UsageCost{}}, StopReason: StopPending,
			Timestamp: time.Now().UnixMilli(),
		}
		fail := func(err error) {
			output.StopReason = abortableStopReason(ctx)
			message := FormatProviderError(NormalizeProviderError(err), "")
			endStreamWithMessage(stream, output, message)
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

		if err := config.preflight(model, options); err != nil {
			fail(err)
			return
		}
		params, err := BuildGoogleParams(model, normalizedContext, options)
		if err != nil {
			fail(err)
			return
		}
		var body []byte
		if config.api == APIGoogleGenerativeAI {
			body, err = marshalGoogleDeveloperRequest(params)
		} else {
			body, err = marshalGoogleVertexRequest(params)
		}
		if err != nil {
			fail(err)
			return
		}
		requestModel := model
		if options.OnPayload != nil {
			payload, err := googleSDKPayload(model, params)
			if err != nil {
				fail(err)
				return
			}
			if next := options.OnPayload(payload, model); next != nil {
				modelName, replacement, err := googleSDKRequest(next, config.api)
				if err != nil {
					fail(err)
					return
				}
				copied := *model
				copied.ID = modelName
				requestModel, body = &copied, replacement
			}
		}

		resp, err := config.request(ctx, requestModel, body, options)
		if err != nil {
			fail(err)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		reportResponse(options.OnResponse, resp, model)
		stream.Push(AssistantMessageEvent{Type: EventStart, Partial: output})

		var currentBlock Content
		var currentBlockBuffer *strings.Builder
		blockIndex := func() int { return len(output.Content) - 1 }
		// endCurrentBlock emits the end event of the open text or thinking block.
		endCurrentBlock := func() {
			if text, ok := currentBlock.(TextContent); ok {
				stream.Push(AssistantMessageEvent{Type: EventTextEnd, ContentIndex: blockIndex(), Content: text.Text, Partial: output})
			} else if thinking, ok := currentBlock.(ThinkingContent); ok {
				stream.Push(AssistantMessageEvent{Type: EventThinkingEnd, ContentIndex: blockIndex(), Content: thinking.Thinking, Partial: output})
			}
		}

		receivedChunkCount := 0
		promptBlockError := ""
		iterErr := iterateGoogleChunks(ctx, resp.Body, func(chunk *googleChunk) error {
			if options.OnProviderStreamEvent != nil {
				options.OnProviderStreamEvent(chunk.Raw, model)
			}
			receivedChunkCount++
			if feedback := chunk.PromptFeedback; feedback != nil && feedback.BlockReason != "" && promptBlockError == "" {
				ratings := make([]string, 0, len(feedback.SafetyRatings))
				for _, rating := range feedback.SafetyRatings {
					if rating.Category == "" {
						continue
					}
					entry := rating.Category
					if rating.Probability != "" {
						entry += " (" + rating.Probability + ")"
					}
					ratings = append(ratings, entry)
				}
				promptBlockError = googlePromptBlockError(config.providerName, feedback.BlockReason, feedback.BlockReasonMessage, ratings)
			}
			// Upstream output.responseId ||= chunk.responseId.
			if output.ResponseID == nil || *output.ResponseID == "" {
				output.ResponseID = chunk.ResponseID
			}
			if len(chunk.Candidates) > 0 {
				candidate := chunk.Candidates[0]
				if candidate.Content != nil {
					for i := range candidate.Content.Parts {
						part := &candidate.Content.Parts[i]
						// Upstream keys the block on `part.text !== undefined`;
						// a lone `thought: true` marker starts nothing.
						if part.HasText() {
							isThinking := IsThinkingPart(part)
							if currentBlock == nil ||
								(isThinking && currentBlock.contentKind() != KindThinking) ||
								(!isThinking && currentBlock.contentKind() != KindText) {
								endCurrentBlock()
								if isThinking {
									currentBlock = ThinkingContent{}
									currentBlockBuffer = &strings.Builder{}
									output.Content = append(output.Content, currentBlock)
									stream.Push(AssistantMessageEvent{Type: EventThinkingStart, ContentIndex: blockIndex(), Partial: output})
								} else {
									currentBlock = TextContent{}
									currentBlockBuffer = &strings.Builder{}
									output.Content = append(output.Content, currentBlock)
									stream.Push(AssistantMessageEvent{Type: EventTextStart, ContentIndex: blockIndex(), Partial: output})
								}
							}
							if thinking, ok := currentBlock.(ThinkingContent); ok {
								_, _ = currentBlockBuffer.WriteString(part.Text)
								thinking.Thinking = currentBlockBuffer.String()
								if signature := RetainThoughtSignature(deref(thinking.ThinkingSignature), part.ThoughtSignature); signature != "" {
									thinking.ThinkingSignature = &signature
								}
								currentBlock = thinking
								output.Content[blockIndex()] = thinking
								stream.Push(AssistantMessageEvent{Type: EventThinkingDelta, ContentIndex: blockIndex(), Delta: part.Text, Partial: output})
							} else if text, ok := currentBlock.(TextContent); ok {
								_, _ = currentBlockBuffer.WriteString(part.Text)
								text.Text = currentBlockBuffer.String()
								if signature := RetainThoughtSignature(deref(text.TextSignature), part.ThoughtSignature); signature != "" {
									text.TextSignature = &signature
								}
								currentBlock = text
								output.Content[blockIndex()] = text
								stream.Push(AssistantMessageEvent{Type: EventTextDelta, ContentIndex: blockIndex(), Delta: part.Text, Partial: output})
							}
						}

						if part.FunctionCall != nil {
							if currentBlock != nil {
								endCurrentBlock()
								currentBlock = nil
								currentBlockBuffer = nil
							}

							// Generate a unique id when absent or duplicated.
							providedID := part.FunctionCall.ID
							needsNewID := providedID == ""
							if !needsNewID {
								for _, block := range output.Content {
									if call, ok := block.(ToolCall); ok && call.ID == providedID {
										needsNewID = true
									}
								}
							}
							toolCallID := providedID
							if needsNewID {
								toolCallID = fmt.Sprintf("%s_%d_%d", part.FunctionCall.Name,
									time.Now().UnixMilli(), googleToolCallCounter.Add(1))
							}
							args := part.FunctionCall.Args
							if len(args) == 0 || string(args) == "null" {
								// Upstream (functionCall.args ?? {}).
								args = json.RawMessage("{}")
							}
							call := ToolCall{ID: toolCallID, Name: part.FunctionCall.Name, Arguments: args}
							if part.ThoughtSignature != nil && *part.ThoughtSignature != "" {
								signature := *part.ThoughtSignature
								call.ThoughtSignature = &signature
							}
							output.Content = append(output.Content, call)
							stream.Push(AssistantMessageEvent{Type: EventToolcallStart, ContentIndex: blockIndex(), Partial: output})
							stream.Push(AssistantMessageEvent{Type: EventToolcallDelta, ContentIndex: blockIndex(),
								Delta: string(mustMarshalJSON(call.Arguments)), Partial: output})
							finalCall := call
							stream.Push(AssistantMessageEvent{Type: EventToolcallEnd, ContentIndex: blockIndex(), ToolCall: &finalCall, Partial: output})
						}
					}
				}
				if candidate.FinishReason != "" {
					raw := candidate.FinishReason
					output.RawStopReason = &raw
					stopReason, err := MapGoogleStopReason(candidate.FinishReason)
					if err != nil {
						return err
					}
					output.StopReason = stopReason
					hasToolCall := false
					for _, block := range output.Content {
						if _, ok := block.(ToolCall); ok {
							hasToolCall = true
						}
					}
					if hasToolCall && output.StopReason == StopStop {
						output.StopReason = StopToolUse
					}
				}
			}
			if chunk.UsageMetadata != nil {
				usage := chunk.UsageMetadata
				inputTokens := deref(usage.PromptTokenCount) - deref(usage.CachedContentTokenCount)
				outputTokens := jsnum.ToInt64(float64(deref(usage.CandidatesTokenCount)) + float64(deref(usage.ThoughtsTokenCount)))
				output.Usage = Usage{
					Input:       inputTokens,
					Output:      outputTokens,
					CacheRead:   deref(usage.CachedContentTokenCount),
					CacheWrite:  0,
					TotalTokens: deref(usage.TotalTokenCount),
					Cost:        UsageCost{},
				}
				reasoning := deref(usage.ThoughtsTokenCount)
				output.Usage.Reasoning = &reasoning
				// The reference builds this usage as one literal with
				// `reasoning` before `totalTokens` (D642).
				output.Usage = UsageWithSplitsBeforeTotal(output.Usage)
				CalculateCost(model, &output.Usage)
			}
			return nil
		})
		if iterErr != nil {
			fail(iterErr)
			return
		}

		endCurrentBlock()
		if ctxErr(ctx) != nil {
			fail(errRequestAborted)
			return
		}
		if output.StopReason == StopPending {
			if promptBlockError != "" {
				fail(errors.New(promptBlockError))
				return
			}
			chunkLabel := "chunks"
			if receivedChunkCount == 1 {
				chunkLabel = "chunk"
			}
			fail(fmt.Errorf("%s after receiving %d %s", config.noFinishReasonMessage, receivedChunkCount, chunkLabel))
			return
		}
		if output.StopReason == StopAborted || output.StopReason == StopError {
			message := "An unknown error occurred"
			if output.RawStopReason != nil {
				message = "Provider stopped with: " + *output.RawStopReason
			}
			fail(errors.New(message))
			return
		}
		stream.Push(AssistantMessageEvent{Type: EventDone, Reason: output.StopReason, Message: output})
		stream.End(&output)
	}()
	return stream
}

// googleAPIErrorMessage composes the @google/genai ApiError message that
// throwErrorIfNotOK raises (google-generative-ai.ts catch ->
// normalizeProviderError -> formatProviderError). A JSON response is
// re-stringified like JSON.parse/JSON.stringify; any other content type is
// wrapped in the SDK's {"error":{message,code,status}} envelope.
func googleAPIErrorMessage(status int, statusLine, contentType string, raw []byte) string {
	if strings.Contains(contentType, "application/json") {
		if len(bytes.TrimSpace(raw)) == 0 {
			// D269: upstream reports V8's "Unexpected end of JSON input".
			return "unexpected end of JSON input"
		}
		encoded, err := canonicalJavaScriptJSON(raw)
		if err != nil {
			// The SDK lets its JSON.parse SyntaxError escape; the port surfaces
			// its decoder message instead (D269).
			return err.Error()
		}
		return string(encoded)
	}
	type googleErrorDetail struct {
		Message string `json:"message"`
		Code    int    `json:"code"`
		Status  string `json:"status"`
	}
	envelope := struct {
		Error googleErrorDetail `json:"error"`
	}{Error: googleErrorDetail{
		Message: string(raw),
		Code:    status,
		Status:  googleStatusText(statusLine, status),
	}}
	encoded, err := MarshalJSON(envelope)
	if err != nil {
		return string(raw)
	}
	return string(encoded)
}

// googleStatusText takes the reason phrase from the response status line, the
// same value fetch exposes as Response.statusText.
func googleStatusText(statusLine string, status int) string {
	prefix := strconv.Itoa(status) + " "
	if after, ok := strings.CutPrefix(statusLine, prefix); ok {
		return after
	}
	return http.StatusText(status)
}

// requestGoogleStream issues the streamGenerateContent call with the shared
// provider retry policy.
func requestGoogleStream(ctx context.Context, model *Model, body []byte, options *GoogleOptions) (*http.Response, error) {
	url := strings.TrimSuffix(model.BaseURL, "/") + "/models/" + model.ID + ":streamGenerateContent?alt=sse"
	resp, err := RetryProviderRequest(ctx, func() (*http.Response, error) {
		req, nerr := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if nerr != nil {
			return nil, nerr
		}
		req.Header.Set("Content-Type", "application/json")
		ApplyIdentityHeaders(req.Header, model, options.Identity)
		req.Header.Set("x-goog-api-key", options.APIKey)
		for name, value := range model.Headers {
			req.Header.Set(name, value)
		}
		applyProviderHeaders(req.Header, options.Headers)
		hresp, rerr := DoProviderRequestWithIdleTimeout(req, options.TimeoutMs, options.HTTPIdleTimeoutMs)
		if rerr != nil {
			return nil, rerr
		}
		if hresp.StatusCode < 200 || hresp.StatusCode >= 300 {
			raw, _ := io.ReadAll(io.LimitReader(hresp.Body, 1<<20))
			_ = hresp.Body.Close()
			return nil, &ProviderError{
				Status: hresp.StatusCode, Headers: hresp.Header,
				Message: googleAPIErrorMessage(hresp.StatusCode, hresp.Status, hresp.Header.Get("Content-Type"), raw),
			}
		}
		return hresp, nil
	}, &ProviderRetryOptions{MaxRetries: options.MaxRetries, MaxRetryDelayMS: options.MaxRetryDelayMs,
		OnErrorResponse: errorResponseReporter(options.OnResponse, model)})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// iterateGoogleChunks decodes the SSE body and hands each chunk to emit; an
// error from emit stops the stream, as a throw inside upstream's loop does.
func iterateGoogleChunks(ctx context.Context, body io.Reader, emit func(chunk *googleChunk) error) error {
	scanner := newSSEScanner(body)
	decoder := &SSEDecoder{}
	process := func(data string) error {
		data = strings.TrimSpace(data)
		if data == "" || data == "[DONE]" {
			return nil
		}
		if err := googleStreamErrorChunk(data); err != nil {
			return err
		}
		var chunk googleChunk
		if err := json.Unmarshal(json.RawMessage(data), &chunk); err != nil {
			// The SDK's chunk.json() throws on malformed chunk JSON; the
			// reference surfaces that failure instead of dropping the chunk.
			return fmt.Errorf("exception parsing stream chunk %s. %w", data, err)
		}
		chunk.Raw = json.RawMessage(data)
		return emit(&chunk)
	}
	for scanner.Scan() {
		if ctxErr(ctx) != nil {
			return ctxErr(ctx)
		}
		if event := decoder.decodeLine(scanner.Text()); event != nil {
			if err := process(event.Data); err != nil {
				return err
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	// The SDK throws on a trailing segment with no terminating blank line
	// instead of dispatching it (processStreamResponse at EOF).
	if JSTrim(strings.Join(decoder.raw, "\n")) != "" {
		return errors.New("Incomplete JSON segment at the end")
	}
	return nil
}

// googleStreamErrorChunk ports the SDK's throwIfStreamErrorChunk: a chunk that
// parses as a JSON object holding an `error` object with a numeric code from 400
// to 599 is an ApiError, not a candidate, so the stream fails with
// `got status: ${status}. ${JSON.stringify(chunk)}`. The message is what the
// caller sees, because the ApiError carries no body for the formatter to add.
func googleStreamErrorChunk(data string) error {
	trimmed := []byte(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(trimmed, &envelope) != nil || len(envelope.Error) == 0 {
		return nil
	}
	errorValue := bytes.TrimSpace(envelope.Error)
	if len(errorValue) == 0 || errorValue[0] != '{' {
		return nil
	}
	var detail struct {
		Code   *float64        `json:"code"`
		Status json.RawMessage `json:"status"`
	}
	if json.Unmarshal(errorValue, &detail) != nil || detail.Code == nil {
		return nil
	}
	code := *detail.Code
	// `typeof code === "number" && code >= 400 && code < 600`, so a 3xx or a
	// code outside the range stays a candidate-less chunk. A fractional code
	// in range throws upstream too; the SDK keeps it as a number.
	if code < 400 || code >= 600 {
		return nil
	}
	status := "undefined"
	if len(detail.Status) > 0 {
		if value, err := decodeOrderedJSON(detail.Status); err == nil {
			status = JSValueToString(jsAnyValue(value))
		} else {
			status = string(detail.Status)
		}
	}
	encoded, err := canonicalJavaScriptJSON(trimmed)
	if err != nil {
		encoded = trimmed
	}
	return &ProviderError{
		Status:  int(code),
		Message: "got status: " + status + ". " + string(encoded),
	}
}

// StreamGoogleGenerativeAISimple maps reasoning levels onto the Google
// thinking controls (port of streamSimple).
func StreamGoogleGenerativeAISimple(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
	stream, options, ok := startSimpleStream(model, options)
	if !ok {
		return stream
	}
	go func() {
		googleOptions := &GoogleOptions{StreamOptions: withSimpleMaxTokens(model, context, options.StreamOptions), ToolChoice: deref(options.ToolChoice)}
		if options.Reasoning == "" {
			googleOptions.Thinking = &GoogleThinkingOption{Enabled: false}
			forwardStream(stream, StreamGoogleGenerativeAI(model, context, googleOptions))
			return
		}
		clamped := ClampThinkingLevel(model, options.Reasoning)
		if clamped == ThinkOff {
			googleOptions.Thinking = &GoogleThinkingOption{Enabled: false}
			forwardStream(stream, StreamGoogleGenerativeAI(model, context, googleOptions))
			return
		}
		resolved, err := ResolveGoogleThinkingLevel(model, clamped)
		if err != nil {
			endStreamWithError(stream, model, err.Error())
			return
		}
		if UsesGoogleThinkingLevel(model) {
			googleOptions.Thinking = &GoogleThinkingOption{Enabled: true, Level: ToGoogleThinkingLevel(resolved)}
		} else {
			budget := GetGoogleBudget(model, resolved, options.ThinkingBudgets)
			googleOptions.Thinking = &GoogleThinkingOption{Enabled: true, BudgetTokens: &budget}
		}
		forwardStream(stream, StreamGoogleGenerativeAI(model, context, googleOptions))
	}()
	return stream
}

// forwardStream pumps an inner stream into an outer one.
func forwardStream(outer *AssistantMessageEventStream, inner *AssistantMessageEventStream) {
	for {
		event, ok := inner.Next(bgCtx())
		if !ok {
			break
		}
		outer.Push(event)
	}
	if result, err := inner.Result(bgCtx()); err == nil {
		outer.End(&result)
	} else {
		outer.End(nil)
	}
}
