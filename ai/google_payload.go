package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// googleSDKPayload is the pre-serialization parameter object exposed by pi's
// Google hooks, not the REST body. Reference: pi v1.4.0 (4a080252),
// api/google-generative-ai.ts and api/google-vertex.ts buildParams.
func googleSDKPayload(model *Model, params *GoogleGenerateContentParams) ([]byte, error) {
	var config orderedJSONFields
	set := config.setAny
	if generation := params.GenerationConfig; generation != nil {
		if generation.Temperature != nil {
			if err := set("temperature", generation.Temperature); err != nil {
				return nil, err
			}
		}
		if generation.MaxOutputTokens != nil {
			if err := set("maxOutputTokens", generation.MaxOutputTokens); err != nil {
				return nil, err
			}
		}
	}
	if params.SystemInstruction != nil && len(params.SystemInstruction.Parts) > 0 {
		if err := set("systemInstruction", params.SystemInstruction.Parts[0].Text); err != nil {
			return nil, err
		}
	}
	if len(params.Tools) > 0 {
		if err := set("tools", params.Tools); err != nil {
			return nil, err
		}
	}
	if params.ToolConfig != nil {
		if err := set("toolConfig", params.ToolConfig); err != nil {
			return nil, err
		}
	}
	// pi turns Gemini's automatic continuation off explicitly, so a per-request
	// token limit reports "length" instead of resuming (google-generative-ai.ts
	// and google-vertex.ts, v1.6.0). The hook payload carries it; the SDK drops it
	// when it serializes the REST body.
	if err := set("automaticContinuation", false); err != nil {
		return nil, err
	}
	if generation := params.GenerationConfig; generation != nil && generation.ThinkingConfig != nil {
		if err := set("thinkingConfig", generation.ThinkingConfig); err != nil {
			return nil, err
		}
	}
	encodedConfig, err := config.marshal()
	if err != nil {
		return nil, err
	}
	type content struct {
		Role  *string         `json:"role,omitempty"`
		Parts []googleSDKPart `json:"parts"`
	}
	contents := make([]content, len(params.Contents))
	for i, original := range params.Contents {
		parts := make([]googleSDKPart, len(original.Parts))
		for j, part := range original.Parts {
			parts[j] = googleSDKPart(part)
		}
		contents[i] = content{Role: original.wireRole(), Parts: parts}
	}
	var payload orderedJSONFields
	if err := payload.setAny("model", model.ID); err != nil {
		return nil, err
	}
	if err := payload.setAny("contents", contents); err != nil {
		return nil, err
	}
	payload.set("config", encodedConfig)
	return payload.marshal()
}

type googleSDKPart GooglePart

func (p googleSDKPart) MarshalJSON() ([]byte, error) {
	if p.Thought != nil {
		return MarshalJSON(struct {
			Thought          *bool   `json:"thought"`
			Text             string  `json:"text"`
			ThoughtSignature *string `json:"thoughtSignature,omitempty"`
		}{p.Thought, p.Text, p.ThoughtSignature})
	}
	return MarshalJSON(GooglePart(p))
}

// googleVertexOnlyReplacements are the config members the Developer API
// serializer rejects before it reaches modelArmorConfig (SDK
// generateContentConfigToMldev; imageConfig sits between the two). `labels` is
// not one of them since SDK 2.32 (v1.6.0): the Developer API accepts it.
var googleVertexOnlyReplacements = []string{"routingConfig", "modelSelectionConfig", "audioTimestamp"}

const (
	// googleModelArmorReplacement and googleGenerationOutputReplacement are the
	// last two members the Developer serializer rejects, in that order (SDK
	// generateContentConfigToMldev).
	googleModelArmorReplacement       = "modelArmorConfig"
	googleGenerationOutputReplacement = "generationOutputConfig"
	// googleCivicAnswersReplacement and googleStoreReplacement are the two
	// members the Vertex serializer rejects, in that order (SDK
	// generateContentConfigToVertex): both are Developer-API-only.
	googleCivicAnswersReplacement = "enableEnhancedCivicAnswers"
	googleStoreReplacement        = "store"
)

func googleReplacementError(key string, api Api) error {
	if api == APIGoogleGenerativeAI {
		return fmt.Errorf("%s parameter is only supported in Gemini Enterprise Agent Platform mode, not in Gemini Developer API mode.", key)
	}
	return fmt.Errorf("%s parameter is only supported in Gemini Developer API mode, not in Gemini Enterprise Agent Platform mode.", key)
}

