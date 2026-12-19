package ai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of api/openrouter-images.ts, api/openrouter-chat-images.ts and
// api/openrouter-images-shared.ts: OpenRouter's image generation through
// POST /images and the legacy chat completions endpoint.

const (
	openRouterImagesEndpoint     = "/images"
	openRouterChatImagesEndpoint = "/chat/completions"
	openRouterImagesLabel        = "OpenRouter Images"
)

// OpenRouterImages implements ProviderImages over openrouter's /images API.
type OpenRouterImages struct{}

// OpenRouterChatImages implements ProviderImages over openrouter's legacy
// chat-completions image API.
type OpenRouterChatImages struct{}

func newOpenRouterImagesResult(model *ImagesModel) *AssistantImages {
	return &AssistantImages{
		API: model.API, Provider: model.Provider, Model: model.ID,
		Output: []ImagesOutputContent{}, StopReason: ImagesStopStop,
		Timestamp: time.Now().UnixMilli(),
	}
}

func openRouterHookModel(model *ImagesModel) *Model {
	// Upstream passes the image model itself to both hooks, so the fields a hook
	// can read (input modalities, cost, per-model headers) are carried over.
	return &Model{
		ID: model.ID, Name: model.Name, API: model.API, Provider: model.Provider, BaseURL: model.BaseURL,
		Input: model.Input, Cost: model.Cost, Headers: model.Headers,
	}
}

// failOpenRouterImagesThrown records an error thrown inside the upstream try
// block: a canceled request reports aborted, everything else error.
func failOpenRouterImagesThrown(output *AssistantImages, options *ImagesOptions, message string) *AssistantImages {
	if options != nil && options.Ctx != nil && options.Ctx.Err() != nil {
		output.StopReason = ImagesStopAborted
	} else {
		output.StopReason = ImagesStopError
	}
	output.ErrorMessage = &message
	return output
}

// failOpenRouterImagesParse records a parseOpenRouterError/failImageResult
// failure, which always reports stopReason error.
func failOpenRouterImagesParse(output *AssistantImages, message string) *AssistantImages {
	output.StopReason = ImagesStopError
	output.ErrorMessage = &message
	return output
}

// postOpenRouterImagesRequest reproduces postJsonRequest for the image APIs:
// auth check, onPayload hook, one JSON body, retries, onResponse reporting and
// the parsed response document.
func postOpenRouterImagesRequest(
	output *AssistantImages,
	model *ImagesModel,
	options *ImagesOptions,
	requestURL string,
	params any,
) (json.RawMessage, bool) {
	if options.APIKey == "" {
		failOpenRouterImagesThrown(output, options, noAPIKeyMessage(model.Provider))
		return nil, false
	}
	hookModel := openRouterHookModel(model)
	if options.OnPayload != nil {
		payload, err := MarshalJSON(params)
		if err != nil {
			failOpenRouterImagesThrown(output, options, err.Error())
			return nil, false
		}
		if next := options.OnPayload(payload, hookModel); next != nil {
			// Upstream sends a replacement verbatim; a map round trip would
			// re-sort every member and drop unknown nested order.
			params = next
		}
	}
	body, err := MarshalJSON(params)
	if err != nil {
		failOpenRouterImagesThrown(output, options, err.Error())
		return nil, false
	}
	ctx := bgCtx()
	if options.Ctx != nil {
		ctx = options.Ctx
	}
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
		if hresp.StatusCode < 200 || hresp.StatusCode >= 300 {
			return nil, openRouterImagesHTTPError(hresp)
		}
		return hresp, nil
	}, &ProviderRetryOptions{MaxRetries: options.MaxRetries, MaxRetryDelayMS: options.MaxRetryDelayMs,
		OnErrorResponse: func(errorResponse ProviderResponse) {
			if options.OnResponse != nil {
				options.OnResponse(errorResponse, hookModel)
			}
		}})
	if err != nil {
		message := FormatProviderError(NormalizeProviderError(err), "")
		failOpenRouterImagesThrown(output, options, message)
		return nil, false
	}
	defer func() { _ = response.Body.Close() }()
	if options.OnResponse != nil {
		options.OnResponse(ProviderResponse{Status: response.StatusCode, Headers: headersToRecord(response.Header)}, hookModel)
	}

	raw, readErr := readCappedDocument(response.Body, openRouterImagesBodyLimit)
	if readErr != nil {
		message := FormatProviderError(NormalizeProviderError(readErr), "")
		failOpenRouterImagesThrown(output, options, message)
		return nil, false
	}
	return raw, true
}

