package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/dat267/pier/internal/boundedio"
)

const (
	systemOneLabel  = "System One API"
	cloudflareLabel = "Cloudflare Workers AI"
)

// systemOneResponseBodyLimit bounds a successful classifier document (D341).
const systemOneResponseBodyLimit = 1 << 20

// TypeSafeSystemOne implements the shared TypeSafe classifier protocol used by
// TypeSafe, OpenRouter, OpenCode and Vercel AI Gateway.
type TypeSafeSystemOne struct{}

// CloudflareWorkersAISystemOne implements the Workers AI /run envelope around
// the same System One request and answer protocol.
type CloudflareWorkersAISystemOne struct{}

type systemOneTransport struct {
	api                     Api
	label                   string
	path                    string
	cloudflareEnvelope      bool
	detectImageInput        func(*Model) string
	sendImageOptInByDefault bool
}

var (
	typeSafeSystemOneTransport = systemOneTransport{
		api: APITypeSafeSystemOne, label: systemOneLabel, path: "systemone",
		detectImageInput: typeSafeSystemOneImageInput, sendImageOptInByDefault: true,
	}
	cloudflareSystemOneTransport = systemOneTransport{
		api: APICloudflareWorkersAISystemOne, label: cloudflareLabel, path: "run",
		cloudflareEnvelope: true, detectImageInput: cloudflareSystemOneImageInput,
	}
)

func (TypeSafeSystemOne) Classify(model *Model, classifierContext ClassifierContext, options *ClassifierOptions) *ClassifierResult {
	return classifySystemOne(typeSafeSystemOneTransport, model, classifierContext, options)
}

func (CloudflareWorkersAISystemOne) Classify(model *Model, classifierContext ClassifierContext, options *ClassifierOptions) *ClassifierResult {
	return classifySystemOne(cloudflareSystemOneTransport, model, classifierContext, options)
}