// googleValidateReplacements reproduces the SDK's per-API config validation,
// which rejects members the other API supports. The hook has already run by
// the time the SDK serializes, so these surface before any request is sent.
func googleValidateReplacements(config map[string]json.RawMessage, api Api) error {
	if api == APIGoogleGenerativeAI {
		for _, key := range googleVertexOnlyReplacements {
			if _, ok := config[key]; ok {
				return googleReplacementError(key, api)
			}
		}
		if raw, ok := config["imageConfig"]; ok && strings.TrimSpace(string(raw)) != "null" {
			if _, err := googleDeveloperImageConfig(raw); err != nil {
				return err
			}
		}
		if _, ok := config[googleModelArmorReplacement]; ok {
			return googleReplacementError(googleModelArmorReplacement, api)
		}
		if _, ok := config[googleGenerationOutputReplacement]; ok {
			return googleReplacementError(googleGenerationOutputReplacement, api)
		}
		return nil
	}
	if _, ok := config[googleCivicAnswersReplacement]; ok {
		return googleReplacementError(googleCivicAnswersReplacement, api)
	}
	if _, ok := config[googleStoreReplacement]; ok {
		return googleReplacementError(googleStoreReplacement, api)
	}
	return nil
}

// googleDeveloperImageConfig maps a replacement imageConfig the way the
// Developer API serializer does: only aspectRatio and imageSize survive, and
// the Vertex-only members are rejected when present.
func googleDeveloperImageConfig(raw json.RawMessage) (json.RawMessage, error) {
	source, err := decodeOrderedJSONFields(raw)
	if err != nil {
		// The SDK reads each member with getValueByPath, which returns undefined
		// for a non-object, so an array, string, number or boolean has no members
		// to copy and nothing to reject (D662). Only a JSON object can carry a
		// Vertex-only member, so anything else serializes as no config.
		var probe any
		if json.Unmarshal(raw, &probe) != nil {
			return nil, err
		}
		return (&orderedJSONFields{}).marshal()
	}
	var config orderedJSONFields
	for _, key := range []string{"aspectRatio", "imageSize"} {
		if value, ok := source.raw(key); ok && strings.TrimSpace(string(value)) != "null" {
			config.set(key, value)
		}
	}
	for _, key := range []string{"personGeneration", "outputMimeType", "outputCompressionQuality", "imageOutputOptions", "prominentPeople"} {
		if _, ok := source.raw(key); ok {
			return nil, googleReplacementError(key, APIGoogleGenerativeAI)
		}
	}
	return config.marshal()
}

// googleSDKRequest applies a hook's SDK-shaped replacement before the REST
// serializer. Generation controls use the SDK's field order, not hook order.
func googleSystemInstructionForSDK(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, `"`) {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, err
		}
		return (GoogleContent{Role: "user", Parts: []GooglePart{{Text: text}}}).MarshalJSON()
	}
	if googleSDKIsContent(raw) {
		content, err := googleSDKDecodeContent(raw)
		if err != nil {
			return nil, err
		}
		return content.MarshalJSON()
	}
	var parts []GooglePart
	if strings.HasPrefix(trimmed, "[") {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
		if len(items) == 0 {
			return nil, errors.New("PartListUnion is required")
		}
		for _, item := range items {
			part, err := googleSDKDecodePart(item)
			if err != nil {
				return nil, err
			}
			parts = append(parts, part)
		}
	} else {
		part, err := googleSDKDecodePart(raw)
		if err != nil {
			return nil, err
		}
		parts = []GooglePart{part}
	}
	return (GoogleContent{Role: "user", Parts: parts}).MarshalJSON()
}

