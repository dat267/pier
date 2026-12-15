package providers

import "github.com/dat267/pier/ai"

// Extension providers: Go ports of the user's pi provider extensions
// (~/.pi/agent/extensions/providers). They are registered alongside the
// built-in providers so the settings' default model resolves. Ground truth:
// the extension catalog sources named below.
//
// Port of hyper/catalog.ts + hyper/index.ts (Charm Hyper,
// https://hyper.charm.land/v1, HYPER_API_KEY, openai-completions) and
// commandcode/catalog.ts + commandcode/index.ts (Command Code,
// https://api.commandcode.ai/provider/v1, COMMAND_CODE_API_KEY, Claude models
// over anthropic-messages from the base URL minus /v1).

// ExtensionProviderIDs are the providers added beyond upstream's built-ins.
var ExtensionProviderIDs = []string{"hyper", "commandcode"}

// hyperModels is the static Charm Hyper catalog (hyper/catalog.ts buildModels).
func hyperModels() []*ai.Model {
	return []*ai.Model{
		{
			ID: "glm-5.3", Name: "GLM-5.3", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 1.52432, Output: 4.79072, CacheRead: 0.283088, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 128000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "glm-5.3-flash", Name: "GLM-5.3 Flash", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.16332, Output: 0.5444, CacheRead: 0.031575, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "kimi-k3", Name: "Kimi K3", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 3.2664, Output: 16.332, CacheRead: 0.32664, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 16000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "minimax-m3", Name: "MiniMax M3", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.32664, Output: 1.30656, CacheRead: 0.064239, CacheWrite: 0.0}},
			ContextWindow:    512000, MaxTokens: 512000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "qwen3.8-flash", Name: "Qwen3.8 Flash", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.15, Output: 0.47, CacheRead: 0.016, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 128000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "qwen3.8-max", Name: "Qwen3.8 Max", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 2.0, Output: 6.0, CacheRead: 0.25, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 65536,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "prism", Name: "Prism", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:       "https://hyper.charm.land/v1",
			Reasoning:     false,
			Input:         []string{"text", "image"},
			Cost:          ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 2.2, Output: 11.0, CacheRead: 0.22, CacheWrite: 0.0}},
			ContextWindow: 1000000, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(false), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "prism-flash", Name: "Prism Flash", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:       "https://hyper.charm.land/v1",
			Reasoning:     false,
			Input:         []string{"text", "image"},
			Cost:          ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.33, Output: 1.31, CacheRead: 0.03, CacheWrite: 0.0}},
			ContextWindow: 1000000, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(false), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "deepseek-v4.1-flash-1017", Name: "DeepSeek V4.1 Flash 1017", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.33, Output: 1.31, CacheRead: 0.03, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 262144,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "deepseek-v4.1-flash-1017-economy", Name: "DeepSeek V4.1 Flash 1017 (Economy)", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.2, Output: 0.6, CacheRead: 0.01, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 384000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "deepseek-v4-pro-0813", Name: "DeepSeek V4 Pro 0813", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 1.437216, Output: 4.311648, CacheRead: 0.047907, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 262144,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "kimi-k3.1-pro", Name: "Kimi K3.1 Pro", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 2.2, Output: 11.0, CacheRead: 0.22, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 262144,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "inkling", Name: "Inkling", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 1.0888, Output: 4.40964, CacheRead: 0.185096, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 65536,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "qwen4-max", Name: "Qwen4-Max", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 1.5, Output: 4.5, CacheRead: 0.075, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 128000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "qwen3.8-27b", Name: "Qwen3.8-27B", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.5, Output: 3.0, CacheRead: 0.1, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 128000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "qwen3.8-2.4t-a95b", Name: "Qwen3.8-2.4T-A95B", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 2.0, Output: 6.0, CacheRead: 0.25, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 128000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "gpt-oss-120b", Name: "gpt-oss-120b", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.178, Output: 0.68, CacheRead: 0.089, CacheWrite: 0.0}},
			ContextWindow:    131072, MaxTokens: 13107,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "gemma-4-26b-a4b-it", Name: "Gemma 4 26B A4B", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:       "https://hyper.charm.land/v1",
			Reasoning:     false,
			Input:         []string{"text"},
			Cost:          ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.098, Output: 0.334, CacheRead: 0.049, CacheWrite: 0.0}},
			ContextWindow: 256000, MaxTokens: 25600,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(false), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
		{
			ID: "muse-spark-open", Name: "Muse Spark Open", API: ai.APIOpenAICompletions, Provider: "hyper",
			BaseURL:          "https://hyper.charm.land/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 1.4, Output: 4.65, CacheRead: 0.17, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 1048576,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens"), ThinkingFormat: new("deepseek")},
			},
		},
	}
}