func classifySystemOne(transport systemOneTransport, model *Model, classifierContext ClassifierContext, options *ClassifierOptions) (result *ClassifierResult) {
	if model.API != transport.api {
		return classifierErrorResult(model, fmt.Errorf("Unsupported classifier API: %s", model.API), options)
	}
	if options == nil {
		options = &ClassifierOptions{}
	}
	result = &ClassifierResult{
		API: model.API, Provider: model.Provider, Model: model.ID,
		Answers: map[string]ClassifierAnswer{}, StopReason: ClassifierStopStop,
		Timestamp: nowUnixMilli(),
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			result = classifierFail(result, JSRecoveredError(recovered), options)
		}
	}()
	if len(classifierContext.Images) > 0 && !slices.Contains(model.Input, "image") {
		return classifierFail(result, fmt.Errorf("%s does not support image input for %s", transport.label, model.ID), options)
	}
	imageInput := resolveSystemOneImageInput(model, transport.detectImageInput)
	requestBody, err := buildSystemOneRequest(model, classifierContext, transport.label, imageInput)
	if err != nil {
		return classifierFail(result, err, options)
	}
	payloadFields, err := wrapSystemOneRequest(model, requestBody, transport.cloudflareEnvelope)
	if err != nil {
		return classifierFail(result, err, options)
	}
	if options.APIKey == "" {
		return classifierFail(result, errors.New(noAPIKeyMessage(model.Provider)), options)
	}
	payload, err := payloadFields.marshal()
	if err != nil {
		return classifierFail(result, err, options)
	}
	if options.OnPayload != nil {
		if transformed := options.OnPayload(payload, model); transformed != nil {
			payload = transformed
		}
	}
	ctx := options.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	endpoint, err := relativeEndpointURL(model.BaseURL, transport.path)
	if err != nil {
		return classifierFail(result, err, options)
	}
	maxRetries := 2
	if options.MaxRetries != nil {
		maxRetries = *options.MaxRetries
	}
	response, err := RetryProviderRequest(ctx, func() (*http.Response, error) {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(payload)))
		if err != nil {
			return nil, err
		}
		request.Header.Set("Content-Type", "application/json")
		ApplyIdentityHeaders(request.Header, model, options.Identity)
		request.Header.Set("Authorization", "Bearer "+options.APIKey)
		for name, value := range model.Headers {
			request.Header.Set(name, value)
		}
		applyProviderHeaders(request.Header, systemOneRequestHeaders(model, classifierContext.Images, options, transport.sendImageOptInByDefault))
		response, err := doClassifierRequest(request, options.TimeoutMs, options.HTTPIdleTimeoutMs)
		if err != nil {
			return nil, err
		}
		reportResponse(options.OnResponse, response, model)
		if response.StatusCode >= 200 && response.StatusCode < 300 {
			return response, nil
		}
		responseBody, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		_ = response.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		return nil, &ProviderError{
			Status: response.StatusCode, Headers: response.Header.Clone(),
			Message: fmt.Sprintf("%s returned %d", transport.label, response.StatusCode), Body: string(responseBody),
		}
	}, &ProviderRetryOptions{MaxRetries: &maxRetries, MaxRetryDelayMS: options.MaxRetryDelayMs})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return classifierFail(result, err, options)
		}
		if timeout := classifierTimeout(ctx, err, options); timeout != nil {
			return classifierFail(result, timeout, options)
		}
		return classifierFail(result, fmt.Errorf("%s", FormatProviderError(NormalizeProviderError(err), transport.label+" error")), options)
	}
	defer func() { _ = response.Body.Close() }()
	responseBody, err := boundedio.ReadAll(response.Body, systemOneResponseBodyLimit)
	if err != nil {
		if timeout := classifierTimeout(ctx, err, options); timeout != nil {
			return classifierFail(result, timeout, options)
		}
		return classifierFail(result, err, options)
	}
	responseFields, err := parseSystemOneResponse(responseBody, transport)
	if err != nil {
		return classifierFail(result, err, options)
	}
	answersRaw, _ := responseFields.raw("answers")
	usageRaw, _ := responseFields.raw("usage")
	result.Usage = parseSystemOneUsage(usageRaw, model)
	// OpenRouter reports what it billed, which replaces the catalog estimate
	// (system-one-shared.ts: "if (isOpenRouterModel(model)) applyOpenRouterReportedCost").
	if result.Usage != nil && IsOpenRouterModel(model) {
		if accounting, ok := parseOpenRouterUsageAccounting(usageRaw); ok {
			ApplyOpenRouterReportedCost(result.Usage, accounting)
		}
	}
	// A response that carries an id reports it (system-one-shared.ts:
	// "if (typeof result.id === 'string' && result.id) output.responseId = result.id").
	if idRaw, ok := responseFields.raw("id"); ok {
		if id, isString := classifierString(idRaw); isString && id != "" {
			result.ResponseID = &id
		}
	}
	answers, order, err := parseSystemOneAnswers(answersRaw, classifierContext.Questions, transport.label)
	if err != nil {
		return classifierFail(result, err, options)
	}
	result.Answers, result.AnswerOrder = answers, order
	return result
}

func relativeEndpointURL(base, path string) (string, error) {
	parsed, err := url.Parse(strings.TrimRight(base, "/") + "/")
	if err != nil {
		return "", err
	}
	return parsed.ResolveReference(&url.URL{Path: path}).String(), nil
}

func wrapSystemOneRequest(model *Model, request *orderedJSONFields, cloudflareEnvelope bool) (*orderedJSONFields, error) {
	body := &orderedJSONFields{values: map[string]json.RawMessage{}}
	if err := body.setAny("model", model.ID); err != nil {
		return nil, err
	}
	if cloudflareEnvelope {
		input, err := request.marshal()
		if err != nil {
			return nil, err
		}
		body.set("input", input)
		return body, nil
	}
	for _, key := range request.keys {
		value, _ := request.raw(key)
		body.set(key, value)
	}
	return body, nil
}