// GenerateImages runs one image generation over POST /images (upstream
// api/openrouter-images.ts generateImages).
func (OpenRouterImages) GenerateImages(model *ImagesModel, context ImagesContext, options *ImagesOptions) *AssistantImages {
	output := newOpenRouterImagesResult(model)
	if options == nil {
		options = &ImagesOptions{}
	}
	params, err := buildOpenRouterImagesParams(model, context, options)
	if err != nil {
		return failOpenRouterImagesThrown(output, options, err.Error())
	}
	requestURL := strings.TrimRight(model.BaseURL, "/") + openRouterImagesEndpoint
	raw, ok := postOpenRouterImagesRequest(output, model, options, requestURL, params)
	if !ok {
		return output
	}
	return parseOpenRouterImagesResponse(raw, model, output)
}

// GenerateImages runs one image generation over POST /chat/completions
// (upstream api/openrouter-chat-images.ts generateImages).
func (OpenRouterChatImages) GenerateImages(model *ImagesModel, context ImagesContext, options *ImagesOptions) *AssistantImages {
	output := newOpenRouterImagesResult(model)
	if options == nil {
		options = &ImagesOptions{}
	}
	params := buildOpenRouterChatImagesParams(model, context, options)
	requestURL := strings.TrimRight(model.BaseURL, "/") + openRouterChatImagesEndpoint
	raw, ok := postOpenRouterImagesRequest(output, model, options, requestURL, params)
	if !ok {
		return output
	}
	return parseOpenRouterChatImagesResponse(raw, model, output)
}

// openRouterImagesPOSTParams mirrors buildParams's object literal in
// api/openrouter-images.ts; member order is the request wire order.
type openRouterImagesPOSTParams struct {
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	ResponseFormat string `json:"response_format"`
	AspectRatio    string `json:"aspect_ratio,omitempty"`
	Resolution     string `json:"resolution,omitempty"`
	// InputReferences is sent only when the context contains images.
	InputReferences []openRouterImagesImagePart `json:"input_references,omitempty"`
}

func buildOpenRouterImagesParams(model *ImagesModel, context ImagesContext, options *ImagesOptions) (openRouterImagesPOSTParams, error) {
	promptParts := make([]string, 0, len(context.Input))
	references := make([]openRouterImagesImagePart, 0, len(context.Input))
	for _, item := range context.Input {
		switch typed := item.(type) {
		case TextContent:
			promptParts = append(promptParts, typed.Text)
		case *TextContent:
			promptParts = append(promptParts, typed.Text)
		case ImageContent:
			references = append(references, openRouterImagesImagePart{
				Type:     "image_url",
				ImageURL: openRouterImagesURL{URL: "data:" + typed.MimeType + ";base64," + typed.Data},
			})
		case *ImageContent:
			references = append(references, openRouterImagesImagePart{
				Type:     "image_url",
				ImageURL: openRouterImagesURL{URL: "data:" + typed.MimeType + ";base64," + typed.Data},
			})
		}
	}
	prompt := JSTrim(strings.Join(promptParts, "\n\n"))
	if prompt == "" {
		return openRouterImagesPOSTParams{}, fmt.Errorf("Image generation request requires a text prompt")
	}
	params := openRouterImagesPOSTParams{
		Model:          model.ID,
		Prompt:         prompt,
		ResponseFormat: "b64_json",
	}
	if options != nil {
		if options.AspectRatio != "" {
			params.AspectRatio = options.AspectRatio
		}
		if options.Size != "" {
			params.Resolution = options.Size
		}
	}
	if len(references) > 0 {
		params.InputReferences = references
	}
	return params, nil
}