// commandCodeModels is the Command Code seed catalog minus the excluded ids
// (commandcode/catalog.ts buildModels + EXCLUDED_IDS).
func commandCodeModels() []*ai.Model {
	return []*ai.Model{
		{
			ID: "gpt-5.6-luna", Name: "GPT-5.6 Luna", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.2, Output: 1.2, CacheRead: 0.02, CacheWrite: 0.25}},
			ContextWindow:    1050000, MaxTokens: 128000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "deepseek/deepseek-v4-pro", Name: "DeepSeek V4 Pro", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: nil, ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.66, Output: 1.98, CacheRead: 0.022, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 384000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "deepseek/deepseek-v4-flash", Name: "DeepSeek V4 Flash", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: nil, ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.15, Output: 0.6, CacheRead: 0.003, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 384000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "deepseek/deepseek-v4-flash-vision-exp", Name: "DeepSeek V4 Flash Vision (exp)", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: nil, ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.15, Output: 0.6, CacheRead: 0.003, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 384000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "deepseek/deepseek-v4-flash-fast", Name: "DeepSeek V4 Flash Fast", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.28, Output: 0.56, CacheRead: 0.07, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 384000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "deepseek/deepseek-v4.1-flash", Name: "DeepSeek V4.1 Flash", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.15, Output: 0.6, CacheRead: 0.003, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 384000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "moonshotai/Kimi-K3", Name: "Kimi K3", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 3.0, Output: 15.0, CacheRead: 0.3, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 1000000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "z-ai/glm-5.3-flash", Name: "GLM-5.3 Flash", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.15, Output: 0.5, CacheRead: 0.03, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "zai-org/GLM-5.3", Name: "GLM-5.3", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 1.4, Output: 4.4, CacheRead: 0.26, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "MiniMaxAI/MiniMax-M3", Name: "MiniMax M3", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.3, Output: 1.2, CacheRead: 0.06, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 512000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "Qwen/Qwen3.8-Max", Name: "Qwen 3.8 Max", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: nil, ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 2.0, Output: 6.0, CacheRead: 0.25, CacheWrite: 2.5}},
			ContextWindow:    1000000, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "Qwen/Qwen3.8-27B", Name: "Qwen 3.8 27B", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: nil, ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.4, Output: 3.0, CacheRead: 0.04, CacheWrite: 0.0}},
			ContextWindow:    262144, MaxTokens: 32768,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "Qwen/Qwen3.8-Flash", Name: "Qwen 3.8 Flash", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: nil, ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.16, Output: 0.47, CacheRead: 0.016, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "stepfun/Step-3.7-Flash", Name: "Step 3.7 Flash", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.2, Output: 1.15, CacheRead: 0.04, CacheWrite: 0.0}},
			ContextWindow:    256000, MaxTokens: 256000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "tencent/hy4-preview", Name: "Tencent Hy4 Preview", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.834, Output: 2.501, CacheRead: 0.042, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 64000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "google/gemini-3.8-flash", Name: "Gemini 3.8 Flash", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 1.5, Output: 7.5, CacheRead: 0.15, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 65536,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "google/gemini-3.7-flash", Name: "Gemini 3.7 Flash", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 1.5, Output: 7.5, CacheRead: 0.15, CacheWrite: 0.08334}},
			ContextWindow:    1048576, MaxTokens: 65536,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "nvidia/nemotron-3-ultra-550b-a55b", Name: "Nemotron 3 Ultra", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: nil, ai.ThinkMedium: nil, ai.ThinkHigh: nil, ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.6, Output: 2.4, CacheRead: 0.12, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 128000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "meta/muse-spark-1.3", Name: "Muse Spark 1.3", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 1.25, Output: 4.25, CacheRead: 0.15, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "meta/muse-spark-1.3-contributor", Name: "Muse Spark 1.3 Contributor", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.1, Output: 0.2, CacheRead: 0.002, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "xai/grok-4.6", Name: "Grok 4.6", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 2.0, Output: 6.0, CacheRead: 0.5, CacheWrite: 0.0}},
			ContextWindow:    500000, MaxTokens: 500000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "deepseek/deepseek-v4.1-flash-fast", Name: "DeepSeek V4.1 Flash Fast", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.16, Output: 0.58, CacheRead: 0.016, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 384000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "deepseek/deepseek-v4.1-flash-ultrafast", Name: "DeepSeek V4.1 Flash Ultrafast", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 2.4, Output: 9.6, CacheRead: 0.048, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 65536,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "moonshotai/Kimi-K3.1-Pro", Name: "Kimi K3.1 Pro", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 2.0, Output: 10.0, CacheRead: 0.2, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 1048576,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "z-ai/glm-5.3-flashx", Name: "GLM-5.3-FlashX", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.37, Output: 1.25, CacheRead: 0.075, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "minimax/minimax-m3.1-flash", Name: "MiniMax-M3.1-Flash", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.15, Output: 0.6, CacheRead: 0.015, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 512000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "ornith/ornith-1.5-122b", Name: "Ornith 1.5 122B", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: nil, ai.ThinkMedium: nil, ai.ThinkHigh: nil, ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.16, Output: 0.64, CacheRead: 0.02, CacheWrite: 0.0}},
			ContextWindow:    262144, MaxTokens: 32768,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "xiaomi/mimo-v2.6-pro", Name: "MiMo-V2.6-Pro", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: nil, ai.ThinkMedium: nil, ai.ThinkHigh: nil, ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.435, Output: 0.87, CacheRead: 0.0036, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "xiaomi/mimo-v2.6-pro-ultraspeed", Name: "MiMo-V2.6-Pro-UltraSpeed", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: nil, ai.ThinkMedium: nil, ai.ThinkHigh: nil, ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 4.35, Output: 8.7, CacheRead: 0.036, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "xiaomi/mimo-v2.6-flash", Name: "MiMo-V2.6-Flash", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: nil, ai.ThinkMedium: nil, ai.ThinkHigh: nil, ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.14, Output: 0.28, CacheRead: 0.0028, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "Qwen/Qwen4-Max", Name: "Qwen 4 Max", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: nil, ai.ThinkMedium: nil, ai.ThinkHigh: nil, ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 1.5, Output: 4.5, CacheRead: 0.075, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "Qwen/Qwen3.8-Omni-Flash", Name: "Qwen3.8 Omni Flash", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: nil, ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.15, Output: 0.47, CacheRead: 0.016, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "Qwen/Qwen3.8-Max-Prime", Name: "Qwen 3.8 Max Prime", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: nil, ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 4.0, Output: 12.0, CacheRead: 0.5, CacheWrite: 5.0}},
			ContextWindow:    1000000, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "meituan/LongCat-2.0", Name: "LongCat-2.0", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: nil, ai.ThinkMedium: nil, ai.ThinkHigh: nil, ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.3, Output: 1.2, CacheRead: 0.006, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "stepfun/Step-5-Preview", Name: "Step 5 Preview", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 1.0, Output: 2.7, CacheRead: 0.05, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 1000000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "nvidia/nemotron-3.5-super-vl", Name: "Nemotron 3.5 Super VL 120B A12B", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.2, Output: 0.5, CacheRead: 0.04, CacheWrite: 0.0}},
			ContextWindow:    262144, MaxTokens: 8192,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "thinkingmachines/inkling-2-mini", Name: "Inkling 2 Mini", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: nil, ai.ThinkMedium: nil, ai.ThinkHigh: nil, ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.075, Output: 0.3, CacheRead: 0.015, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 65536,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "recursive/flint-v1.0:free", Name: "Flint", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: nil, ai.ThinkMedium: nil, ai.ThinkHigh: nil, ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.0, Output: 0.0, CacheRead: 0.0, CacheWrite: 0.0}},
			ContextWindow:    262144, MaxTokens: 235929,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "stealth/glyph-cluster:free", Name: "Glyph Cluster", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: nil},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.0, Output: 0.0, CacheRead: 0.0, CacheWrite: 0.0}},
			ContextWindow:    256000, MaxTokens: 256000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "inclusionai/ling-3.1-flash", Name: "Ling 3.1 Flash", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.3, Output: 0.9, CacheRead: 0.06, CacheWrite: 0.0}},
			ContextWindow:    262144, MaxTokens: 32768,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "inclusionai/ling-3.1-flash-1019", Name: "Ling 3.1 Flash 1019", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.3, Output: 0.9, CacheRead: 0.06, CacheWrite: 0.0}},
			ContextWindow:    1000000, MaxTokens: 65536,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "meta/muse-spark-open", Name: "Muse Spark Open", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 1.25, Output: 4.25, CacheRead: 0.15, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "meta/muse-wonder-1.0", Name: "Muse Wonder", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 4.0, Output: 20.0, CacheRead: 0.2, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 131072,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "xai/grok-4.7", Name: "Grok 4.7", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 2.0, Output: 6.0, CacheRead: 0.5, CacheWrite: 0.0}},
			ContextWindow:    500000, MaxTokens: 500000,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
		{
			ID: "mistral/mistral-large-4", Name: "Mistral Large 4", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: nil},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 1.36, Output: 4.18, CacheRead: 0.14, CacheWrite: 0.0}},
			ContextWindow:    524288, MaxTokens: 262144,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
	}
}