func resolveSystemOneImageInput(model *Model, detect func(*Model) string) string {
	if model.Compat != nil && model.Compat.SystemOne != nil && model.Compat.SystemOne.ImageInput != nil {
		return *model.Compat.SystemOne.ImageInput
	}
	return detect(model)
}

func typeSafeSystemOneImageInput(model *Model) string {
	if model.Provider == "openrouter" || strings.Contains(model.BaseURL, "openrouter.ai") {
		return "state-image-urls"
	}
	return "assets"
}

func cloudflareSystemOneImageInput(model *Model) string {
	if strings.HasPrefix(model.ID, "@cf/cloudflare/clef") {
		return "images"
	}
	return "assets"
}

func systemOneRequestHeaders(model *Model, images []ImageContent, options *ClassifierOptions, sendImageOptInByDefault bool) ProviderHeaders {
	sendOptIn := sendImageOptInByDefault && model.Provider != "openrouter" && !strings.Contains(model.BaseURL, "openrouter.ai")
	if model.Compat != nil && model.Compat.SystemOne != nil && model.Compat.SystemOne.SendImageOptInHeader != nil {
		sendOptIn = *model.Compat.SystemOne.SendImageOptInHeader
	}
	if len(images) == 0 || !sendOptIn {
		return options.Headers
	}
	optIn := "true"
	headers := ProviderHeaders{"TypeSafe-Danger-Zone-Images": &optIn}
	maps.Copy(headers, options.Headers)
	return headers
}