// parseOpenRouterImagesResponse mirrors parseResponse in
// api/openrouter-images.ts.
func parseOpenRouterImagesResponse(raw json.RawMessage, model *ImagesModel, output *AssistantImages) *AssistantImages {
	record := openRouterJSONRecord(raw)
	if record == nil {
		return failOpenRouterImagesParse(output, "Provider returned an unexpected response")
	}
	if usageRaw, ok := record["usage"]; ok {
		if usage := parseOpenRouterImagesUsage(usageRaw, model, true); usage != nil {
			output.Usage = usage
		}
	}
	if responseError := parseOpenRouterErrorRaw(record["error"]); responseError != "" {
		return failOpenRouterImagesParse(output, responseError)
	}
	data := openRouterJSONArray(record["data"])
	if len(data) == 0 {
		return failOpenRouterImagesParse(output, "Provider returned no images")
	}
	images := make([]ImagesOutputContent, 0, len(data))
	for _, itemRaw := range data {
		item := openRouterJSONRecord(itemRaw)
		if item == nil {
			continue
		}
		b64, ok := openRouterJSONString(item["b64_json"])
		if !ok || b64 == "" {
			continue
		}
		if parsed, ok := parseOpenRouterDataURL(b64); ok {
			images = append(images, parsed)
			continue
		}
		// OpenRouter omits `media_type` when it cannot determine the format; guessing one would mislabel the image.
		mimeType := ""
		if mediaRaw, ok := item["media_type"]; ok {
			if media, ok := openRouterJSONString(mediaRaw); ok {
				mimeType = JSTrim(media)
			}
		}
		if mimeType == "" {
			return failOpenRouterImagesParse(output, "Provider returned an image without a media type")
		}
		images = append(images, ImageContent{MimeType: mimeType, Data: b64})
	}
	if len(images) == 0 {
		return failOpenRouterImagesParse(output, "Provider returned no inline image data")
	}
	output.Output = images
	return output
}

