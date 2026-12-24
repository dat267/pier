package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/dat267/pier/ai"
)

// Extension providers: providers registered alongside the built-in ones so the
// settings' default model resolves. Ground truth:
//
// Port of hyper/catalog.ts + hyper/index.ts (~/.pi/agent/extensions/providers;
// Charm Hyper, https://hyper.charm.land/v1, HYPER_API_KEY,
// openai-completions) and commandcode/catalog.ts + commandcode/index.ts
// (Command Code, https://api.commandcode.ai/provider/v1, COMMAND_CODE_API_KEY,
// Claude models over anthropic-messages from the base URL minus /v1).
// OpenDesign follows the official client (open-design cf58d38 vela) on
// https://amr-link.open-design.ai/v1 with a live /v1/models refresh.

// ExtensionProviderIDs are the providers added beyond upstream's built-ins.
var ExtensionProviderIDs = []string{"hyper", "commandcode", "opendesign"}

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
			ContextWindow:    1000000, MaxTokens: 524288,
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
			ContextWindow:    262144, MaxTokens: 131072,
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
			ContextWindow:    1048576, MaxTokens: 65536,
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
			ContextWindow:    1000000, MaxTokens: 524288,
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
		{
			ID: "meta/muse-ember-1.1", Name: "Muse Ember 1.1", API: ai.APIOpenAICompletions, Provider: "commandcode",
			BaseURL:          "https://api.commandcode.ai/provider/v1",
			Reasoning:        true,
			ThinkingLevelMap: ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: new("max")},
			Input:            []string{"text", "image"},
			Cost:             ai.ModelCost{ModelCostRates: ai.ModelCostRates{Input: 0.07, Output: 0.35, CacheRead: 0.002, CacheWrite: 0.0}},
			ContextWindow:    1048576, MaxTokens: 524288,
			Compat: &ai.ModelCompat{
				OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
					SupportsReasoningEffort: new(true), MaxTokensField: new("max_tokens")},
			},
		},
	}
}

// OpenDesign provider follows the official client (open-design cf58d38): the
// vela CLI configures OpenCode with @ai-sdk/openai-compatible against the Link
// /v1 endpoint, discovers GET /v1/models, and sends the AMR attribution
// headers. The context window is context_length (the model's window, matching
// pi's opendesign extension catalog); metadata.context_budget is only the
// client's lower working budget. models.json below is the snapshot of that
// endpoint; the runtime refresh replaces it with the live list. A persisted
// models-store overlay is ignored so an old budget-sized catalog cannot
// override the compiled limits.

const (
	openDesignBaseURL             = "https://amr-link.open-design.ai/v1"
	openDesignDefaultOutputTokens = int64(128000)
)

// openDesignCatalogRecord is one entry of the Link /v1/models response.
type openDesignCatalogRecord struct {
	ID                  string
	ContextLength       int64
	MaxCompletionTokens int64
	SupportsReasoning   bool
	InputModalities     []string
	ContextBudget       int64
	OutputBudget        int64
}