func buildSystemOneRequest(model *Model, classifierContext ClassifierContext, label, imageInput string) (*orderedJSONFields, error) {
	state := classifierContext.State
	if len(state) == 0 {
		state = json.RawMessage("{}")
	}
	if !json.Valid(state) {
		return nil, fmt.Errorf("%s state must be valid JSON", label)
	}
	questions := &orderedJSONFields{values: map[string]json.RawMessage{}}
	for _, question := range classifierContext.Questions {
		wireType := question.Type
		var criteria any
		switch question.Type {
		case "choice":
			choices := &orderedJSONFields{values: map[string]json.RawMessage{}}
			for _, choice := range question.Choices {
				if err := choices.setAny(choice.Value, choice.Description); err != nil {
					return nil, err
				}
			}
			criteria = choices
		case "score":
			criteria = question.Levels
		case "bool":
			wireType = "noul"
			boolCriteria := &orderedJSONFields{values: map[string]json.RawMessage{}}
			if err := boolCriteria.setAny("true", question.BoolCriteria.True); err != nil {
				return nil, err
			}
			if err := boolCriteria.setAny("false", question.BoolCriteria.False); err != nil {
				return nil, err
			}
			criteria = boolCriteria
		default:
			return nil, fmt.Errorf("%s received invalid question type %q", label, question.Type)
		}
		questionFields := &orderedJSONFields{values: map[string]json.RawMessage{}}
		if err := questionFields.setAny("type", wireType); err != nil {
			return nil, err
		}
		if err := questionFields.setAny("instructions", question.Instructions); err != nil {
			return nil, err
		}
		if criteriaObject, ok := criteria.(*orderedJSONFields); ok {
			encoded, err := criteriaObject.marshal()
			if err != nil {
				return nil, err
			}
			questionFields.set("criteria", encoded)
		} else if err := questionFields.setAny("criteria", criteria); err != nil {
			return nil, err
		}
		encoded, err := questionFields.marshal()
		if err != nil {
			return nil, err
		}
		questions.set(question.Name, encoded)
	}
	request := &orderedJSONFields{values: map[string]json.RawMessage{}}
	request.set("state", state)
	questionJSON, err := questions.marshal()
	if err != nil {
		return nil, err
	}
	request.set("questions", questionJSON)
	if len(classifierContext.Images) > 0 {
		// pi v1.11.0 b5e9aa67f system-one-shared.ts: the image count limit is
		// per model (inputLimits.images.maxPerRequest), checked before sending
		// for every image form; a model without the field gets no local count check.
		if model.InputLimits != nil && model.InputLimits.Images != nil && model.InputLimits.Images.MaxPerRequest > 0 &&
			int64(len(classifierContext.Images)) > model.InputLimits.Images.MaxPerRequest {
			return nil, fmt.Errorf("%s accepts at most %d images for %s, got %d", label, model.InputLimits.Images.MaxPerRequest, model.ID, len(classifierContext.Images))
		}
		switch imageInput {
		case "images":
			dataURLs := make([]string, 0, len(classifierContext.Images))
			for _, image := range classifierContext.Images {
				if image.MimeType != "image/png" && image.MimeType != "image/jpeg" && image.MimeType != "image/webp" {
					return nil, fmt.Errorf("%s accepts PNG, JPEG, and WebP images for %s, got %s", label, model.ID, image.MimeType)
				}
				dataURLs = append(dataURLs, "data:"+image.MimeType+";base64,"+image.Data)
			}
			if err := request.setAny("images", dataURLs); err != nil {
				return nil, err
			}
		case "state-image-urls":
			parts := make([]json.RawMessage, 0, len(classifierContext.Images)+1)
			for _, image := range classifierContext.Images {
				imageURL := &orderedJSONFields{values: map[string]json.RawMessage{}}
				if err := imageURL.setAny("url", "data:"+image.MimeType+";base64,"+image.Data); err != nil {
					return nil, err
				}
				imageURLJSON, err := imageURL.marshal()
				if err != nil {
					return nil, err
				}
				part := &orderedJSONFields{values: map[string]json.RawMessage{}}
				if err := part.setAny("type", "image_url"); err != nil {
					return nil, err
				}
				part.set("image_url", imageURLJSON)
				partJSON, err := part.marshal()
				if err != nil {
					return nil, err
				}
				parts = append(parts, partJSON)
			}
			parts = append(parts, state)
			stateWithImages, err := MarshalJSON(parts)
			if err != nil {
				return nil, err
			}
			request.set("state", stateWithImages)
		default:
			assets := &orderedJSONFields{values: map[string]json.RawMessage{}}
			keys := make([]string, 0, len(classifierContext.Images))
			for index, image := range classifierContext.Images {
				var format string
				switch image.MimeType {
				case "image/png":
					format = "png"
				case "image/jpeg":
					format = "jpeg"
				default:
					return nil, fmt.Errorf("%s accepts PNG and JPEG images for %s, got %s", label, model.ID, image.MimeType)
				}
				name := fmt.Sprintf("<image-%d>", index+1)
				keys = append(keys, name)
				asset := &orderedJSONFields{values: map[string]json.RawMessage{}}
				if err := asset.setAny("type", "image"); err != nil {
					return nil, err
				}
				if err := asset.setAny("format", format); err != nil {
					return nil, err
				}
				if err := asset.setAny("data_base64", image.Data); err != nil {
					return nil, err
				}
				encoded, err := asset.marshal()
				if err != nil {
					return nil, err
				}
				assets.set(name, encoded)
			}
			assetJSON, err := assets.marshal()
			if err != nil {
				return nil, err
			}
			request.set("assets", assetJSON)
			stateWithImages, err := MarshalJSON(appendImageNames(keys, state))
			if err != nil {
				return nil, err
			}
			request.set("state", stateWithImages)
		}
	}
	return request, nil
}

func appendImageNames(names []string, state json.RawMessage) []any {
	result := make([]any, 0, len(names)+1)
	for _, name := range names {
		result = append(result, name)
	}
	result = append(result, state)
	return result
}

