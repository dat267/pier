package coding

import (
	"bytes"
	"encoding/json"

	"github.com/dat267/pier/ai"
	"github.com/dat267/pier/internal/jsnum"
)

type modelsJSONOpenFields struct {
	ThinkingLevelMap              json.RawMessage `json:"thinkingLevelMap"`
	PromptCache                   json.RawMessage `json:"promptCache"`
	SamplingParamsByThinkingLevel json.RawMessage `json:"samplingParamsByThinkingLevel"`
}

// apply decodes the open-object fields leniently. The schema allows unknown
// properties with any value in these maps, while the typed fields only hold
// strings/null (thinkingLevelMap), numbers (promptCache) or objects
// (samplingParamsByThinkingLevel). Unknown entries the typed field cannot hold
// are ignored instead of failing the whole provider decode.
func (f modelsJSONOpenFields) apply(
	thinking *ai.ThinkingLevelMap,
	prompt *ModelsJSONPromptCache,
	byLevel *map[string]map[string]any,
) error {
	if len(f.ThinkingLevelMap) > 0 && !isJSONNull(f.ThinkingLevelMap) {
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(f.ThinkingLevelMap, &entries); err != nil {
			return err
		}
		decoded := ai.ThinkingLevelMap{}
		for key, raw := range entries {
			if isJSONNull(raw) {
				decoded[ai.ModelThinkingLevel(key)] = nil
				continue
			}
			var text string
			if err := json.Unmarshal(raw, &text); err != nil {
				continue
			}
			decoded[ai.ModelThinkingLevel(key)] = &text
		}
		*thinking = decoded
	}
	if len(f.PromptCache) > 0 && !isJSONNull(f.PromptCache) {
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(f.PromptCache, &entries); err != nil {
			return err
		}
		decoded := ModelsJSONPromptCache{}
		for key, raw := range entries {
			if isJSONNull(raw) {
				continue
			}
			var seconds float64
			if err := json.Unmarshal(raw, &seconds); err != nil {
				continue
			}
			decoded[key] = seconds
		}
		*prompt = decoded
	}
	if len(f.SamplingParamsByThinkingLevel) > 0 && !isJSONNull(f.SamplingParamsByThinkingLevel) {
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(f.SamplingParamsByThinkingLevel, &entries); err != nil {
			return err
		}
		decoded := map[string]map[string]any{}
		for key, raw := range entries {
			if isJSONNull(raw) {
				continue
			}
			var params map[string]any
			if err := json.Unmarshal(raw, &params); err != nil || params == nil {
				continue
			}
			decoded[key] = params
		}
		*byLevel = decoded
	}
	return nil
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func (m *ModelsJSONModel) UnmarshalJSON(data []byte) error {
	type modelAlias ModelsJSONModel
	var decoded modelAlias
	wire := struct {
		*modelAlias
		ThinkingLevelMap              json.RawMessage `json:"thinkingLevelMap"`
		PromptCache                   json.RawMessage `json:"promptCache"`
		SamplingParamsByThinkingLevel json.RawMessage `json:"samplingParamsByThinkingLevel"`
	}{modelAlias: &decoded}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*m = ModelsJSONModel(decoded)
	open := modelsJSONOpenFields{
		ThinkingLevelMap:              wire.ThinkingLevelMap,
		PromptCache:                   wire.PromptCache,
		SamplingParamsByThinkingLevel: wire.SamplingParamsByThinkingLevel,
	}
	if err := open.apply(&m.ThinkingLevelMap, &m.PromptCache, &m.SamplingParamsByThinkingLevel); err != nil {
		return err
	}
	m.SamplingParamsOrder = modelConfigObjectKeys(modelConfigProperty(data, "samplingParams"))
	m.SamplingParamsByThinkingLevelOrder = modelConfigNestedObjectKeys(modelConfigProperty(data, "samplingParamsByThinkingLevel"))
	return nil
}

func (m *ModelsJSONModelOverride) UnmarshalJSON(data []byte) error {
	type overrideAlias ModelsJSONModelOverride
	var decoded overrideAlias
	wire := struct {
		*overrideAlias
		ThinkingLevelMap              json.RawMessage `json:"thinkingLevelMap"`
		PromptCache                   json.RawMessage `json:"promptCache"`
		SamplingParamsByThinkingLevel json.RawMessage `json:"samplingParamsByThinkingLevel"`
	}{overrideAlias: &decoded}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*m = ModelsJSONModelOverride(decoded)
	open := modelsJSONOpenFields{
		ThinkingLevelMap:              wire.ThinkingLevelMap,
		PromptCache:                   wire.PromptCache,
		SamplingParamsByThinkingLevel: wire.SamplingParamsByThinkingLevel,
	}
	if err := open.apply(&m.ThinkingLevelMap, &m.PromptCache, &m.SamplingParamsByThinkingLevel); err != nil {
		return err
	}
	m.SamplingParamsOrder = modelConfigObjectKeys(modelConfigProperty(data, "samplingParams"))
	m.SamplingParamsByThinkingLevelOrder = modelConfigNestedObjectKeys(modelConfigProperty(data, "samplingParamsByThinkingLevel"))
	return nil
}

func modelConfigNestedObjectKeys(raw json.RawMessage) map[string][]string {
	var levels map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &levels) != nil {
		return nil
	}
	orders := make(map[string][]string, len(levels))
	for level, params := range levels {
		orders[level] = modelConfigObjectKeys(params)
	}
	return orders
}

func modelConfigProperty(data []byte, property string) json.RawMessage {
	_, values, err := readJSONObjectOrdered(data)
	if err != nil {
		return nil
	}
	return values[property]
}

func modelConfigRawObjectValues(raw []byte) map[string]json.RawMessage {
	_, values, err := readJSONObjectOrdered(raw)
	if err != nil {
		return nil
	}
	return values
}

func modelConfigObjectKeys(raw []byte) []string {
	keys, _, err := readJSONObjectOrdered(raw)
	if err != nil {
		return nil
	}
	// samplingParams is a free-form Record the reference serializes with
	// JSON.stringify, whose enumeration puts array-index keys first in numeric order
	// and then the file's own order. Reuse the rule the settings writer already has.
	return jsnum.ObjectKeyOrder(keys)
}