// HyperProvider builds the Charm Hyper provider (hyper/index.ts
// registerCharmHyper).
func HyperProvider() *ai.Provider {
	return ai.CreateProvider(ai.CreateProviderOptions{
		ID: "hyper", Name: "Charm Hyper", BaseURL: "https://hyper.charm.land/v1",
		Auth:   ai.ProviderAuth{APIKey: ai.EnvApiKeyAuth("Hyper API key", []string{"HYPER_API_KEY"})},
		Models: hyperModels(),
		Single: openaiCompletionsStreams{},
	})
}

// CommandCodeProvider builds the Command Code provider (commandcode/index.ts
// registerCommandCode): Claude models over anthropic-messages from the base
// URL minus /v1, everything else over openai-completions.
func CommandCodeProvider() *ai.Provider {
	return ai.CreateProvider(ai.CreateProviderOptions{
		ID: "commandcode", Name: "Command Code", BaseURL: "https://api.commandcode.ai/provider/v1",
		Auth:   ai.ProviderAuth{APIKey: ai.EnvApiKeyAuth("Command Code API key", []string{"COMMAND_CODE_API_KEY"})},
		Models: commandCodeModels(),
		ByAPI: map[string]ai.ProviderStreams{
			ai.APIOpenAICompletions: openaiCompletionsStreams{},
			ai.APIAnthropicMessages: anthropicMessagesStreams{},
		},
	})
}

// ExtensionProviders builds every extension provider, in ExtensionProviderIDs
// order.
func ExtensionProviders() []*ai.Provider {
	return []*ai.Provider{HyperProvider(), CommandCodeProvider()}
}