// openRouterChatImagesParams mirrors buildChatParams's object literal in
// api/openrouter-chat-images.ts, whose member order is the request wire order.
type openRouterChatImagesParams struct {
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

// buildOpenRouterChatImagesParams renders the chat completions payload.
func buildOpenRouterChatImagesParams(model *ImagesModel, context ImagesContext, options *ImagesOptions) openRouterChatImagesParams {
	content := make([]any, 0, len(context.Input))
	for _, item := range context.Input {
		switch typed := item.(type) {
		case TextContent:
			content = append(content, openRouterImagesTextPart{Type: "text", Text: typed.Text})
		case *TextContent:
			content = append(content, openRouterImagesTextPart{Type: "text", Text: typed.Text})
		case ImageContent:
			content = append(content, openRouterImagesImagePart{
				Type:     "image_url",
				ImageURL: openRouterImagesURL{URL: "data:" + typed.MimeType + ";base64," + typed.Data},
			})
		case *ImageContent:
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
	params := openRouterChatImagesParams{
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

// parseOpenRouterChatImagesResponse mirrors parseChatResponse in
// api/openrouter-chat-images.ts.
func parseOpenRouterChatImagesResponse(raw json.RawMessage, model *ImagesModel, output *AssistantImages) *AssistantImages {
	record := openRouterJSONRecord(raw)
	if record == nil {
		return failOpenRouterImagesParse(output, "Provider returned an unexpected response")
	}
	if id, ok := openRouterJSONString(record["id"]); ok && id != "" {
		output.ResponseID = &id
	}
	if usageRaw, ok := record["usage"]; ok {
		if usage := parseOpenRouterImagesUsage(usageRaw, model, false); usage != nil {
			output.Usage = usage
		}
	}
	var choice map[string]json.RawMessage
	if choices := openRouterJSONArray(record["choices"]); len(choices) > 0 {
		choice = openRouterJSONRecord(choices[0])
	}
	if choice == nil {
		message := parseOpenRouterErrorRaw(record["error"])
		if message == "" {
			message = "Provider returned no choices"
		}
		return failOpenRouterImagesParse(output, message)
	}
	choiceError := parseOpenRouterErrorRaw(choice["error"])
	if choiceError == "" {
		choiceError = parseOpenRouterErrorRaw(record["error"])
	}
	if choiceError != "" {
		return failOpenRouterImagesParse(output, choiceError)
	}
	finishReason, _ := openRouterJSONString(choice["finish_reason"])
	if finishReason != "" && finishReason != "stop" && finishReason != "end" {
		nativeReason, _ := openRouterJSONString(choice["native_finish_reason"])
		message := "Provider finish_reason: " + finishReason
		if nativeReason != "" && nativeReason != finishReason {
			message += " (native_finish_reason: " + nativeReason + ")"
		}
		return failOpenRouterImagesParse(output, message)
	}
	if message := openRouterJSONRecord(choice["message"]); message != nil {
		if content, ok := openRouterJSONString(message["content"]); ok && content != "" {
			output.Output = append(output.Output, TextContent{Text: content})
		}
		for _, imageRaw := range openRouterJSONArray(message["images"]) {
			image := openRouterJSONRecord(imageRaw)
			if image == nil {
				continue
			}
			imageURL, ok := openRouterJSONString(image["image_url"])
			if !ok {
				if urlRecord := openRouterJSONRecord(image["image_url"]); urlRecord != nil {
					if url, ok := openRouterJSONString(urlRecord["url"]); ok {
						imageURL = url
					}
				}
			}
			if imageURL == "" {
				continue
			}
			if parsed, ok := parseOpenRouterDataURL(imageURL); ok {
				output.Output = append(output.Output, parsed)
			}
		}
	}
	return output
}

// JavaScript's `.` excludes CR, LF, U+2028 and U+2029; Go's `.` excludes only LF.
var openRouterDataURLPattern = regexp.MustCompile(`^data:([^;]+);base64,([^\n\r\x{2028}\x{2029}]+)$`)

func parseOpenRouterDataURL(value string) (ImageContent, bool) {
	matches := openRouterDataURLPattern.FindStringSubmatch(value)
	if matches == nil {
		return ImageContent{}, false
	}
	return ImageContent{MimeType: matches[1], Data: matches[2]}, true
}

// parseOpenRouterErrorRaw mirrors parseOpenRouterError in
// api/openrouter-images-shared.ts.
func parseOpenRouterErrorRaw(raw json.RawMessage) string {
	record := openRouterJSONRecord(raw)
	if record == nil {
		return ""
	}
	if messageRaw, ok := record["message"]; ok {
		if message, ok := openRouterJSONString(messageRaw); ok {
			if trimmed := JSTrim(message); trimmed != "" {
				return trimmed
			}
		}
	}
	codeRaw, ok := record["code"]
	if !ok {
		return ""
	}
	if code, ok := openRouterJSONString(codeRaw); ok {
		if trimmed := JSTrim(code); trimmed != "" {
			return "Provider error (" + trimmed + ")"
		}
		return ""
	}
	if number, ok := openRouterJSONNumber(codeRaw); ok {
		text := JSNumberToString(number)
		if math.IsInf(number, 1) {
			text = "Infinity"
		} else if math.IsInf(number, -1) {
			text = "-Infinity"
		}
		if trimmed := JSTrim(text); trimmed != "" {
			return "Provider error (" + trimmed + ")"
		}
	}
	return ""
}

// parseOpenRouterImagesUsage mirrors parseOpenRouterImageUsage in
// api/openrouter-images-shared.ts.
func parseOpenRouterImagesUsage(raw json.RawMessage, model *ImagesModel, allowDirectCostWithoutByok bool) *Usage {
	record := openRouterJSONRecord(raw)
	if record == nil {
		return nil
	}
	finiteNonNegative := func(value json.RawMessage) float64 {
		number, ok := openRouterJSONNumber(value)
		if !ok || math.IsNaN(number) || math.IsInf(number, 0) || number < 0 {
			return 0
		}
		return number
	}
	promptTokens := finiteNonNegative(record["prompt_tokens"])
	var reportedCachedTokens, cacheWriteTokens float64
	if promptDetails := openRouterJSONRecord(record["prompt_tokens_details"]); promptDetails != nil {
		reportedCachedTokens = finiteNonNegative(promptDetails["cached_tokens"])
		cacheWriteTokens = finiteNonNegative(promptDetails["cache_write_tokens"])
	}
	cacheReadTokens := reportedCachedTokens
	if cacheWriteTokens > 0 {
		cacheReadTokens = math.Max(0, reportedCachedTokens-cacheWriteTokens)
	}
	inputTokens := math.Max(0, promptTokens-cacheReadTokens-cacheWriteTokens)
	outputTokens := finiteNonNegative(record["completion_tokens"])
	var reasoningTokens float64
	var imageOutput *int64
	if completionDetails := openRouterJSONRecord(record["completion_tokens_details"]); completionDetails != nil {
		reasoningTokens = finiteNonNegative(completionDetails["reasoning_tokens"])
		// Undefined, not 0, when OpenRouter omits the split: 0 would claim no image tokens.
		if reported, ok := openRouterJSONNumber(completionDetails["image_tokens"]); ok &&
			!math.IsNaN(reported) && !math.IsInf(reported, 0) && reported >= 0 {
			value := jsnum.ToInt64(reported)
			imageOutput = &value
		}
	}
	input := jsnum.ToInt64(inputTokens)
	output := jsnum.ToInt64(outputTokens)
	cacheRead := jsnum.ToInt64(cacheReadTokens)
	cacheWrite := jsnum.ToInt64(cacheWriteTokens)
	reportedTotal := finiteNonNegative(record["total_tokens"])
	total := math.Max(float64(input)+float64(output)+float64(cacheRead)+float64(cacheWrite), reportedTotal)
	reasoning := jsnum.ToInt64(reasoningTokens)
	usage := Usage{
		Input: input, Output: output,
		CacheRead: cacheRead, CacheWrite: cacheWrite,
		Reasoning: &reasoning, ImageOutput: imageOutput,
		TotalTokens: jsnum.ToInt64(total),
	}
	// The reference builds this usage as one literal with `reasoning` and then
	// `imageOutput` before `totalTokens` (D642).
	usage = UsageWithSplitsBeforeTotal(usage)
	CalculateCost(&Model{Cost: model.Cost}, &usage)

	isBYOK, hasBoolBYOK := openRouterJSONBool(record["is_byok"])
	if hasBoolBYOK {
		accounting := OpenRouterUsageAccounting{IsBYOK: &isBYOK}
		if value, ok := openRouterJSONNumber(record["cost"]); ok && !math.IsNaN(value) && !math.IsInf(value, 0) {
			accounting.Cost = &value
		}
		if detailsRaw, ok := record["cost_details"]; ok {
			accounting.CostDetails = decodeOpenRouterCostDetails(detailsRaw)
		}
		ApplyOpenRouterReportedCost(&usage, accounting)
	} else if allowDirectCostWithoutByok {
		// POST /api/v1/images may report `usage.cost` directly without `is_byok`.
		if value, ok := openRouterJSONNumber(record["cost"]); ok &&
			!math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 {
			usage.Cost.Total = value
			usage.Cost.TotalFromProvider = boolPtrTrue()
		}
	}
	return &usage
}

func decodeOpenRouterCostDetails(raw json.RawMessage) *OpenRouterCostDetails {
	record := openRouterJSONRecord(raw)
	if record == nil {
		return nil
	}
	details := &OpenRouterCostDetails{}
	if valueRaw, ok := record["upstream_inference_cost"]; ok {
		details.UpstreamInferenceCostPresent = true
		if strings.TrimSpace(string(valueRaw)) != "null" {
			if value, ok := openRouterJSONNumber(valueRaw); ok && !math.IsNaN(value) && !math.IsInf(value, 0) {
				details.UpstreamInferenceCost = &value
			} else {
				// A present non-null invalid value keeps the catalogue total rather than
				// falling back to the prompt/completion parts the way a null does.
				invalid := math.NaN()
				details.UpstreamInferenceCost = &invalid
			}
		}
	}
	if value, ok := openRouterJSONNumber(record["upstream_inference_prompt_cost"]); ok && !math.IsNaN(value) && !math.IsInf(value, 0) {
		details.UpstreamInferencePromptCost = &value
	}
	if value, ok := openRouterJSONNumber(record["upstream_inference_completions_cost"]); ok && !math.IsNaN(value) && !math.IsInf(value, 0) {
		details.UpstreamInferenceCompletionsCost = &value
	}
	if value, ok := openRouterJSONNumber(record["server_tool_cost"]); ok && !math.IsNaN(value) && !math.IsInf(value, 0) {
		details.ServerToolCost = &value
	}
	return details
}

// openRouterImagesHTTPError reads a failed response body like postJsonRequest's
// httpError: the message is "<label> returned <status>" and the raw body is
// carried for normalizeProviderError.
func openRouterImagesHTTPError(response *http.Response) *ProviderError {
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	_ = response.Body.Close()
	return &ProviderError{
		Status: response.StatusCode, Headers: response.Header.Clone(),
		Message: fmt.Sprintf("%s returned %d", openRouterImagesLabel, response.StatusCode),
		Body:    string(raw),
	}
}

func openRouterJSONRecord(raw json.RawMessage) map[string]json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &record); err != nil || record == nil {
		return nil
	}
	return record
}

func openRouterJSONArray(raw json.RawMessage) []json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil
	}
	var values []json.RawMessage
	if err := json.Unmarshal(trimmed, &values); err != nil {
		return nil
	}
	return values
}

func openRouterJSONString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var value string
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return "", false
	}
	return value, true
}