func googleSDKIsContent(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(trimmed, "{") {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	parts, ok := fields["parts"]
	return ok && strings.HasPrefix(strings.TrimSpace(string(parts)), "[")
}

func googleSDKIsFunctionPart(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(trimmed, "{") {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	_, call := fields["functionCall"]
	_, response := fields["functionResponse"]
	return call || response
}

func googleSDKDecodeContent(raw json.RawMessage) (GoogleContent, error) {
	var content GoogleContent
	if err := json.Unmarshal(raw, &content); err != nil {
		return GoogleContent{}, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) == nil {
		if role, ok := fields["role"]; ok && !googleIsNullRaw(role) {
			content.rolePresent = true
		}
	}
	return content, nil
}

func googleSDKDecodePart(raw json.RawMessage) (GooglePart, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || strings.HasPrefix(trimmed, "n") {
		return GooglePart{}, errors.New("PartUnion is required")
	}
	switch trimmed[0] {
	case '"':
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return GooglePart{}, err
		}
		return GooglePart{Text: text}, nil
	case '{':
		var part GooglePart
		if err := json.Unmarshal(raw, &part); err != nil {
			return GooglePart{}, err
		}
		return part, nil
	case 't', 'f':
		return GooglePart{}, errors.New("Unsupported part type: boolean")
	default:
		return GooglePart{}, errors.New("Unsupported part type: number")
	}
}

func googleSDKContentsFromJSON(raw json.RawMessage) ([]GoogleContent, error) {
	trimmed := strings.TrimSpace(string(raw))
	if raw == nil || trimmed == "" || trimmed == "null" || trimmed == "[]" {
		return nil, errors.New("contents are required")
	}
	const wrapFunctionPart = "To specify functionCall or functionResponse parts, please wrap them in a Content object, specifying the role for them"
	if !strings.HasPrefix(trimmed, "[") {
		if googleSDKIsFunctionPart(raw) {
			return nil, errors.New(wrapFunctionPart)
		}
		if googleSDKIsContent(raw) {
			content, err := googleSDKDecodeContent(raw)
			if err != nil {
				return nil, err
			}
			return []GoogleContent{content}, nil
		}
		part, err := googleSDKDecodePart(raw)
		if err != nil {
			return nil, err
		}
		return []GoogleContent{{Role: "user", Parts: []GooglePart{part}}}, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, errors.New("contents are required")
	}
	isContentArray := googleSDKIsContent(items[0])
	var result []GoogleContent
	var accumulated []GooglePart
	for _, item := range items {
		isContent := googleSDKIsContent(item)
		if isContent != isContentArray {
			return nil, errors.New("Mixing Content and Parts is not supported, please group the parts into a the appropriate Content objects and specify the roles for them")
		}
		if isContent {
			content, err := googleSDKDecodeContent(item)
			if err != nil {
				return nil, err
			}
			result = append(result, content)
			continue
		}
		if googleSDKIsFunctionPart(item) {
			return nil, errors.New(wrapFunctionPart)
		}
		part, err := googleSDKDecodePart(item)
		if err != nil {
			return nil, err
		}
		accumulated = append(accumulated, part)
	}
	if !isContentArray {
		result = append(result, GoogleContent{Role: "user", Parts: accumulated})
	}
	return result, nil
}

func googleDeveloperSafetySettings(raw json.RawMessage) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(trimmed, "[") {
		return raw, nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return raw, nil
	}
	transformed := make([]json.RawMessage, len(items))
	for index, item := range items {
		source, err := decodeOrderedJSONFields(item)
		if err != nil {
			transformed[index] = json.RawMessage(`{}`)
			continue
		}
		var setting orderedJSONFields
		if value, ok := source.raw("category"); ok && !googleIsNullRaw(value) {
			setting.set("category", value)
		}
		if _, ok := source.raw("method"); ok {
			return nil, errors.New("method parameter is only supported in Gemini Enterprise Agent Platform mode, not in Gemini Developer API mode.")
		}
		if value, ok := source.raw("threshold"); ok && !googleIsNullRaw(value) {
			setting.set("threshold", value)
		}
		encoded, err := setting.marshal()
		if err != nil {
			return nil, err
		}
		transformed[index] = encoded
	}
	return MarshalJSON(transformed)
}

func googleDeveloperFunctionCallingConfig(raw json.RawMessage) (json.RawMessage, error) {
	source, err := decodeOrderedJSONFields(raw)
	if err != nil {
		return []byte("{}"), nil
	}
	var config orderedJSONFields
	if value, ok := source.raw("allowedFunctionNames"); ok && !googleIsNullRaw(value) {
		config.set("allowedFunctionNames", value)
	}
	if value, ok := source.raw("mode"); ok && !googleIsNullRaw(value) {
		config.set("mode", value)
	}
	if _, ok := source.raw("streamFunctionCallArguments"); ok {
		return nil, errors.New("streamFunctionCallArguments parameter is only supported in Gemini Enterprise Agent Platform mode, not in Gemini Developer API mode.")
	}
	return config.marshal()
}

