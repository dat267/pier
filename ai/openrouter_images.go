package ai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of api/openrouter-images.ts: OpenRouter's image generation through the
// chat completions endpoint (modalities: ["image"]).

// openRouterImagesEndpoint is the chat completions path the image request
// posts to.
const openRouterImagesEndpoint = "/chat/completions"

// OpenRouterImages implements ProviderImages.
type OpenRouterImages struct{}

// GenerateImages runs one image generation (upstream generateImages).
func (OpenRouterImages) GenerateImages(model *ImagesModel, context ImagesContext, options *ImagesOptions) *AssistantImages {
	output := &AssistantImages{
		API: model.API, Provider: model.Provider, Model: model.ID,
		Output: []ImagesOutputContent{}, StopReason: ImagesStopStop,
		Timestamp: time.Now().UnixMilli(),
	}
	if options == nil {
		options = &ImagesOptions{}
	}
	if options.APIKey == "" {
		message := noAPIKeyMessage(model.Provider)
		output.StopReason = ImagesStopError
		output.ErrorMessage = &message
		return output
	}

	// Upstream passes the image model itself to both hooks, so the fields a hook
	// can read (input modalities, cost, per-model headers) are carried over.
	hookModel := &Model{
		ID: model.ID, Name: model.Name, API: model.API, Provider: model.Provider, BaseURL: model.BaseURL,
		Input: model.Input, Cost: model.Cost, Headers: model.Headers,
	}
	var params any = buildOpenRouterImagesParams(model, context, options)
	if options.OnPayload != nil {
		payload := mustMarshalJSON(params)
		if next := options.OnPayload(payload, hookModel); next != nil {
			// Upstream sends a replacement verbatim; a map round trip would
			// re-sort every member and drop unknown nested order.
			params = next
		}
	}
	body, err := MarshalJSON(params)
	if err != nil {
		message := err.Error()
		output.StopReason = ImagesStopError
		output.ErrorMessage = &message
		return output
	}

	ctx := bgCtx()
	if options.Ctx != nil {
		ctx = options.Ctx
	}
	requestURL := strings.TrimRight(model.BaseURL, "/") + openRouterImagesEndpoint
	response, err := RetryProviderRequest(ctx, func() (*http.Response, error) {
		request, nerr := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(body))
		if nerr != nil {
			return nil, nerr
		}
		request.Header.Set("Content-Type", "application/json")
		for name, value := range identityHeaders(model.Provider, model.BaseURL, options.Identity) {
			request.Header.Set(name, value)
		}
		request.Header.Set("Authorization", "Bearer "+options.APIKey)
		for name, value := range model.Headers {
			request.Header.Set(name, value)
		}
		applyProviderHeaders(request.Header, options.Headers)
		hresp, rerr := DoProviderRequestWithSDKTimeoutAndIdle(request, options.TimeoutMs, options.HTTPIdleTimeoutMs)
		if rerr != nil {
			return nil, rerr
		}
		if hresp.StatusCode >= 400 {
			return nil, openAIProviderError(hresp)
		}
		return hresp, nil
	}, &ProviderRetryOptions{MaxRetries: options.MaxRetries, MaxRetryDelayMS: options.MaxRetryDelayMs,
		OnErrorResponse: func(errorResponse ProviderResponse) {
			if options.OnResponse != nil {
				options.OnResponse(errorResponse, hookModel)
			}
		}})
	if err != nil {
		if options.Ctx != nil && options.Ctx.Err() != nil {
			output.StopReason = ImagesStopAborted
		} else {
			output.StopReason = ImagesStopError
		}
		message := FormatProviderError(NormalizeProviderError(err), "")
		output.ErrorMessage = &message
		return output
	}
	defer func() { _ = response.Body.Close() }()
	if options.OnResponse != nil {
		options.OnResponse(ProviderResponse{Status: response.StatusCode, Headers: headersToRecord(response.Header)}, hookModel)
	}

	raw, readErr := readCappedDocument(response.Body, openRouterImagesBodyLimit)
	if readErr != nil {
		output.StopReason = ImagesStopError
		message := FormatProviderError(NormalizeProviderError(readErr), "")
		output.ErrorMessage = &message
		return output
	}
	var payload struct {
		// ID is read raw so an absent id leaves ResponseID unset: upstream
		// assigns imageResponse.id, which is undefined when the key is missing
		// and an empty string when it is present but empty.
		ID      json.RawMessage        `json:"id"`
		Error   *openRouterChoiceError `json:"error"`
		Choices []struct {
			Error              *openRouterChoiceError `json:"error"`
			FinishReason       *string                `json:"finish_reason"`
			NativeFinishReason json.RawMessage        `json:"native_finish_reason"`
			Message            struct {
				Content json.RawMessage `json:"content"`
				Images  []struct {
					ImageURL json.RawMessage `json:"image_url"`
				} `json:"images"`
			} `json:"message"`
		} `json:"choices"`
		Usage json.RawMessage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		message := err.Error()
		output.StopReason = ImagesStopError
		output.ErrorMessage = &message
		return output
	}
	if len(payload.ID) > 0 {
		var responseID string
		if err := json.Unmarshal(payload.ID, &responseID); err == nil {
			output.ResponseID = &responseID
		}
	}
	if len(payload.Usage) > 0 {
		var usage openRouterImagesUsage
		if err := json.Unmarshal(payload.Usage, &usage); err == nil {
			computed := parseOpenRouterImagesUsage(usage, model)
			output.Usage = &computed
		}
	}
	if len(payload.Choices) == 0 {
		message := "Provider returned no choices"
		if formatted := payload.Error.format(); formatted != "" {
			message = formatted
		}
		output.StopReason = ImagesStopError
		output.ErrorMessage = &message
		return output
	}
	{
		choice := payload.Choices[0]
		choiceError := choice.Error.format()
		if choiceError == "" {
			choiceError = payload.Error.format()
		}
		if choiceError != "" {
			output.StopReason = ImagesStopError
			output.ErrorMessage = &choiceError
			return output
		}
		if finish := choice.FinishReason; finish != nil && *finish != "" && *finish != "stop" && *finish != "end" {
			message := "Provider finish_reason: " + *finish
			var native string
			if json.Unmarshal(choice.NativeFinishReason, &native) == nil && native != "" && native != *finish {
				message += " (native_finish_reason: " + native + ")"
			}
			output.StopReason = ImagesStopError
			output.ErrorMessage = &message
			return output
		}
		var text string
		if err := json.Unmarshal(choice.Message.Content, &text); err == nil && text != "" {
			output.Output = append(output.Output, TextContent{Text: text})
		}
		for _, image := range choice.Message.Images {
			imageURL := ""
			if err := json.Unmarshal(image.ImageURL, &imageURL); err != nil {
				var record struct {
					URL string `json:"url"`
				}
				if err := json.Unmarshal(image.ImageURL, &record); err == nil {
					imageURL = record.URL
				}
			}
			if !strings.HasPrefix(imageURL, "data:") {
				continue
			}
			matches := openRouterDataURLPattern.FindStringSubmatch(imageURL)
			if matches == nil {
				continue
			}
			output.Output = append(output.Output, ImageContent{MimeType: matches[1], Data: matches[2]})
		}
	}
	return output
}

