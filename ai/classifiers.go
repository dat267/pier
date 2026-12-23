package ai

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"
)

// ClassifierQuestion is one named structured classification request. Exactly
// one criteria arm is used by each question type (upstream types.ts).
type ClassifierQuestion struct {
	Name         string
	Type         string
	Instructions string
	Choices      []ClassifierChoice
	Levels       []string
	BoolCriteria ClassifierBoolCriteria
}

// ClassifierChoice is one choice value and its optional description.
type ClassifierChoice struct {
	Value       string
	Description string
}

// ClassifierBoolCriteria explains the true and false outcomes.
type ClassifierBoolCriteria struct {
	True  string
	False string
}

// ClassifierContext contains the JSON state, optional images, and ordered
// questions to classify. State is raw JSON so callers can preserve object-key
// order when reproducing JavaScript JSON.stringify behavior.
type ClassifierContext struct {
	State     json.RawMessage
	Images    []ImageContent
	Questions []ClassifierQuestion
}

// ClassifierOptions are the request options shared by classifier APIs.
type ClassifierOptions struct {
	StreamOptions
}

// ClassifierAnswer is one parsed answer. Fields irrelevant to Type are omitted.
type ClassifierAnswer struct {
	Type             string             `json:"type"`
	Choice           string             `json:"choice,omitempty"`
	Probabilities    map[string]float64 `json:"probabilities,omitempty"`
	ProbabilityOrder []string           `json:"-"`
	Confidence       *float64           `json:"confidence,omitempty"`
	Score            *float64           `json:"score,omitempty"`
	Probability      *float64           `json:"probability,omitempty"`
}

// MarshalJSON preserves the question-specific field order used by pi.
func (answer ClassifierAnswer) MarshalJSON() ([]byte, error) {
	values := map[string]any{"type": answer.Type}
	keys := []string{"type"}
	switch answer.Type {
	case "choice":
		values["choice"] = answer.Choice
		keys = append(keys, "choice")
		probabilities := answer.Probabilities
		if probabilities == nil {
			probabilities = map[string]float64{}
		}
		values["probabilities"] = orderedClassifierValues(probabilities, answer.ProbabilityOrder)
		keys = append(keys, "probabilities")
		if answer.Confidence != nil {
			values["confidence"] = *answer.Confidence
			keys = append(keys, "confidence")
		}
	case "score":
		if answer.Score != nil {
			values["score"] = *answer.Score
			keys = append(keys, "score")
		}
		if answer.Confidence != nil {
			values["confidence"] = *answer.Confidence
			keys = append(keys, "confidence")
		}
	case "bool":
		if answer.Probability != nil {
			values["probability"] = *answer.Probability
			keys = append(keys, "probability")
		}
	}
	return orderedMapFromValues(keys, values).MarshalJSON()
}

// orderedClassifierValues shares the JavaScript key-order rules for both record types.
func orderedClassifierValues[V float64 | ClassifierAnswer](values map[string]V, order []string) *orderedMap {
	keys := append([]string(nil), order...)
	var extras []string
	for key := range values {
		if !slices.Contains(keys, key) {
			extras = append(extras, key)
		}
	}
	slices.Sort(extras)
	for _, key := range extras {
		keys = appendJSObjectKey(keys, key)
	}
	orderedValues := make(map[string]any, len(values))
	for key, value := range values {
		orderedValues[key] = value
	}
	return orderedMapFromValues(keys, orderedValues)
}

// ClassifierResult is the non-rejecting result of a classifier request.
type ClassifierResult struct {
	API         string                      `json:"api"`
	Provider    ProviderId                  `json:"provider"`
	Model       string                      `json:"model"`
	Answers     map[string]ClassifierAnswer `json:"answers"`
	AnswerOrder []string                    `json:"-"`
	Usage       *Usage                      `json:"usage,omitempty"`
	// ResponseID is the provider's response identifier when it reports one.
	ResponseID   *string `json:"responseId,omitempty"`
	StopReason   string  `json:"stopReason"`
	ErrorMessage *string `json:"errorMessage,omitempty"`
	Timestamp    int64   `json:"timestamp"`
}

// MarshalJSON retains upstream insertion order, including fields appended to
// results after their initial construction.
func (result ClassifierResult) MarshalJSON() ([]byte, error) {
	values := map[string]any{
		"api": result.API, "provider": result.Provider, "model": result.Model,
		"answers":    orderedClassifierValues(result.Answers, result.AnswerOrder),
		"stopReason": result.StopReason, "timestamp": result.Timestamp,
	}
	keys := []string{"api", "provider", "model", "answers", "stopReason", "timestamp"}
	// responseId precedes usage: the reference assigns it before the usage that
	// follows its object literal, so JSON.stringify writes it first.
	if result.ResponseID != nil {
		values["responseId"] = *result.ResponseID
		keys = append(keys, "responseId")
	}
	if result.Usage != nil {
		values["usage"] = result.Usage
		keys = append(keys, "usage")
	}
	if result.ErrorMessage != nil {
		values["errorMessage"] = *result.ErrorMessage
		keys = append(keys, "errorMessage")
	}
	return orderedMapFromValues(keys, values).MarshalJSON()
}

