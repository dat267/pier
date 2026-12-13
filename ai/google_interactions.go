package ai

// Port of api/google-interactions.ts (pi v1.10.0 e456b5e5d): the Google
// Interactions API on the Google AI Ultra plan,
// `POST <baseUrl>/interactions:createPerUserQuota` with the OAuth access token
// in the Authorization header (set by the provider's auth).
//
// Stateless use only: every request sends `store: false` and the full
// conversation as typed steps (user_input, thought, function_call,
// function_result, model_output).

import (
	"encoding/json"
	"strings"
)

// GoogleInteractionsOptions are the request options for the Google
// Interactions API (upstream GoogleInteractionsOptions).
type GoogleInteractionsOptions struct {
	StreamOptions
	// ToolChoice is sent as generation_config.tool_choice; nil omits it.
	ToolChoice *string
	// ThinkingLevel is sent as generation_config.thinking_level; nil means the
	// model default.
	ThinkingLevel *ResolvedGoogleThinkingLevel
}

// GoogleInteractionsContent is a text or image content part.
type GoogleInteractionsContent struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
	Data     string `json:"data,omitempty"`
}

// GoogleInteractionsStep is one typed conversation step.
type GoogleInteractionsStep struct {
	Type      string                      `json:"type"`
	Content   []GoogleInteractionsContent `json:"content,omitempty"`
	Signature string                      `json:"signature,omitempty"`
	Summary   []GoogleInteractionsContent `json:"summary,omitempty"`
	ID        string                      `json:"id,omitempty"`
	// CallID precedes Name so function_result reads call_id, name while
	// function_call reads id, name (the omitted fields keep both orders).
	CallID    string          `json:"call_id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

// GoogleInteractionsTool is a function tool declaration.
type GoogleInteractionsTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// GoogleInteractionsGenerationConfig is the request's generation_config.
type GoogleInteractionsGenerationConfig struct {
	ThinkingLevel     string `json:"thinking_level,omitempty"`
	ThinkingSummaries string `json:"thinking_summaries,omitempty"`
	MaxOutputTokens   *int   `json:"max_output_tokens,omitempty"`
	ToolChoice        string `json:"tool_choice,omitempty"`
}

// GoogleInteractionsRequest is the interactions:createPerUserQuota body
// (upstream InteractionRequest).
type GoogleInteractionsRequest struct {
	Model             string                              `json:"model"`
	Store             bool                                `json:"store"`
	Stream            bool                                `json:"stream"`
	SystemInstruction string                              `json:"system_instruction,omitempty"`
	Tools             []GoogleInteractionsTool            `json:"tools,omitempty"`
	GenerationConfig  *GoogleInteractionsGenerationConfig `json:"generation_config,omitempty"`
	Input             []GoogleInteractionsStep            `json:"input"`
}

// googleInteractionsSkipThoughtSignature is the signature value Google
// documents for replaying function calls the model did not sign.
const googleInteractionsSkipThoughtSignature = "skip_thought_signature_validator"

// BuildGoogleInteractionsRequest builds the request for a context (upstream
// buildRequest).
func BuildGoogleInteractionsRequest(model *Model, context TranscriptContext, options *GoogleInteractionsOptions) GoogleInteractionsRequest {
	normalized := CollapseSystemMessages(context)
	systemMessage := GetInitialSystemMessage(normalized.Messages)
	systemInstruction := ""
	if systemMessage != nil {
		systemInstruction = GetSystemMessageText(systemMessage)
	}
	tools := GetCurrentTools(normalized.Messages)

	var generationConfig *GoogleInteractionsGenerationConfig
	ensureConfig := func() *GoogleInteractionsGenerationConfig {
		if generationConfig == nil {
			generationConfig = &GoogleInteractionsGenerationConfig{}
		}
		return generationConfig
	}
	if options != nil && options.ThinkingLevel != nil {
		config := ensureConfig()
		config.ThinkingLevel = string(*options.ThinkingLevel)
		config.ThinkingSummaries = "auto"
	}
	if options != nil && options.MaxTokens != nil {
		ensureConfig().MaxOutputTokens = options.MaxTokens
	}
	if len(tools) > 0 && options != nil && options.ToolChoice != nil {
		ensureConfig().ToolChoice = *options.ToolChoice
	}

	request := GoogleInteractionsRequest{
		Model:             model.ID,
		Store:             false,
		Stream:            true,
		SystemInstruction: systemInstruction,
		Input:             convertGoogleInteractionsMessages(model, normalized),
	}
	if len(tools) > 0 {
		request.Tools = make([]GoogleInteractionsTool, 0, len(tools))
		for _, tool := range tools {
			request.Tools = append(request.Tools, GoogleInteractionsTool{
				Type: "function", Name: tool.Name, Description: tool.Description,
				Parameters: GetJSONSchemaToolParameters(tool, false),
			})
		}
	}
	request.GenerationConfig = generationConfig
	return request
}

// convertGoogleInteractionsMessages converts the transcript to Interactions
// steps. Signed thought steps are kept only for the same model (upstream
// convertMessages).
func convertGoogleInteractionsMessages(model *Model, context TranscriptContext) []GoogleInteractionsStep {
	messages := TransformMessages(WithoutInitialSystemMessage(context.Messages), model, nil)
	steps := []GoogleInteractionsStep{}
	for _, message := range messages {
		switch typed := message.(type) {
		case *UserMessage:
			content := []GoogleInteractionsContent{}
			if typed.Content.String() {
				content = append(content, GoogleInteractionsContent{Type: "text", Text: typed.Content.Text})
			} else {
				for _, block := range typed.Content.Blocks {
					switch item := block.(type) {
					case TextContent:
						content = append(content, googleInteractionsContent(item))
					case ImageContent:
						content = append(content, googleInteractionsContent(item))
					}
				}
			}
			if len(content) > 0 {
				steps = append(steps, GoogleInteractionsStep{Type: "user_input", Content: content})
			}
		case *AssistantMessage:
			// TransformMessages already dropped thinking and tool-call
			// signatures from other models.
			signed := false
			for _, block := range typed.Content {
				switch item := block.(type) {
				case ThinkingContent:
					if item.ThinkingSignature != nil && *item.ThinkingSignature != "" {
						signed = true
					}
					step := GoogleInteractionsStep{Type: "thought"}
					if item.ThinkingSignature != nil && *item.ThinkingSignature != "" {
						step.Signature = *item.ThinkingSignature
					}
					if item.Thinking != "" && !JSTrimIsEmpty(item.Thinking) {
						step.Summary = []GoogleInteractionsContent{{Type: "text", Text: item.Thinking}}
					}
					steps = append(steps, step)
				case TextContent:
					if item.Text == "" {
						continue
					}
					text := GoogleInteractionsContent{Type: "text", Text: item.Text}
					if len(steps) > 0 && steps[len(steps)-1].Type == "model_output" {
						steps[len(steps)-1].Content = append(steps[len(steps)-1].Content, text)
					} else {
						steps = append(steps, GoogleInteractionsStep{Type: "model_output", Content: []GoogleInteractionsContent{text}})
					}
				case ToolCall:
					// Gemini rejects function calls of the current turn without
					// a signed thought step before them, e.g. after switching
					// from another model mid tool loop. Google's sentinel skips
					// the check.
					if !signed {
						steps = append(steps, GoogleInteractionsStep{Type: "thought", Signature: googleInteractionsSkipThoughtSignature})
						signed = true
					}
					arguments := item.Arguments
					if len(arguments) == 0 {
						arguments = json.RawMessage("{}")
					}
					steps = append(steps, GoogleInteractionsStep{
						Type: "function_call", ID: item.ID, Name: item.Name, Arguments: arguments,
					})
				}
			}
		case *ToolResultMessage:
			// TransformMessages already replaced images when the model does
			// not support them.
			var images []GoogleInteractionsContent
			var texts []string
			for _, block := range typed.Content {
				switch item := block.(type) {
				case TextContent:
					texts = append(texts, item.Text)
				case ImageContent:
					images = append(images, googleInteractionsContent(item))
				}
			}
			text := strings.Join(texts, "\n")
			var result json.RawMessage
			if len(images) > 0 {
				parts := []GoogleInteractionsContent{}
				if text != "" {
					parts = append(parts, GoogleInteractionsContent{Type: "text", Text: text})
				}
				parts = append(parts, images...)
				result, _ = MarshalJSON(parts)
			} else {
				result, _ = MarshalJSON(text)
			}
			steps = append(steps, GoogleInteractionsStep{
				Type: "function_result", CallID: typed.ToolCallID, Name: typed.ToolName,
				Result: result, IsError: typed.IsError,
			})
		}
	}
	return steps
}

func googleInteractionsContent(content any) GoogleInteractionsContent {
	switch typed := content.(type) {
	case TextContent:
		return GoogleInteractionsContent{Type: "text", Text: typed.Text}
	case ImageContent:
		return GoogleInteractionsContent{Type: "image", MimeType: typed.MimeType, Data: typed.Data}
	}
	return GoogleInteractionsContent{}
}