var openRouterDataURLPattern = regexp.MustCompile(`^data:([^;]+);base64,(.+)$`)

// openRouterImagesParams mirrors the upstream object literal, whose member
// order is the request wire order.
type openRouterImagesParams struct {
	Model      string                    `json:"model"`
	Messages   []openRouterImagesMessage `json:"messages"`
	Stream     bool                      `json:"stream"`
	Modalities []string                  `json:"modalities"`
	// ImageConfig is sent only when an aspect ratio or size was requested.
	ImageConfig *openRouterImageConfig `json:"image_config,omitempty"`
}

type openRouterImageConfig struct {
	AspectRatio string `json:"aspect_ratio,omitempty"`
	ImageSize   string `json:"image_size,omitempty"`
}

// openRouterChoiceError is an error object OpenRouter puts on a response or choice.
type openRouterChoiceError struct {
	Message *string         `json:"message"`
	Code    json.RawMessage `json:"code"`
}

// format mirrors formatOpenRouterError in openrouter-images.ts (pi v1.7.0).
func (e *openRouterChoiceError) format() string {
	if e == nil {
		return ""
	}
	if e.Message != nil && JSTrim(*e.Message) != "" {
		return JSTrim(*e.Message)
	}
	code := JSTrim(string(e.Code))
	if code == "" || code == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(e.Code, &text) == nil {
		code = JSTrim(text)
	}
	if code == "" {
		return ""
	}
	return "Provider error (" + code + ")"
}

