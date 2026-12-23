package coding

import (
	"context"
	"testing"

	"github.com/dat267/pier/ai"
)

func radiusBillingModel(providerID, id string) *ai.Model {
	return &ai.Model{
		ID: id, Name: id, API: ai.APIPiMessages, Provider: providerID,
		BaseURL: "https://radius.example.com/v1", Input: []string{"text"},
		ContextWindow: 100000, MaxTokens: 1000,
	}
}

// TestRadiusBillingResponseWarnsOncePerSwitchFromPlanToPayg ports the
// overflow warning sequence from pi v1.11.0 5262a58d0
// packages/coding-agent/test/radius.test.ts.
func TestRadiusBillingResponseWarnsOncePerSwitchFromPlanToPayg(t *testing.T) {
	model := radiusBillingModel("radius", "balanced")
	tempAgentDir(t)
	runtime := runtimeWithProviders(t, stubProvider("unused"))
	created, err := CreateAgentSession(context.Background(), &CreateAgentSessionOptions{
		Cwd:             t.TempDir(),
		AgentDir:        GetAgentDir(),
		Model:           model,
		ModelRuntime:    runtime,
		SessionManager:  NewSessionManager(t.TempDir(), nil),
		SettingsManager: NewInMemorySettingsManager(nil, SettingsManagerCreateOptions{}),
	})
	if err != nil {
		t.Fatal(err)
	}
	session := created.Session
	defer session.Dispose()

	if session.Agent.OnResponse == nil {
		t.Fatal("CreateAgentSession must wire Agent.OnResponse for billing responses")
	}
	respond := session.Agent.OnResponse
	var warnings []string
	unsubscribe := session.Subscribe(func(event *SessionEvent) {
		if event.Type == SessionWarning {
			warnings = append(warnings, event.Warning)
		}
	})
	defer unsubscribe()

	plan := ai.ProviderResponse{Status: 200, Headers: map[string]string{"x-radius-credit-pool": "plan"}}
	payg := ai.ProviderResponse{Status: 200, Headers: map[string]string{"x-radius-credit-pool": "payg"}}
	otherID := *model
	otherID.ID = "another-model"
	otherProvider := *model
	otherProvider.Provider = "radius-dev"

	respond(payg, model)
	respond(plan, model)
	respond(payg, &otherID)
	respond(payg, model)
	respond(plan, model)
	respond(payg, &otherProvider)
	respond(plan, model)
	respond(ai.ProviderResponse{Status: 502, Headers: map[string]string{}}, model)
	if len(warnings) != 0 {
		t.Fatalf("warnings before overflow = %v, want none", warnings)
	}

	respond(payg, model)
	want := "Your Radius membership credits have been used up. This model is now using pay-as-you-go credits."
	if len(warnings) != 1 || warnings[0] != want {
		t.Fatalf("warnings after overflow = %v, want [%q]", warnings, want)
	}
	respond(payg, model)
	if len(warnings) != 1 {
		t.Fatalf("same payg response warned again: %v", warnings)
	}

	respond(plan, model)
	respond(payg, model)
	if len(warnings) != 2 || warnings[1] != want {
		t.Fatalf("warnings after second overflow = %v, want a second %q", warnings, want)
	}
}

// TestHandleRadiusBillingResponseStoresTheLatestPoolPorts the state rules from
// pi v1.11.0 5262a58d0 packages/coding-agent/test/footer-width.test.ts.
func TestHandleRadiusBillingResponseStoresTheLatestPool(t *testing.T) {
	model := radiusBillingModel("radius", "balanced")
	session := billingTestSession(t, model, nil)

	if got := GetRadiusCreditPool(session, model); got != "" {
		t.Fatalf("initial pool = %q, want empty", got)
	}
	HandleBillingResponse(session, model, ai.ProviderResponse{Status: 200, Headers: map[string]string{"x-radius-credit-pool": "plan"}})
	if got := GetRadiusCreditPool(session, model); got != "plan" {
		t.Fatalf("pool = %q, want plan", got)
	}

	// A non-2xx response leaves the last observed 2xx pool in place.
	HandleBillingResponse(session, model, ai.ProviderResponse{Status: 502, Headers: map[string]string{}})
	if got := GetRadiusCreditPool(session, model); got != "plan" {
		t.Fatalf("pool after 502 = %q, want plan", got)
	}

	HandleBillingResponse(session, model, ai.ProviderResponse{Status: 200, Headers: map[string]string{"x-radius-credit-pool": "payg"}})
	if got := GetRadiusCreditPool(session, model); got != "payg" {
		t.Fatalf("pool = %q, want payg", got)
	}
	HandleBillingResponse(session, model, ai.ProviderResponse{Status: 200, Headers: map[string]string{}})
	if got := GetRadiusCreditPool(session, model); got != "" {
		t.Fatalf("pool after empty headers = %q, want empty", got)
	}

	// Another provider on pi-messages does not inherit the label at the old
	// model, and the stored pool stays local to its session.
	HandleBillingResponse(session, model, ai.ProviderResponse{Status: 200, Headers: map[string]string{"x-radius-credit-pool": "plan"}})
	otherProvider := *model
	otherProvider.Provider = "radius-dev"
	HandleBillingResponse(session, &otherProvider, ai.ProviderResponse{Status: 200, Headers: map[string]string{"x-radius-credit-pool": "plan"}})
	if got := GetBillingLabel(session); got != "" {
		t.Fatalf("label after other provider response = %q, want empty", got)
	}
	otherAPI := *model
	otherAPI.API = ai.APIOpenAIResponses
	HandleBillingResponse(session, model, ai.ProviderResponse{Status: 200, Headers: map[string]string{"x-radius-credit-pool": "plan"}})
	HandleBillingResponse(session, &otherAPI, ai.ProviderResponse{Status: 200, Headers: map[string]string{"x-radius-credit-pool": "plan"}})
	if got := GetRadiusCreditPool(session, model); got != "" {
		t.Fatalf("pool after non-pi-messages response = %q, want empty", got)
	}

	second := billingTestSession(t, model, nil)
	HandleBillingResponse(session, model, ai.ProviderResponse{Status: 200, Headers: map[string]string{"x-radius-credit-pool": "plan"}})
	if got := GetRadiusCreditPool(second, model); got != "" {
		t.Fatalf("second session pool = %q, want empty", got)
	}
}