// openDesignCatalog is the compiled-in /v1/models snapshot (testdata/opendesign/models.json).
var openDesignCatalog = []openDesignCatalogRecord{
	{ID: "claude-haiku-5.5", ContextLength: 1000000, MaxCompletionTokens: 128000, SupportsReasoning: false, InputModalities: []string{"text", "image", "file"}, ContextBudget: 228000, OutputBudget: 128000},
	{ID: "deepseek-v4-flash", ContextLength: 1048000, MaxCompletionTokens: 32000, SupportsReasoning: true, InputModalities: []string{"text"}, ContextBudget: 232000, OutputBudget: 32000},
	{ID: "deepseek-v4-flash-vision-exp", ContextLength: 1048000, MaxCompletionTokens: 32000, SupportsReasoning: true, InputModalities: []string{"text", "image"}, ContextBudget: 232000, OutputBudget: 32000},
	{ID: "deepseek-v4-pro", ContextLength: 1048000, MaxCompletionTokens: 128000, SupportsReasoning: true, InputModalities: []string{"text"}, ContextBudget: 328000, OutputBudget: 128000},
	{ID: "deepseek-v4.1-flash", ContextLength: 1048000, MaxCompletionTokens: 128000, SupportsReasoning: true, InputModalities: []string{"text", "image"}, ContextBudget: 328000, OutputBudget: 128000},
	{ID: "deepseek-v4.1-flash-1214", ContextLength: 1048000, MaxCompletionTokens: 32000, SupportsReasoning: true, InputModalities: []string{"text", "image"}, ContextBudget: 232000, OutputBudget: 32000},
	{ID: "deepseek-v4.1-flash-eco", ContextLength: 1048000, MaxCompletionTokens: 128000, SupportsReasoning: true, InputModalities: []string{"text"}, ContextBudget: 328000, OutputBudget: 128000},
	{ID: "deepseek-v4.1-flash-eco-1214", ContextLength: 1048000, MaxCompletionTokens: 128000, SupportsReasoning: true, InputModalities: []string{"text"}, ContextBudget: 328000, OutputBudget: 128000},
	{ID: "glm-5.3-flash", ContextLength: 1048000, MaxCompletionTokens: 32000, SupportsReasoning: true, InputModalities: []string{"text", "image", "video"}, ContextBudget: 232000, OutputBudget: 32000},
	{ID: "glm-5.3-flashx", ContextLength: 1000000, MaxCompletionTokens: 32000, SupportsReasoning: true, InputModalities: []string{"text", "image", "file", "video"}, ContextBudget: 232000, OutputBudget: 32000},
	{ID: "glm-5.4", ContextLength: 1048000, MaxCompletionTokens: 32000, SupportsReasoning: true, InputModalities: []string{"text"}, ContextBudget: 232000, OutputBudget: 32000},
	{ID: "gpt-6-luna", ContextLength: 1050000, MaxCompletionTokens: 128000, SupportsReasoning: true, InputModalities: []string{"text", "image", "file"}, ContextBudget: 400000, OutputBudget: 128000},
	{ID: "kimi-k2.7-code", ContextLength: 262000, MaxCompletionTokens: 32000, SupportsReasoning: false, InputModalities: []string{"text", "image"}, ContextBudget: 232000, OutputBudget: 32000},
	{ID: "magi-2", ContextLength: 0, MaxCompletionTokens: 0, SupportsReasoning: false, InputModalities: []string{"text", "image"}},
	{ID: "mimo-v2.6-flash", ContextLength: 1048000, MaxCompletionTokens: 32000, SupportsReasoning: false, InputModalities: []string{"text", "image", "audio", "video"}, ContextBudget: 232000, OutputBudget: 32000},
	{ID: "mimo-v2.6-pro", ContextLength: 1048000, MaxCompletionTokens: 32000, SupportsReasoning: false, InputModalities: []string{"text", "image", "audio", "video"}, ContextBudget: 232000, OutputBudget: 32000},
	{ID: "minimax-m3.1-flash", ContextLength: 1000000, MaxCompletionTokens: 0, SupportsReasoning: false, InputModalities: []string{"text", "image", "video"}},
	{ID: "minimax-m4", ContextLength: 1000000, MaxCompletionTokens: 32000, SupportsReasoning: false, InputModalities: []string{"text"}, ContextBudget: 232000, OutputBudget: 32000},
	{ID: "muse-ember-1.1", ContextLength: 1048000, MaxCompletionTokens: 128000, SupportsReasoning: true, InputModalities: []string{"text", "image"}, ContextBudget: 328000, OutputBudget: 128000},
}