type openRouterImagesMessage struct {
	Role    string `json:"role"`
	Content []any  `json:"content"`
}

type openRouterImagesTextPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type openRouterImagesURL struct {
	URL string `json:"url"`
}

type openRouterImagesImagePart struct {
	Type     string              `json:"type"`
	ImageURL openRouterImagesURL `json:"image_url"`
}

// openAIProviderError reads and closes a failed response's body (at most
// 1 MiB) and reports it as the openai SDK's APIError would.
func openAIProviderError(response *http.Response) *ProviderError {
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	_ = response.Body.Close()
	message, body := openAIAPIError(response.StatusCode, raw)
	return &ProviderError{Status: response.StatusCode, Headers: response.Header, Message: message, Body: body}
}

// openAIAPIError reproduces the openai SDK's APIError message and the body
// normalizeProviderError reports: the parsed `error` object when the body is a
// JSON envelope, otherwise the raw text. The message is "<status> <text>",
// or "<status> status code (no body)" for an empty body.
func openAIAPIError(status int, raw []byte) (string, string) {
	text := JSTrim(string(raw))
	if text == "" {
		return fmt.Sprintf("%d status code (no body)", status), ""
	}
	// makeMessage (node_modules/openai/src/core/error.ts:37-57) prefers
	// `error.message`, JSON.stringify's it when it is not a string, else
	// JSON.stringify's the whole `error`, else the fallback message; a falsy
	// result becomes "<status> status code (no body)".
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil && len(envelope.Error) > 0 {
		var compact bytes.Buffer
		if json.Compact(&compact, envelope.Error) == nil {
			descriptor := compact.String()
			message := apiErrorMessagePart(envelope.Error)
			if message == "" {
				// A falsy `error` falls through to the fallback message.
				message = descriptor
			}
			return fmt.Sprintf("%d %s", status, message), descriptor
		}
	}
	return fmt.Sprintf("%d %s", status, text), text
}

// apiErrorMessagePart renders the `message` arm of the SDK's makeMessage: the
// string itself, a stringified non-string message, or "" when the error has no
// truthy `message` (which the caller then replaces with the whole error).
func apiErrorMessagePart(raw json.RawMessage) string {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return ""
	}
	message, ok := object["message"]
	if !ok {
		return ""
	}
	var text string
	if err := json.Unmarshal(message, &text); err == nil {
		// A falsy JS value ("" / null) is not a message.
		if text == "" {
			return ""
		}
		return text
	}
	trimmed := JSTrim(string(message))
	if trimmed == "null" || trimmed == "false" || trimmed == "0" || trimmed == `""` {
		return ""
	}
	return trimmed
}

// buildOpenRouterImagesParams renders the chat completions payload.
func buildOpenRouterImagesParams(model *ImagesModel, context ImagesContext, options *ImagesOptions) openRouterImagesParams {
	content := make([]any, 0, len(context.Input))
	for _, item := range context.Input {
		switch typed := item.(type) {
		case TextContent:
			content = append(content, openRouterImagesTextPart{Type: "text", Text: typed.Text})
		case ImageContent:
			content = append(content, openRouterImagesImagePart{
				Type:     "image_url",
				ImageURL: openRouterImagesURL{URL: "data:" + typed.MimeType + ";base64," + typed.Data},
			})
		}
	}
	modalities := []string{"image"}
	if slices.Contains(model.Output, "text") {
		modalities = []string{"image", "text"}
	}
	params := openRouterImagesParams{
		Model:      model.ID,
		Messages:   []openRouterImagesMessage{{Role: "user", Content: content}},
		Stream:     false,
		Modalities: modalities,
	}
	if options != nil && (options.AspectRatio != "" || options.Size != "") {
		params.ImageConfig = &openRouterImageConfig{AspectRatio: options.AspectRatio, ImageSize: options.Size}
	}
	return params
}