// openRouterJSONNumber decodes a JSON number the way JSON.parse does: overflow
// becomes +/-Infinity, while non-number members and syntax errors report false.
func openRouterJSONNumber(raw json.RawMessage) (float64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false
	}
	if trimmed[0] != '-' && (trimmed[0] < '0' || trimmed[0] > '9') {
		return 0, false
	}
	number, err := strconv.ParseFloat(string(trimmed), 64)
	if err != nil && !math.IsInf(number, 0) {
		return 0, false
	}
	return number, true
}

func openRouterJSONBool(raw json.RawMessage) (bool, bool) {
	switch strings.TrimSpace(string(raw)) {
	case "true":
		return true, true
	case "false":
		return false, true
	}
	return false, false
}

// OpenRouterImagesProvider builds the built-in OpenRouter image provider
// (upstream openrouterProvider's images map).
func OpenRouterImagesProvider() *ImagesProvider {
	return CreateImagesProvider(ImageProviderOptions{
		ID:   "openrouter",
		Name: "OpenRouter",
		Auth: ProviderAuth{
			APIKey: EnvApiKeyAuth("OpenRouter API key", []string{"OPENROUTER_API_KEY"}),
			OAuth:  OpenRouterOAuth(),
		},
		Models: GetBuiltinImageModels("openrouter"),
		ByAPI: map[string]ProviderImages{
			KnownImagesApiOpenRouter:     OpenRouterImages{},
			KnownImagesApiOpenRouterChat: OpenRouterChatImages{},
		},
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
