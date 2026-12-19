package providers

import (
	"context"
	"errors"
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

// rawAuthContext reports a variable as present even when its value is empty, the
// way a plain process range or a settings-supplied env does.
type rawAuthContext map[string]string

func (m rawAuthContext) Env(name string) (string, bool) { value, ok := m[name]; return value, ok }
func (rawAuthContext) FileExists(string) bool           { return false }

// D668: an empty federation id abandons federation, it does not satisfy it.
// The reference reads each required id with `if (!value) return undefined`, a
// truthiness test, so ANTHROPIC_FEDERATION_RULE_ID="" (or an empty organization
// or token-file path) resolves nothing and the session falls back to no auth.
// Go's `ok` reports an empty variable as present, so the port resolved
// "workload identity federation" with an empty rule id and handed the provider a
// federation configuration the SDK cannot exchange.
//
// Reference: pi v1.5.2 (b4afdddf) providers/anthropic.ts anthropicApiKeyAuth.
func TestAnthropicAPIKeyAuthRequiresNonEmptyFederationIDs(t *testing.T) {
	resolve := AnthropicAPIKeyAuth().Resolve
	for _, envVar := range []string{
		ai.AnthropicFederationRuleIDEnv,
		ai.AnthropicOrganizationIDEnv,
		ai.AnthropicIdentityTokenFileEnv,
	} {
		t.Run(envVar, func(t *testing.T) {
			env := rawAuthContext{
				ai.AnthropicFederationRuleIDEnv:  "fdr",
				ai.AnthropicOrganizationIDEnv:    "org",
				ai.AnthropicIdentityTokenFileEnv: "/tok",
			}
			env[envVar] = ""
			result, err := resolve(ai.AuthResolveInput{Ctx: env})
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if result != nil {
				t.Fatalf("an empty %s still resolved %+v", envVar, result)
			}
		})
	}

	// An empty token variable must not shadow a later, real one. The reference
	// reads each with `if (authToken)` / `if (apiKey)`, so an empty
	// ANTHROPIC_AUTH_TOKEN sends no Authorization header and an empty
	// ANTHROPIC_OAUTH_TOKEN falls through to the API key (D668).
	emptyToken := rawAuthContext{ai.AnthropicAuthTokenEnv: "", ai.AnthropicAPIKeyEnv: "k"}
	result, err := resolve(ai.AuthResolveInput{Ctx: emptyToken})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if result == nil || result.Auth.APIKey != "k" || result.Source != ai.AnthropicAPIKeyEnv {
		t.Fatalf("an empty auth token shadowed the API key: %+v", result)
	}
	emptyOAuth := rawAuthContext{ai.AnthropicOAuthTokenEnv: "", ai.AnthropicAPIKeyEnv: "k"}
	result, err = resolve(ai.AuthResolveInput{Ctx: emptyOAuth})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if result == nil || result.Auth.APIKey != "k" || result.Source != ai.AnthropicAPIKeyEnv {
		t.Fatalf("an empty OAuth token shadowed the API key: %+v", result)
	}

	// The optional ids stay optional, and an empty one is simply omitted.
	env := rawAuthContext{
		ai.AnthropicFederationRuleIDEnv:  "fdr",
		ai.AnthropicOrganizationIDEnv:    "org",
		ai.AnthropicIdentityTokenFileEnv: "/tok",
		ai.AnthropicWorkspaceIDEnv:       "",
	}
	result, err = resolve(ai.AuthResolveInput{Ctx: env})
	if err != nil || result == nil {
		t.Fatalf("result = %+v err = %v", result, err)
	}
	if _, ok := result.Env[ai.AnthropicWorkspaceIDEnv]; ok {
		t.Fatalf("an empty workspace id was kept: %+v", result.Env)
	}
}

// cancelOnEnvAuthContext cancels the resolve context during one env lookup.
type cancelOnEnvAuthContext struct {
	trigger string
	cancel  context.CancelFunc
	queries []string
}

func (c *cancelOnEnvAuthContext) Env(name string) (string, bool) {
	c.queries = append(c.queries, name)
	if name == c.trigger {
		c.cancel()
	}
	return "", false
}

func (*cancelOnEnvAuthContext) FileExists(string) bool { return false }

// pi v1.10.0 (23b38e60d) providers/anthropic.ts anthropicApiKeyAuth awaits
// ctx.env("ANTHROPIC_AUTH_TOKEN") and then calls signal.throwIfAborted() before
// testing the returned value. The cancelled lookup must fail immediately and
// must not read the remaining auth variables.
func TestAnthropicAPIKeyAuthStopsAfterCancelledAuthTokenLookup(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env := &cancelOnEnvAuthContext{trigger: ai.AnthropicAuthTokenEnv, cancel: cancel}
	result, err := AnthropicAPIKeyAuth().Resolve(ai.AuthResolveInput{Ctx: env, Ctx2: ctx})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if result != nil {
		t.Fatalf("result = %+v, want nil", result)
	}
	if len(env.queries) != 1 || env.queries[0] != ai.AnthropicAuthTokenEnv {
		t.Fatalf("queries = %v, want only %s", env.queries, ai.AnthropicAuthTokenEnv)
	}
}
