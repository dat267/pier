package coding

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/dat267/pier/ai"
)

// The models.json compat bridge mirrors pi's provider compat schema field by
// field, so a key the bridge struct lacks is dropped without a warning and the
// provider silently keeps its default behavior. These keys exist in both pi
// v1.5.2 (b4afdddf) providers/compat-schema.ts and the port's ai compat structs,
// but were missing from the bridge.
func TestModelsJSONForwardsEveryCompatSchemaFlag(t *testing.T) {
	desired := "thinking_token_budget"
	cases := []struct {
		name   string
		api    string
		compat string
		check  func(t *testing.T, compat *ai.ModelCompat)
	}{
		{
			name: "completions",
			api:  string(ai.APIOpenAICompletions),
			compat: `{"zaiToolStream": true, "thinkingTokenBudgetField": "thinking_token_budget",
				"supportsThinkingTokenBudget": true, "supportsMidConvoSystemMessages": true,
				"supportsMidConvoToolAdditions": true}`,
			check: func(t *testing.T, compat *ai.ModelCompat) {
				c := compat.OpenAICompletions
				if c == nil {
					t.Fatal("no completions compat")
				}
				if c.ZaiToolStream == nil || !*c.ZaiToolStream {
					t.Fatalf("zaiToolStream = %v", c.ZaiToolStream)
				}
				if c.ThinkingTokenBudgetField == nil || *c.ThinkingTokenBudgetField != desired {
					t.Fatalf("thinkingTokenBudgetField = %v", c.ThinkingTokenBudgetField)
				}
				if c.SupportsThinkingTokenBudget == nil || !*c.SupportsThinkingTokenBudget {
					t.Fatalf("supportsThinkingTokenBudget = %v", c.SupportsThinkingTokenBudget)
				}
				if c.SupportsMidConvoSystemMessages == nil || !*c.SupportsMidConvoSystemMessages {
					t.Fatalf("supportsMidConvoSystemMessages = %v", c.SupportsMidConvoSystemMessages)
				}
				if c.SupportsMidConvoToolAdditions == nil || !*c.SupportsMidConvoToolAdditions {
					t.Fatalf("supportsMidConvoToolAdditions = %v", c.SupportsMidConvoToolAdditions)
				}
			},
		},
		{
			name: "responses",
			api:  string(ai.APIOpenAIResponses),
			compat: `{"supportsMidConvoSystemMessages": true, "supportsAdditionalTools": true,
				"supportsToolSearch": true, "supportsExplicitPromptCacheMode": true}`,
			check: func(t *testing.T, compat *ai.ModelCompat) {
				c := compat.OpenAIResponses
				if c == nil {
					t.Fatal("no responses compat")
				}
				if c.SupportsMidConvoSystemMessages == nil || !*c.SupportsMidConvoSystemMessages {
					t.Fatalf("supportsMidConvoSystemMessages = %v", c.SupportsMidConvoSystemMessages)
				}
				if c.SupportsAdditionalTools == nil || !*c.SupportsAdditionalTools {
					t.Fatalf("supportsAdditionalTools = %v", c.SupportsAdditionalTools)
				}
				if c.SupportsToolSearch == nil || !*c.SupportsToolSearch {
					t.Fatalf("supportsToolSearch = %v", c.SupportsToolSearch)
				}
				if c.SupportsExplicitPromptCacheMode == nil || !*c.SupportsExplicitPromptCacheMode {
					t.Fatalf("supportsExplicitPromptCacheMode = %v", c.SupportsExplicitPromptCacheMode)
				}
			},
		},
		{
			name: "google",
			api:  string(ai.APIGoogleGenerativeAI),
			compat: `{"supportsStrictMode": false, "thinkingConfig": "level",
				"requiresToolCallId": true}`,
			check: func(t *testing.T, compat *ai.ModelCompat) {
				c := compat.Google
				if c == nil {
					t.Fatal("no google compat")
				}
				if c.SupportsStrictMode == nil || *c.SupportsStrictMode {
					t.Fatalf("supportsStrictMode = %v, want explicit false", c.SupportsStrictMode)
				}
				if c.ThinkingConfig == nil || *c.ThinkingConfig != "level" {
					t.Fatalf("thinkingConfig = %v", c.ThinkingConfig)
				}
				if c.RequiresToolCallID == nil || !*c.RequiresToolCallID {
					t.Fatalf("requiresToolCallId = %v", c.RequiresToolCallID)
				}
			},
		},
		{
			name: "anthropic",
			api:  string(ai.APIAnthropicMessages),
			compat: `{"supportsMidConvoSystemMessages": true, "supportsMidConvoToolChanges": true,
				"supportsMessageThreads": true}`,
			check: func(t *testing.T, compat *ai.ModelCompat) {
				c := compat.AnthropicMessages
				if c == nil {
					t.Fatal("no anthropic compat")
				}
				if c.SupportsMidConvoSystemMessages == nil || !*c.SupportsMidConvoSystemMessages {
					t.Fatalf("supportsMidConvoSystemMessages = %v", c.SupportsMidConvoSystemMessages)
				}
				if c.SupportsMidConvoToolChanges == nil || !*c.SupportsMidConvoToolChanges {
					t.Fatalf("supportsMidConvoToolChanges = %v", c.SupportsMidConvoToolChanges)
				}
				if c.SupportsMessageThreads == nil || !*c.SupportsMessageThreads {
					t.Fatalf("supportsMessageThreads = %v", c.SupportsMessageThreads)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "models.json")
			content := `{"providers": {"custom": {"baseUrl": "https://custom.example.com/v1", "api": "` +
				tc.api + `", "compat": ` + tc.compat + `, "models": [{"id": "m", "name": "M"}]}}}`
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			config := LoadModelConfig(path)
			if err := config.GetError(); err != "" {
				t.Fatalf("config: %s", err)
			}
			provider := config.GetProvider("custom")
			if provider == nil {
				t.Fatal("provider missing")
			}
			models, err := applyModelsJSON("custom", nil, provider)
			if err != nil {
				t.Fatal(err)
			}
			if len(models) != 1 || models[0].Compat == nil {
				t.Fatalf("models = %+v", models)
			}
			tc.check(t, models[0].Compat)
		})
	}
}

// jsonFieldNames lists the JSON names a struct type declares.
func jsonFieldNames(structType reflect.Type) map[string]bool {
	names := map[string]bool{}
	for field := range structType.Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name != "" && name != "-" {
			names[name] = true
		}
	}
	return names
}

// pi v1.10.0 23b38e60d providers/compat-schema.ts wraps every compat object in
// openObject, so models.json accepts any key; one the bridge struct lacks is
// dropped without a warning and the provider keeps its default. The table above
// pins the keys that went missing once, this walk pins the whole surface: a
// compat key added to ai fails here until models.json forwards it.
func TestModelsJSONForwardsEveryAICompatKey(t *testing.T) {
	forwarded := jsonFieldNames(reflect.TypeFor[ModelsJSONCompat]())
	compat := reflect.TypeFor[ai.ModelCompat]()
	for field := range compat.Fields() {
		if field.Type.Kind() != reflect.Pointer || field.Type.Elem().Kind() != reflect.Struct {
			t.Fatalf("ai.ModelCompat.%s is %s, not a pointer to a compat struct", field.Name, field.Type)
		}
		for name := range jsonFieldNames(field.Type.Elem()) {
			if !forwarded[name] {
				t.Errorf("models.json drops %q: ModelsJSONCompat has no such field, so ai %s cannot be configured", name, field.Name)
			}
		}
	}
}