// openDesignPricing holds the base rates from the public model-prices endpoint
// (testdata/opendesign/prices.json). The official client does not need rates;
// pier keeps them for usage cost estimates.
var openDesignPricing = map[string]ai.ModelCostRates{
	"claude-haiku-5.5":             {Input: 0.1, Output: 0.5, CacheRead: 0.01, CacheWrite: 0.125},
	"deepseek-v4-flash":            {Input: 0.44, Output: 1.32, CacheRead: 0.014, CacheWrite: 0.0},
	"deepseek-v4-flash-vision-exp": {Input: 0.44, Output: 1.32, CacheRead: 0.014, CacheWrite: 0.0},
	"deepseek-v4-pro":              {Input: 1.32, Output: 3.96, CacheRead: 0.044, CacheWrite: 0.0},
	"deepseek-v4.1-flash":          {Input: 0.3, Output: 1.2, CacheRead: 0.006, CacheWrite: 0.0},
	"deepseek-v4.1-flash-1214":     {Input: 0.3, Output: 1.2, CacheRead: 0.006, CacheWrite: 0.0},
	"deepseek-v4.1-flash-eco":      {Input: 0.3, Output: 1.2, CacheRead: 0.006, CacheWrite: 0.0},
	"deepseek-v4.1-flash-eco-1214": {Input: 0.3, Output: 1.2, CacheRead: 0.006, CacheWrite: 0.0},
	"glm-5.3-flash":                {Input: 0.075, Output: 0.25, CacheRead: 0.015, CacheWrite: 0.0},
	"glm-5.3-flashx":               {Input: 0.37, Output: 1.25, CacheRead: 0.075, CacheWrite: 0.0},
	"glm-5.4":                      {Input: 1.4, Output: 4.4, CacheRead: 0.26, CacheWrite: 0.0},
	"gpt-6-luna":                   {Input: 0.1, Output: 0.5, CacheRead: 0.01, CacheWrite: 0.125},
	"kimi-k2.7-code":               {Input: 0.95, Output: 4.0, CacheRead: 0.19, CacheWrite: 0.0},
	"mimo-v2.6-flash":              {Input: 0.14, Output: 0.28, CacheRead: 0.0028, CacheWrite: 0.0},
	"mimo-v2.6-pro":                {Input: 0.435, Output: 0.87, CacheRead: 0.0036, CacheWrite: 0.0},
	"minimax-m3.1-flash":           {Input: 0.15, Output: 0.6, CacheRead: 0.015, CacheWrite: 0.0},
	"minimax-m4":                   {Input: 0.8, Output: 3.1, CacheRead: 0.05, CacheWrite: 0.0},
	"muse-ember-1.1":               {Input: 0.1, Output: 0.5, CacheRead: 0.004, CacheWrite: 0.125},
}

func openDesignHeaders() map[string]string {
	return map[string]string{
		"X-AMR-Client-Source": "standalone",
		"X-AMR-Request-Role":  "primary",
	}
}

// openDesignInput maps the official client's normalized modalities onto pier's
// Model.Input, which only models text and image messages.
func openDesignInput(modalities []string) []string {
	input := []string{"text"}
	if slices.Contains(modalities, "image") {
		input = append(input, "image")
	}
	return input
}

func openDesignThinkingLevelMap(id string) ai.ThinkingLevelMap {
	switch id {
	case "deepseek-v4-flash", "deepseek-v4-flash-vision-exp", "deepseek-v4-pro",
		"deepseek-v4.1-flash", "deepseek-v4.1-flash-1214", "deepseek-v4.1-flash-eco", "deepseek-v4.1-flash-eco-1214",
		"glm-5.3-flash", "glm-5.3-flashx", "glm-5.4":
		return ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: nil, ai.ThinkHigh: new("high"), ai.ThinkXHigh: nil, ai.ThinkMax: new("max")}
	case "gpt-6-luna", "muse-ember-1.1":
		return ai.ThinkingLevelMap{ai.ThinkOff: nil, ai.ThinkMinimal: nil, ai.ThinkLow: new("low"), ai.ThinkMedium: new("medium"), ai.ThinkHigh: new("high"), ai.ThinkXHigh: new("xhigh"), ai.ThinkMax: new("max")}
	}
	return nil
}

func newOpenDesignModel(record openDesignCatalogRecord) *ai.Model {
	contextWindow := record.ContextLength
	if contextWindow <= 0 {
		contextWindow = record.ContextBudget
	}
	maxTokens := record.OutputBudget
	if maxTokens <= 0 {
		maxTokens = record.MaxCompletionTokens
	}
	if maxTokens <= 0 {
		maxTokens = openDesignDefaultOutputTokens
	}
	reasoning := record.SupportsReasoning
	var thinking ai.ThinkingLevelMap
	if reasoning {
		thinking = openDesignThinkingLevelMap(record.ID)
	}
	return &ai.Model{
		ID: record.ID, Name: record.ID, API: ai.APIOpenAICompletions, Provider: "opendesign",
		BaseURL:          openDesignBaseURL,
		Reasoning:        reasoning,
		ThinkingLevelMap: thinking,
		Input:            openDesignInput(record.InputModalities),
		Cost:             ai.ModelCost{ModelCostRates: openDesignPricing[record.ID]},
		ContextWindow:    contextWindow,
		MaxTokens:        maxTokens,
		Headers:          openDesignHeaders(),
		Compat: &ai.ModelCompat{
			OpenAICompletions: &ai.OpenAICompletionsCompat{SupportsStore: new(false), SupportsDeveloperRole: new(false),
				SupportsReasoningEffort: new(reasoning), MaxTokensField: new("max_tokens")},
		},
	}
}

