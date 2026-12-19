package ai

import (
	"encoding/json"
	"math"
	"strings"
)

// Port of utils/openrouter-cost.ts (pi v1.5.0): OpenRouter reports the billed
// cost on the usage object of a response, which is more accurate than the
// catalog estimate. The additional fields are not in its OpenAPI schema, so
// prose here documents them.

// OpenRouterUsageAccounting is OpenRouter's billing block on a usage object.
type OpenRouterUsageAccounting struct {
	// Cost is the amount charged to the user's OpenRouter account.
	Cost *float64 `json:"cost"`
	// IsBYOK reports whether OpenRouter used the user's upstream provider key.
	IsBYOK      *bool                  `json:"is_byok"`
	CostDetails *OpenRouterCostDetails `json:"cost_details"`
}

// OpenRouterCostDetails is the upstream cost breakdown of a BYOK request.
type OpenRouterCostDetails struct {
	// UpstreamInferenceCost is the total billed through the upstream provider
	// account, when available.
	UpstreamInferenceCost *float64 `json:"upstream_inference_cost"`
	// UpstreamInferenceCostPresent distinguishes an absent member from an
	// explicit null: the reference falls back to summing the prompt and
	// completion parts only when the member is present and null
	// (`upstreamCost === null`), and an absent member leaves the catalog total
	// alone. Set by UnmarshalJSON.
	UpstreamInferenceCostPresent bool `json:"-"`
	// UpstreamInferencePromptCost is the upstream cache-aware prompt cost.
	UpstreamInferencePromptCost *float64 `json:"upstream_inference_prompt_cost"`
	// UpstreamInferenceCompletionsCost is the upstream generation cost.
	UpstreamInferenceCompletionsCost *float64 `json:"upstream_inference_completions_cost"`
	// ServerToolCost is the metered server-tool cost already included in Cost.
	ServerToolCost *float64 `json:"server_tool_cost"`
	// UpstreamInferenceCostInvalid marks an explicit non-null value that is not
	// a number: the reference reads it as a value and rejects it in isValidCost
	// rather than falling back to the prompt and completion parts.
	UpstreamInferenceCostInvalid bool `json:"-"`
}

func isValidCost(value *float64) bool {
	return value != nil && !math.IsNaN(*value) && !math.IsInf(*value, 0) && *value >= 0
}

// IsOpenRouterModel reports whether model is served by OpenRouter.
func IsOpenRouterModel(model *Model) bool {
	if model == nil {
		return false
	}
	return model.Provider == "openrouter" || strings.Contains(model.BaseURL, "openrouter.ai")
}

// ApplyOpenRouterReportedCost replaces the catalog total with OpenRouter's
// billed cost when the response contains complete, valid accounting.
func ApplyOpenRouterReportedCost(usage *Usage, reported OpenRouterUsageAccounting) {
	if !isValidCost(reported.Cost) {
		return
	}
	// The reference tests `is_byok === false` then `is_byok === true`; an absent
	// member satisfies neither and leaves the estimate alone.
	if reported.IsBYOK == nil {
		return
	}
	if !*reported.IsBYOK {
		usage.Cost.Total = *reported.Cost
		usage.Cost.TotalFromProvider = boolPtrTrue()
		return
	}
	details := reported.CostDetails
	if details == nil {
		return
	}
	if details.UpstreamInferenceCostInvalid {
		return
	}
	upstreamCost := details.UpstreamInferenceCost
	if upstreamCost == nil {
		// Only an explicit null falls back to the parts; an absent member is
		// `undefined` in the reference and passes the validity check, leaving
		// the catalog total untouched.
		if !details.UpstreamInferenceCostPresent {
			return
		}
		if !isValidCost(details.UpstreamInferencePromptCost) || !isValidCost(details.UpstreamInferenceCompletionsCost) {
			return
		}
		sum := *details.UpstreamInferencePromptCost + *details.UpstreamInferenceCompletionsCost
		upstreamCost = &sum
	}
	if !isValidCost(upstreamCost) {
		return
	}
	usage.Cost.Total = *reported.Cost + *upstreamCost
	usage.Cost.TotalFromProvider = boolPtrTrue()
}

func boolPtrTrue() *bool {
	value := true
	return &value
}

func decodeJSONNumberMember(raw json.RawMessage) (float64, bool) {
	if isJSONNull(raw) {
		return 0, false
	}
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, false
	}
	return value, true
}

// parseOpenRouterUsageAccounting decodes each member independently, as the
// reference reads individual properties of the parsed object: a malformed or
// unrelated sibling does not discard valid accounting fields. It is a helper
// rather than an UnmarshalJSON method because use sites embed the accounting
// struct in larger usage shapes, and a promoted method would hide their fields.
func parseOpenRouterUsageAccounting(data []byte) (OpenRouterUsageAccounting, bool) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil || members == nil {
		return OpenRouterUsageAccounting{}, false
	}
	var accounting OpenRouterUsageAccounting
	if raw, ok := members["cost"]; ok {
		if number, valid := decodeJSONNumberMember(raw); valid {
			accounting.Cost = &number
		}
	}
	if raw, ok := members["is_byok"]; ok && !isJSONNull(raw) {
		var value bool
		if json.Unmarshal(raw, &value) == nil {
			accounting.IsBYOK = &value
		}
	}
	if raw, ok := members["cost_details"]; ok && !isJSONNull(raw) {
		var details OpenRouterCostDetails
		if json.Unmarshal(raw, &details) == nil {
			accounting.CostDetails = &details
		}
	}
	return accounting, true
}

// UnmarshalJSON records whether the upstream total member is present, so the
// absent and explicit-null cases stay distinct the way the reference's
// `undefined` and `null` are. A malformed sibling field is ignored.
func (d *OpenRouterCostDetails) UnmarshalJSON(data []byte) error {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		return err
	}
	*d = OpenRouterCostDetails{}
	if raw, ok := members["upstream_inference_cost"]; ok {
		d.UpstreamInferenceCostPresent = true
		if !isJSONNull(raw) {
			if number, valid := decodeJSONNumberMember(raw); valid {
				d.UpstreamInferenceCost = &number
			} else {
				d.UpstreamInferenceCostInvalid = true
			}
		}
	}
	if raw, ok := members["upstream_inference_prompt_cost"]; ok {
		if number, valid := decodeJSONNumberMember(raw); valid {
			d.UpstreamInferencePromptCost = &number
		}
	}
	if raw, ok := members["upstream_inference_completions_cost"]; ok {
		if number, valid := decodeJSONNumberMember(raw); valid {
			d.UpstreamInferenceCompletionsCost = &number
		}
	}
	if raw, ok := members["server_tool_cost"]; ok {
		if number, valid := decodeJSONNumberMember(raw); valid {
			d.ServerToolCost = &number
		}
	}
	return nil
}