func googleToolConfigForSDK(raw json.RawMessage, api Api) (json.RawMessage, error) {
	source, err := decodeOrderedJSONFields(raw)
	if err != nil {
		return []byte("{}"), nil
	}
	var config orderedJSONFields
	if value, ok := source.raw("functionCallingConfig"); ok && !googleIsNullRaw(value) {
		if api == APIGoogleGenerativeAI {
			value, err = googleDeveloperFunctionCallingConfig(value)
			if err != nil {
				return nil, err
			}
		}
		config.set("functionCallingConfig", value)
	}
	if value, ok := source.raw("retrievalConfig"); ok && !googleIsNullRaw(value) {
		config.set("retrievalConfig", value)
	}
	if values, ok := source.raw("includeServerSideToolInvocations"); ok {
		if api == APIGoogleVertex {
			return nil, errors.New("includeServerSideToolInvocations parameter is only supported in Gemini Developer API mode, not in Gemini Enterprise Agent Platform mode.")
		}
		if !googleIsNullRaw(values) {
			config.set("includeServerSideToolInvocations", values)
		}
	}
	return config.marshal()
}

func googleSDKRequest(raw json.RawMessage, api Api) (string, []byte, error) {
	var payload struct {
		Model    string                     `json:"model"`
		Contents json.RawMessage            `json:"contents"`
		Config   map[string]json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", nil, err
	}
	if payload.Model == "" {
		return "", nil, errors.New("model is required")
	}
	if err := googleValidateReplacements(payload.Config, api); err != nil {
		return "", nil, err
	}
	contentsList, err := googleSDKContentsFromJSON(payload.Contents)
	if err != nil {
		return "", nil, err
	}
	params := &GoogleGenerateContentParams{Contents: contentsList}
	var encoded []byte
	if api == APIGoogleGenerativeAI {
		encoded, err = marshalGoogleDeveloperRequest(params)
	} else {
		encoded, err = marshalGoogleVertexRequest(params)
	}
	if err != nil {
		return "", nil, err
	}
	contents, err := decodeOrderedJSONFields(encoded)
	if err != nil {
		return "", nil, err
	}
	var body orderedJSONFields
	body.set("contents", contents.values["contents"])
	if value, ok := payload.Config["serviceTier"]; ok && strings.TrimSpace(string(value)) != "null" {
		body.set("serviceTier", value)
	}
	if system, ok := payload.Config["systemInstruction"]; ok && strings.TrimSpace(string(system)) != "null" {
		system, err = googleSystemInstructionForSDK(system)
		if err != nil {
			return "", nil, err
		}
		body.set("systemInstruction", system)
	}
	for _, key := range []string{"safetySettings", "tools", "toolConfig", "labels", "cachedContent"} {
		value, ok := payload.Config[key]
		if !ok || strings.TrimSpace(string(value)) == "null" {
			continue
		}
		switch {
		case key == "safetySettings" && api == APIGoogleGenerativeAI:
			value, err = googleDeveloperSafetySettings(value)
		case key == "toolConfig":
			value, err = googleToolConfigForSDK(value, api)
		}
		if err != nil {
			return "", nil, err
		}
		body.set(key, value)
	}
	if api == APIGoogleVertex {
		if value, ok := payload.Config[googleModelArmorReplacement]; ok && strings.TrimSpace(string(value)) != "null" {
			body.set(googleModelArmorReplacement, value)
		}
	}
	// The SDK copies continuationToken on both APIs, store on the Developer API,
	// and generationOutputConfig (as outputConfig) on Vertex; each lands on the
	// top-level body before generationConfig
	// (generateContentConfigToMldev / generateContentConfigToVertex).
	if value, ok := payload.Config["continuationToken"]; ok && strings.TrimSpace(string(value)) != "null" {
		body.set("continuationToken", value)
	}
	if api == APIGoogleGenerativeAI {
		if value, ok := payload.Config["store"]; ok && strings.TrimSpace(string(value)) != "null" {
			body.set("store", value)
		}
	} else if value, ok := payload.Config[googleGenerationOutputReplacement]; ok && strings.TrimSpace(string(value)) != "null" {
		body.set("outputConfig", value)
	}
	if payload.Config != nil {
		var generation orderedJSONFields
		generationKeys := []string{"temperature", "topP", "topK", "candidateCount", "maxOutputTokens", "stopSequences", "responseLogprobs", "logprobs", "presencePenalty", "frequencyPenalty", "seed", "responseMimeType", "responseSchema", "responseJsonSchema"}
		if api == APIGoogleVertex {
			generationKeys = append(generationKeys, "routingConfig", "modelSelectionConfig")
		}
		generationKeys = append(generationKeys, "responseModalities", "mediaResolution", "speechConfig")
		if api == APIGoogleVertex {
			generationKeys = append(generationKeys, "audioTimestamp")
		}
		generationKeys = append(generationKeys, "thinkingConfig", "audioTranscriptionConfig", "imageConfig")
		for _, key := range generationKeys {
			if value, ok := payload.Config[key]; ok && strings.TrimSpace(string(value)) != "null" {
				outputKey := key
				if key == "modelSelectionConfig" {
					outputKey = "modelConfig"
				}
				if key == "imageConfig" {
					if api == APIGoogleVertex {
						value, err = googleVertexImageConfig(value)
					} else {
						value, err = googleDeveloperImageConfig(value)
					}
					if err != nil {
						return "", nil, err
					}
				}
				if key == "speechConfig" {
					value, err = googleSpeechConfigForSDK(value, api)
					if err != nil {
						return "", nil, err
					}
				}
				generation.set(outputKey, value)
			}
		}
		if api == APIGoogleGenerativeAI {
			if value, ok := payload.Config["enableEnhancedCivicAnswers"]; ok && strings.TrimSpace(string(value)) != "null" {
				generation.set("enableEnhancedCivicAnswers", value)
			}
		}
		generationJSON, err := generation.marshal()
		if err != nil {
			return "", nil, err
		}
		body.set("generationConfig", generationJSON)
	}
	bodyJSON, err := body.marshal()
	if err != nil {
		return "", nil, err
	}
	bodyJSON, err = MarshalJSON(json.RawMessage(bodyJSON))
	return payload.Model, bodyJSON, err
}