// openDesignModels is the compiled-in OpenDesign catalog.
func openDesignModels() []*ai.Model {
	models := make([]*ai.Model, 0, len(openDesignCatalog))
	for _, record := range openDesignCatalog {
		models = append(models, newOpenDesignModel(record))
	}
	return models
}

type openDesignModelEntry struct {
	ID                  string `json:"id"`
	ContextLength       int64  `json:"context_length"`
	MaxCompletionTokens int64  `json:"max_completion_tokens"`
	SupportsReasoning   bool   `json:"supports_reasoning"`
	Architecture        struct {
		InputModalities []string `json:"input_modalities"`
	} `json:"architecture"`
	Metadata struct {
		ContextBudget int64 `json:"context_budget"`
		OutputBudget  int64 `json:"output_budget"`
	} `json:"metadata"`
}

type openDesignModelsResponse struct {
	Data []openDesignModelEntry `json:"data"`
}

// fetchOpenDesignModels mirrors the official client's GET /v1/models refresh.
func fetchOpenDesignModels(refresh *ai.RefreshModelsContext) ([]*ai.Model, error) {
	baseURL := openDesignBaseURL
	ctx := context.Background()
	if refresh != nil {
		if refresh.BaseURL != "" {
			baseURL = refresh.BaseURL
		}
		if refresh.Ctx != nil {
			ctx = refresh.Ctx
		}
	}
	requestURL := strings.TrimRight(baseURL, "/") + "/models"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("X-AMR-Client-Source", "standalone")
	request.Header.Set("X-AMR-Request-Role", "primary")
	if refresh != nil && refresh.Credential != nil && refresh.Credential.APIKey != nil && refresh.Credential.APIKey.Key != "" {
		request.Header.Set("Authorization", "Bearer "+refresh.Credential.APIKey.Key)
	}
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("OpenDesign models request failed with status %d: %s", response.StatusCode, strings.TrimSpace(string(raw)))
	}
	if readErr != nil {
		return nil, readErr
	}
	var payload openDesignModelsResponse
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("OpenDesign models response: %w", err)
	}
	models := make([]*ai.Model, 0, len(payload.Data))
	for _, entry := range payload.Data {
		if entry.ID == "" {
			continue
		}
		models = append(models, newOpenDesignModel(openDesignCatalogRecord{
			ID:                  entry.ID,
			ContextLength:       entry.ContextLength,
			MaxCompletionTokens: entry.MaxCompletionTokens,
			SupportsReasoning:   entry.SupportsReasoning,
			InputModalities:     entry.Architecture.InputModalities,
			ContextBudget:       entry.Metadata.ContextBudget,
			OutputBudget:        entry.Metadata.OutputBudget,
		}))
	}
	return models, nil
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

// OpenDesignProvider builds the OpenDesign provider from the official cloud
// client's configuration: every model over openai-completions at /v1, with a
// live /v1/models refresh.
func OpenDesignProvider() *ai.Provider {
	return ai.CreateProvider(ai.CreateProviderOptions{
		ID: "opendesign", Name: "OpenDesign", BaseURL: openDesignBaseURL,
		Auth:               ai.ProviderAuth{APIKey: ai.EnvApiKeyAuth("OpenDesign API key", []string{"OPENDESIGN_API_KEY"})},
		Models:             openDesignModels(),
		FetchModels:        fetchOpenDesignModels,
		IgnoreStoredModels: true,
		ByAPI:              map[string]ai.ProviderStreams{ai.APIOpenAICompletions: openaiCompletionsStreams{}},
	})
}

// ExtensionProviders builds every extension provider, in ExtensionProviderIDs
// order.
func ExtensionProviders() []*ai.Provider {
	return []*ai.Provider{HyperProvider(), CommandCodeProvider(), OpenDesignProvider()}
}