// openRouterImagesUsage is the usage block of an OpenRouter images response.
type openRouterImagesUsage struct {
	PromptTokens        float64 `json:"prompt_tokens"`
	CompletionTokens    float64 `json:"completion_tokens"`
	PromptTokensDetails *struct {
		CachedTokens     *float64 `json:"cached_tokens"`
		CacheWriteTokens *float64 `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens *float64 `json:"reasoning_tokens"`
		ImageTokens     *float64 `json:"image_tokens"`
	} `json:"completion_tokens_details"`
	OpenRouterUsageAccounting
}

// parseOpenRouterImagesUsage derives usage and cost (upstream parseUsage).
func parseOpenRouterImagesUsage(raw openRouterImagesUsage, model *ImagesModel) Usage {
	promptTokens := jsnum.ToInt64(raw.PromptTokens)
	reportedCached := int64(0)
	cacheWrite := int64(0)
	if raw.PromptTokensDetails != nil {
		if raw.PromptTokensDetails.CachedTokens != nil {
			reportedCached = jsnum.ToInt64(*raw.PromptTokensDetails.CachedTokens)
		}
		if raw.PromptTokensDetails.CacheWriteTokens != nil {
			cacheWrite = jsnum.ToInt64(*raw.PromptTokensDetails.CacheWriteTokens)
		}
	}
	cacheRead := reportedCached
	if cacheWrite > 0 {
		cacheRead = jsnum.ToInt64(max(0, float64(reportedCached)-float64(cacheWrite)))
	}
	inputTokens := jsnum.ToInt64(max(0, float64(promptTokens)-float64(cacheRead)-float64(cacheWrite)))
	outputTokens := jsnum.ToInt64(raw.CompletionTokens)
	usage := Usage{
		Input: inputTokens, Output: outputTokens,
		CacheRead: cacheRead, CacheWrite: cacheWrite,
		TotalTokens: jsnum.ToInt64(float64(inputTokens) + float64(outputTokens) + float64(cacheRead) + float64(cacheWrite)),
	}
	// completion_tokens already includes reasoning_tokens.
	reasoning := int64(0)
	if details := raw.CompletionTokensDetails; details != nil {
		if details.ReasoningTokens != nil {
			reasoning = jsnum.ToInt64(*details.ReasoningTokens)
		}
		// Absent, not 0, when OpenRouter omits the split: 0 would claim no image tokens.
		if details.ImageTokens != nil {
			imageOutput := jsnum.ToInt64(*details.ImageTokens)
			usage.ImageOutput = &imageOutput
		}
	}
	usage.Reasoning = &reasoning
	// The reference builds this usage as one literal with `reasoning` and then
	// `imageOutput` before `totalTokens` (D642).
	usage = UsageWithSplitsBeforeTotal(usage)
	CalculateCost(&Model{Cost: model.Cost}, &usage)
	ApplyOpenRouterReportedCost(&usage, raw.OpenRouterUsageAccounting)
	return usage
}

// OpenRouterImagesProvider builds the built-in OpenRouter image provider
// (upstream openrouterImagesProvider).
func OpenRouterImagesProvider() *ImagesProvider {
	return CreateImagesProvider(ImageProviderOptions{
		ID:   "openrouter",
		Name: "OpenRouter",
		Auth: ProviderAuth{
			APIKey: EnvApiKeyAuth("OpenRouter API key", []string{"OPENROUTER_API_KEY"}),
			OAuth:  OpenRouterOAuth(),
		},
		Models: GetBuiltinImageModels("openrouter"),
		API:    OpenRouterImages{},
	})
}

// BuiltinImagesProviders lists every built-in image provider (upstream
// builtinImagesProviders).
func BuiltinImagesProviders() []*ImagesProvider {
	return []*ImagesProvider{OpenRouterImagesProvider()}
}

// BuiltinImagesModels registers every built-in image provider (upstream
// builtinImagesModels).
func BuiltinImagesModels(models *ImagesModels) *ImagesModels {
	for _, provider := range BuiltinImagesProviders() {
		models.SetProvider(provider)
	}
	return models
}