func googleIsNullRaw(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

func googleSpeechConfigString(name string) (json.RawMessage, error) {
	voiceName, err := MarshalJSON(name)
	if err != nil {
		return nil, err
	}
	var prebuilt orderedJSONFields
	prebuilt.set("voiceName", voiceName)
	prebuiltJSON, err := prebuilt.marshal()
	if err != nil {
		return nil, err
	}
	var voiceConfig orderedJSONFields
	voiceConfig.set("prebuiltVoiceConfig", prebuiltJSON)
	voiceConfigJSON, err := voiceConfig.marshal()
	if err != nil {
		return nil, err
	}
	var speech orderedJSONFields
	speech.set("voiceConfig", voiceConfigJSON)
	return speech.marshal()
}

func googleSpeechConfigForSDK(raw json.RawMessage, api Api) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, `"`) {
		var name string
		if err := json.Unmarshal(raw, &name); err != nil {
			return nil, err
		}
		converted, err := googleSpeechConfigString(name)
		if err != nil {
			return nil, err
		}
		raw, trimmed = converted, string(converted)
	}
	switch trimmed[0] {
	case '{':
		if api == APIGoogleGenerativeAI {
			return raw, nil
		}
		return googleVertexSpeechConfig(raw)
	case '[':
		if api == APIGoogleGenerativeAI {
			return raw, nil
		}
		return []byte("{}"), nil
	case 't', 'f':
		return nil, errors.New("Unsupported speechConfig type: boolean")
	default:
		return nil, errors.New("Unsupported speechConfig type: number")
	}
}

func googleVertexSpeechConfig(raw json.RawMessage) (json.RawMessage, error) {
	source, err := decodeOrderedJSONFields(raw)
	if err != nil {
		return []byte("{}"), nil
	}
	var speech orderedJSONFields
	if value, ok := source.raw("voiceConfig"); ok && !googleIsNullRaw(value) {
		transformed, err := googleVertexVoiceConfig(value)
		if err != nil {
			return nil, err
		}
		speech.set("voiceConfig", transformed)
	}
	if value, ok := source.raw("languageCode"); ok && !googleIsNullRaw(value) {
		speech.set("languageCode", value)
	}
	if value, ok := source.raw("multiSpeakerVoiceConfig"); ok && !googleIsNullRaw(value) {
		transformed, err := googleVertexMultiSpeakerVoiceConfig(value)
		if err != nil {
			return nil, err
		}
		speech.set("multiSpeakerVoiceConfig", transformed)
	}
	return speech.marshal()
}

func googleVertexVoiceConfig(raw json.RawMessage) (json.RawMessage, error) {
	source, err := decodeOrderedJSONFields(raw)
	if err != nil {
		return []byte("{}"), nil
	}
	var voice orderedJSONFields
	if value, ok := source.raw("replicatedVoiceConfig"); ok && !googleIsNullRaw(value) {
		transformed, err := googleVertexReplicatedVoiceConfig(value)
		if err != nil {
			return nil, err
		}
		voice.set("replicatedVoiceConfig", transformed)
	}
	if value, ok := source.raw("prebuiltVoiceConfig"); ok && !googleIsNullRaw(value) {
		voice.set("prebuiltVoiceConfig", value)
	}
	if value, ok := source.raw("voice"); ok && !googleIsNullRaw(value) {
		voice.set("voice", value)
	}
	return voice.marshal()
}