// ClassifierStopReason labels a classifier result.
type ClassifierStopReason = string

const (
	ClassifierStopStop    ClassifierStopReason = "stop"
	ClassifierStopError   ClassifierStopReason = "error"
	ClassifierStopAborted ClassifierStopReason = "aborted"
)

// ProviderClassifier is the uniform structured-classification API contract.
type ProviderClassifier interface {
	Classify(model *Model, context ClassifierContext, options *ClassifierOptions) *ClassifierResult
}

func classifierErrorResult(model *Model, err error, options *ClassifierOptions) *ClassifierResult {
	if model == nil {
		model = &Model{}
	}
	message := "unknown classifier error"
	if err != nil {
		message = err.Error()
	}
	stopReason := ClassifierStopError
	if options != nil && options.Ctx != nil && options.Ctx.Err() != nil {
		stopReason = ClassifierStopAborted
	}
	return &ClassifierResult{
		API: model.API, Provider: model.Provider, Model: model.ID,
		Answers: map[string]ClassifierAnswer{}, StopReason: stopReason,
		ErrorMessage: &message, Timestamp: time.Now().UnixMilli(),
	}
}

// ClassifierErrorResult wraps err in the canonical classifier failure result
// (upstream model-operations.ts classifierErrorResult). Coding callers use it
// when auth or provider resolution fails before dispatch.
func ClassifierErrorResult(model *Model, err error, options *ClassifierOptions) *ClassifierResult {
	return classifierErrorResult(model, err, options)
}

type registeredClassifierAPIProvider struct {
	implementation ProviderClassifier
	sourceID       string
}

var (
	classifierAPIRegistryMu sync.RWMutex
	classifierAPIRegistry   = map[Api]registeredClassifierAPIProvider{}
)

// registerClassifierAPIImplementation wraps a classifier implementation so it
// rejects a model of another api, matching upstream wrapClassify.
func registerClassifierAPIImplementation(api Api, implementation ProviderClassifier) ProviderClassifier {
	return funcClassifier{api: api, inner: implementation}
}

type funcClassifier struct {
	api   Api
	inner ProviderClassifier
}

func (c funcClassifier) Classify(model *Model, context ClassifierContext, options *ClassifierOptions) *ClassifierResult {
	if model == nil || model.API != c.api {
		actual := ""
		if model != nil {
			actual = model.API
		}
		return classifierErrorResult(model, fmt.Errorf("Mismatched api: %s expected %s", actual, c.api), options)
	}
	return c.inner.Classify(model, context, options)
}

// RegisterClassifierAPIProvider registers a classifier implementation
// (upstream classifier-api-registry.ts registerClassifierApiProvider).
func RegisterClassifierAPIProvider(api Api, implementation ProviderClassifier, sourceID string) {
	if implementation == nil {
		return
	}
	classifierAPIRegistryMu.Lock()
	classifierAPIRegistry[api] = registeredClassifierAPIProvider{
		implementation: registerClassifierAPIImplementation(api, implementation), sourceID: sourceID,
	}
	classifierAPIRegistryMu.Unlock()
}

// GetClassifierAPIProvider returns the registered implementation for an api.
func GetClassifierAPIProvider(api Api) ProviderClassifier {
	classifierAPIRegistryMu.RLock()
	defer classifierAPIRegistryMu.RUnlock()
	entry, ok := classifierAPIRegistry[api]
	if !ok {
		return nil
	}
	return entry.implementation
}

// UnregisterClassifierAPIProviders removes every implementation registered
// with a source id.
func UnregisterClassifierAPIProviders(sourceID string) {
	classifierAPIRegistryMu.Lock()
	for api, entry := range classifierAPIRegistry {
		if entry.sourceID == sourceID {
			delete(classifierAPIRegistry, api)
		}
	}
	classifierAPIRegistryMu.Unlock()
}

// RegisterBuiltInClassifierAPIProviders installs the ported built-in
// classifier APIs. llama-cpp-classify and pi-decision are unported; a model on
// those APIs is reported as having no implementation.
func RegisterBuiltInClassifierAPIProviders() {
	builtins := map[Api]ProviderClassifier{
		APITypeSafeSystemOne:            TypeSafeSystemOne{},
		APICloudflareWorkersAISystemOne: CloudflareWorkersAISystemOne{},
		APIOpenAIDecisions:              OpenAIDecisions{},
	}
	// Register through the locked path without clobbering explicit registrations.
	classifierAPIRegistryMu.Lock()
	for api, implementation := range builtins {
		if _, exists := classifierAPIRegistry[api]; exists {
			continue
		}
		classifierAPIRegistry[api] = registeredClassifierAPIProvider{
			implementation: registerClassifierAPIImplementation(api, implementation),
		}
	}
	classifierAPIRegistryMu.Unlock()
}

func init() { RegisterBuiltInClassifierAPIProviders() }