func parseSystemOneAnswers(raw json.RawMessage, questions []ClassifierQuestion, label string) (map[string]ClassifierAnswer, []string, error) {
	answersObject, err := decodeOrderedJSONFields(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("%s returned an unexpected response", label)
	}
	answers := make(map[string]ClassifierAnswer, len(questions))
	order := make([]string, 0, len(questions))
	for _, question := range questions {
		answerRaw, ok := answersObject.raw(question.Name)
		if !ok {
			return nil, nil, fmt.Errorf("%s did not return an answer for %s", label, question.Name)
		}
		answer, err := decodeOrderedJSONFields(answerRaw)
		if err != nil {
			return nil, nil, fmt.Errorf("%s did not return an answer for %s", label, question.Name)
		}
		typeRaw, _ := answer.raw("type")
		answerType, _ := classifierString(typeRaw)
		var parsed ClassifierAnswer
		switch question.Type {
		case "choice":
			if answerType != "choice" {
				return nil, nil, fmt.Errorf("%s did not return a choice answer for %s", label, question.Name)
			}
			parsed.Type = "choice"
			choiceRaw, _ := answer.raw("choice")
			if parsed.Choice, ok = classifierString(choiceRaw); !ok {
				return nil, nil, fmt.Errorf("%s did not return a choice answer for %s", label, question.Name)
			}
			probabilitiesRaw, _ := answer.raw("probabilities")
			probabilities, probabilityOrder, err := parseSystemOneProbabilities(probabilitiesRaw, question.Name, label)
			if err != nil {
				return nil, nil, err
			}
			parsed.Probabilities, parsed.ProbabilityOrder = probabilities, probabilityOrder
			confidence, err := systemOneNumber(answer, "confidence", "confidence for "+question.Name, label)
			if err != nil {
				return nil, nil, err
			}
			parsed.Confidence = &confidence
		case "score":
			if answerType != "score" {
				return nil, nil, fmt.Errorf("%s did not return a score answer for %s", label, question.Name)
			}
			parsed.Type = "score"
			score, err := systemOneNumber(answer, "score", "score for "+question.Name, label)
			if err != nil {
				return nil, nil, err
			}
			confidence, err := systemOneNumber(answer, "confidence", "confidence for "+question.Name, label)
			if err != nil {
				return nil, nil, err
			}
			parsed.Score, parsed.Confidence = &score, &confidence
		case "bool":
			if answerType != "noul" {
				return nil, nil, fmt.Errorf("%s did not return a bool answer for %s", label, question.Name)
			}
			parsed.Type = "bool"
			probability, err := systemOneNumber(answer, "noul", "probability for "+question.Name, label)
			if err != nil {
				return nil, nil, err
			}
			parsed.Probability = &probability
		default:
			return nil, nil, fmt.Errorf("%s received invalid question type %q", label, question.Type)
		}
		if _, exists := answers[question.Name]; !exists {
			order = appendJSObjectKey(order, question.Name)
		}
		answers[question.Name] = parsed
	}
	return answers, order, nil
}

func parseSystemOneProbabilities(raw json.RawMessage, question, label string) (map[string]float64, []string, error) {
	object, err := decodeOrderedJSONFields(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("%s returned invalid probabilities for %s", label, question)
	}
	probabilities := make(map[string]float64, len(object.keys))
	order := make([]string, 0, len(object.keys))
	for _, key := range object.keys {
		value, err := systemOneNumber(object, key, "probability for "+question+"."+key, label)
		if err != nil {
			return nil, nil, err
		}
		probabilities[key] = value
		order = appendJSObjectKey(order, key)
	}
	return probabilities, order, nil
}

func systemOneNumber(object *orderedJSONFields, key, field, label string) (float64, error) {
	raw, ok := object.raw(key)
	if !ok {
		return 0, fmt.Errorf("%s returned an invalid %s", label, field)
	}
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return 0, fmt.Errorf("%s returned an invalid %s", label, field)
	}
	number, ok := value.(float64)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, fmt.Errorf("%s returned an invalid %s", label, field)
	}
	return number, nil
}

func parseSystemOneUsage(raw json.RawMessage, model *Model) *Usage {
	var values map[string]json.RawMessage
	if json.Unmarshal(raw, &values) != nil || values == nil {
		return nil
	}
	if _, hasInput := values["input_tokens"]; !hasInput {
		if _, hasOutput := values["output_tokens"]; !hasOutput {
			return nil
		}
	}
	return classifierUsage(values, model)
}
