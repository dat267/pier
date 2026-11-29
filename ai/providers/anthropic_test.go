package providers

import (
	"testing"

	"github.com/dat267/pier/ai"
)

type mapAuthContext map[string]string

func (m mapAuthContext) Env(name string) (string, bool) {
	value, ok := m[name]
	return value, ok && value != ""
}

func (mapAuthContext) FileExists(string) bool { return false }

// Port of packages/ai/src/providers/anthropic.ts anthropicApiKeyAuth: with no key
// or auth token, the federation ids resolve as "workload identity federation"
// (rule, organization and token file required; service account and workspace
// optional), and an incomplete set resolves nothing.
func TestAnthropicAPIKeyAuthResolvesWorkloadIdentityFederation(t *testing.T) {
	resolve := AnthropicAPIKeyAuth().Resolve
	complete := mapAuthContext{
		ai.AnthropicFederationRuleIDEnv:  "fdr",
		ai.AnthropicOrganizationIDEnv:    "org",
		ai.AnthropicIdentityTokenFileEnv: "/tok",
		ai.AnthropicWorkspaceIDEnv:       "wrk",
	}
	result, err := resolve(ai.AuthResolveInput{Ctx: complete})
	if err != nil || result == nil {
		t.Fatalf("result = %+v err = %v, want federation auth", result, err)
	}
	if result.Source != "workload identity federation" || result.Env[ai.AnthropicWorkspaceIDEnv] != "wrk" ||
		result.Env[ai.AnthropicFederationRuleIDEnv] != "fdr" || len(result.Env) != 4 {
		t.Fatalf("result = %+v", result)
	}

	incomplete := mapAuthContext{ai.AnthropicFederationRuleIDEnv: "fdr", ai.AnthropicOrganizationIDEnv: "org"}
	if result, err := resolve(ai.AuthResolveInput{Ctx: incomplete}); err != nil || result != nil {
		t.Fatalf("incomplete result = %+v err = %v, want none", result, err)
	}

	withKey := mapAuthContext{ai.AnthropicAPIKeyEnv: "k", ai.AnthropicFederationRuleIDEnv: "fdr",
		ai.AnthropicOrganizationIDEnv: "org", ai.AnthropicIdentityTokenFileEnv: "/tok"}
	if result, _ := resolve(ai.AuthResolveInput{Ctx: withKey}); result == nil || result.Auth.APIKey != "k" {
		t.Fatalf("key must win over federation, got %+v", result)
	}
}
