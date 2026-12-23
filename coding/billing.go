package coding

import (
	"github.com/dat267/pier/ai"
)

// HandleBillingResponse returns any billing warning from an HTTP 2xx provider
// response (pi v1.11.0 5262a58d0 core/billing.ts handleBillingResponse).
func HandleBillingResponse(session *AgentSession, model *ai.Model, response ai.ProviderResponse) string {
	if response.Status < 200 || response.Status >= 300 {
		return ""
	}
	return HandleRadiusBillingResponse(session, model, response)
}

// GetBillingLabel returns the selected model's billing label, not a breakdown
// of the session total (pi v1.11.0 9bd17161e core/billing.ts getBillingLabel).
func GetBillingLabel(session *AgentSession) string {
	if session == nil {
		return ""
	}
	model := session.Model()
	if model == nil {
		return ""
	}
	switch GetRadiusCreditPool(session, model) {
	case "plan":
		return "(sub)"
	case "payg":
		return "(payg)"
	}
	// Kimi Coding is subscription-backed despite using API-key authentication.
	if model.Provider == "kimi-coding" {
		return "(sub)"
	}
	if session.IsUsingSubscription(model.Provider) {
		return "(sub)"
	}
	return ""
}