func googleVertexReplicatedVoiceConfig(raw json.RawMessage) (json.RawMessage, error) {
	source, err := decodeOrderedJSONFields(raw)
	if err != nil {
		return []byte("{}"), nil
	}
	if _, ok := source.raw("consentAudio"); ok {
		return nil, errors.New("consentAudio parameter is only supported in Gemini Developer API mode, not in Gemini Enterprise Agent Platform mode.")
	}
	if _, ok := source.raw("voiceConsentSignature"); ok {
		return nil, errors.New("voiceConsentSignature parameter is only supported in Gemini Developer API mode, not in Gemini Enterprise Agent Platform mode.")
	}
	var replicated orderedJSONFields
	if value, ok := source.raw("mimeType"); ok && !googleIsNullRaw(value) {
		replicated.set("mimeType", value)
	}
	if value, ok := source.raw("voiceSampleAudio"); ok && !googleIsNullRaw(value) {
		replicated.set("voiceSampleAudio", value)
	}
	return replicated.marshal()
}

func googleVertexMultiSpeakerVoiceConfig(raw json.RawMessage) (json.RawMessage, error) {
	source, err := decodeOrderedJSONFields(raw)
	if err != nil {
		return []byte("{}"), nil
	}
	var multi orderedJSONFields
	if value, ok := source.raw("speakerVoiceConfigs"); ok && !googleIsNullRaw(value) {
		var items []json.RawMessage
		if json.Unmarshal(value, &items) != nil {
			multi.set("speakerVoiceConfigs", value)
		} else {
			transformed := make([]json.RawMessage, len(items))
			for index, item := range items {
				entry, err := googleVertexSpeakerVoiceConfig(item)
				if err != nil {
					return nil, err
				}
				transformed[index] = entry
			}
			encoded, err := MarshalJSON(transformed)
			if err != nil {
				return nil, err
			}
			multi.set("speakerVoiceConfigs", encoded)
		}
	}
	return multi.marshal()
}

func googleVertexSpeakerVoiceConfig(raw json.RawMessage) (json.RawMessage, error) {
	source, err := decodeOrderedJSONFields(raw)
	if err != nil {
		return []byte("{}"), nil
	}
	var speaker orderedJSONFields
	if value, ok := source.raw("speaker"); ok && !googleIsNullRaw(value) {
		speaker.set("speaker", value)
	}
	if value, ok := source.raw("voiceConfig"); ok && !googleIsNullRaw(value) {
		transformed, err := googleVertexVoiceConfig(value)
		if err != nil {
			return nil, err
		}
		speaker.set("voiceConfig", transformed)
	}
	return speaker.marshal()
}

func googleVertexImageConfig(raw json.RawMessage) (json.RawMessage, error) {
	source, err := decodeOrderedJSONFields(raw)
	if err != nil {
		var probe any
		if json.Unmarshal(raw, &probe) != nil {
			return nil, err
		}
		return (&orderedJSONFields{}).marshal()
	}
	var config orderedJSONFields
	for _, key := range []string{"aspectRatio", "imageSize", "personGeneration"} {
		if value, ok := source.raw(key); ok && strings.TrimSpace(string(value)) != "null" {
			config.set(key, value)
		}
	}
	if options, ok := source.raw("imageOutputOptions"); ok && strings.TrimSpace(string(options)) != "null" {
		config.set("imageOutputOptions", options)
	} else {
		var output orderedJSONFields
		if value, ok := source.raw("outputMimeType"); ok && strings.TrimSpace(string(value)) != "null" {
			output.set("mimeType", value)
		}
		if value, ok := source.raw("outputCompressionQuality"); ok && strings.TrimSpace(string(value)) != "null" {
			output.set("compressionQuality", value)
		}
		if len(output.keys) > 0 {
			encoded, err := output.marshal()
			if err != nil {
				return nil, err
			}
			config.set("imageOutputOptions", encoded)
		}
	}
	if value, ok := source.raw("prominentPeople"); ok && strings.TrimSpace(string(value)) != "null" {
		config.set("prominentPeople", value)
	}
	return config.marshal()
}
