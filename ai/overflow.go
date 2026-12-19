package ai

import (
	"regexp"
	"slices"
	"strings"
)

// Port of packages/ai/src/utils/overflow.ts: context-overflow detection.

// compileOverflowPattern translates the ASCII-only /i patterns used upstream.
// JS without /u never folds non-ASCII letters into ASCII (unlike RE2).
func compileOverflowPattern(pattern string) *regexp.Regexp {
	pattern = strings.TrimPrefix(pattern, "(?i)")
	var out strings.Builder
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		if c == '\\' && i+1 < len(pattern) {
			i++
			if pattern[i] == 's' {
				out.WriteString(`[\t\n\v\f\r \x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}]`)
			} else if pattern[i] == 'S' {
				out.WriteString(`[^\t\n\v\f\r \x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}]`)
			} else {
				out.WriteByte(c)
				out.WriteByte(pattern[i])
			}
		} else if c == '.' {
			out.WriteString(`[^\n\r\x{2028}\x{2029}]`)
		} else if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			out.WriteByte('[')
			out.WriteByte(c | 32)
			out.WriteByte(c &^ 32)
			out.WriteByte(']')
		} else {
			out.WriteByte(c)
		}
	}
	return regexp.MustCompile(out.String())
}

// requestTooLargePattern is upstream's /(?<![a-z0-9_])request_too_large(?![a-z0-9_])/i.
// RE2 has no lookaround, so the boundaries are consumed.
func requestTooLargePattern() *regexp.Regexp {
	core := compileOverflowPattern(`request_too_large`).String()
	return regexp.MustCompile(`(?:^|[^A-Za-z0-9_])` + core + `(?:[^A-Za-z0-9_]|$)`)
}

// overflowPatterns match error messages returned when the input exceeds the
// model's context window.
var overflowPatterns = []*regexp.Regexp{
	compileOverflowPattern(`(?i)prompt (?:is )?too long`),                                                                     // Anthropic and z.ai token overflow
	compileOverflowPattern(`(?i)prompt exceeds max length`),                                                                   // z.ai CN endpoint token overflow (3dd803d7e)
	requestTooLargePattern(),                                                                                                  // Anthropic request byte-size error code, not a longer identifier (pi v1.6.1)
	compileOverflowPattern(`(?i)input is too long for requested model`),                                                       // Amazon Bedrock
	compileOverflowPattern(`(?i)exceeds the context window`),                                                                  // OpenAI (Completions & Responses API)
	compileOverflowPattern(`(?i)exceeds (?:the )?(?:model'?s )?maximum context length(?: of [0-9,]+ tokens?|\s*\([0-9,]+\))`), // OpenAI-compatible proxies (LiteLLM)
	compileOverflowPattern(`(?i)context window exceeded`),                                                                     // LiteLLM pre-call check (pi v1.5.0)
	compileOverflowPattern(`(?i)input token count.*exceeds the maximum`),                                                      // Google (Gemini)
	compileOverflowPattern(`(?i)maximum prompt length is [0-9]+`),                                                             // xAI (Grok)
	compileOverflowPattern(`(?i)reduce the length of the messages`),                                                           // Groq
	compileOverflowPattern(`(?i)maximum context length is [0-9]+ tokens`),                                                     // OpenRouter (most backends)
	compileOverflowPattern(`(?i)exceeds (?:the )?maximum allowed input length of [0-9,]+ tokens?`),                            // OpenRouter/Poolside
	compileOverflowPattern(`(?i)input \([0-9]+ tokens\) is longer than the model'?s context length \([0-9]+ tokens\)`),        // Together AI
	compileOverflowPattern(`(?i)exceeds the limit of [0-9]+`),                                                                 // GitHub Copilot
	compileOverflowPattern(`(?i)exceeds the available context size`),                                                          // llama.cpp server
	compileOverflowPattern(`(?i)greater than the context length`),                                                             // LM Studio
	compileOverflowPattern(`(?i)context window exceeds limit`),                                                                // MiniMax
	compileOverflowPattern(`(?i)exceeded model token limit`),                                                                  // Kimi For Coding
	compileOverflowPattern(`(?i)too large for model with [0-9]+ maximum context length`),                                      // Mistral
	compileOverflowPattern(`(?i)prompt has [0-9,]+ tokens?, but the configured context size is [0-9,]+ tokens?`),              // DS4 server
	compileOverflowPattern(`(?i)model_context_window_exceeded`),                                                               // z.ai non-standard finish_reason surfaced as error text
	compileOverflowPattern(`(?i)prompt too long; exceeded (?:max )?context length`),                                           // Ollama explicit overflow error
	compileOverflowPattern(`(?i)range of input length should be`),                                                             // DashScope / Qwen Token Plan
	compileOverflowPattern(`(?i)context[_ ]length[_ ]exceeded`),                                                               // Generic fallback
	compileOverflowPattern(`(?i)too many tokens`),                                                                             // Generic fallback
	compileOverflowPattern(`(?i)token limit exceeded`),                                                                        // Generic fallback
	// OpenCode Go reports its 48 MiB request body cap as HTTP 400. The "Upstream
	// request failed" prefix also matches the transient
	// `upstream.?request.?failed` retry pattern, so this must win and compact
	// instead of resending the same oversized request (#12625, pi v1.8.0 e2e8a4fb2).
	compileOverflowPattern(`(?i)decoded body exceeds [0-9]+ bytes`),
	// HTTP 413 means request-size overflow regardless of provider or body text.
	// Match raw SDK errors and formatProviderError's prefix, not a status
	// mentioned in the body (upstream v1.4.0 73f8de80b).
	compileOverflowPattern(`(?i)^(?:[\w -]+ API error \(413\):|413(?:\s|:|$))`),
}

// cerebrasBodylessOverflowPattern matches Cerebras' bodyless 400/413.
var cerebrasBodylessOverflowPattern = compileOverflowPattern(`(?i)^4(?:00|13)\s*(?:status code)?\s*\(no body\)`)

// nonOverflowPatterns indicate non-overflow errors (rate limiting, server
// errors) that must not be treated as overflow even when they also match an
// overflow pattern.
var nonOverflowPatterns = []*regexp.Regexp{
	compileOverflowPattern(`(?i)^(Throttling error|Service unavailable):`), // AWS Bedrock non-overflow errors
	compileOverflowPattern(`(?i)rate limit`),                               // Generic rate limiting
	compileOverflowPattern(`(?i)too many requests`),                        // Generic HTTP 429 style
}

// IsContextOverflow reports whether an assistant message represents a context
// overflow. contextWindow enables the silent-overflow and length-stop cases;
// pass 0 to skip them.
func IsContextOverflow(message *AssistantMessage, contextWindow int64) bool {
	if message == nil {
		return false
	}

	// Case 1: an error message matching an overflow pattern.
	if message.StopReason == StopError && message.ErrorMessage != nil && *message.ErrorMessage != "" {
		text := *message.ErrorMessage
		isNonOverflow := slices.ContainsFunc(nonOverflowPatterns, func(pattern *regexp.Regexp) bool {
			return pattern.MatchString(text)
		})
		if !isNonOverflow {
			for _, pattern := range overflowPatterns {
				if pattern.MatchString(text) {
					return true
				}
			}
			if message.Provider == "cerebras" && cerebrasBodylessOverflowPattern.MatchString(text) {
				return true
			}
		}
	}

	// Case 2: silent overflow (z.ai style): success with usage beyond the window.
	// Add in float space, as the reference's JavaScript Numbers do: int64
	// addition can wrap a near-range provider value negative and hide overflow.
	if contextWindow > 0 && message.StopReason == StopStop {
		inputTokens := float64(message.Usage.Input) + float64(message.Usage.CacheRead)
		if inputTokens > float64(contextWindow) {
			return true
		}
	}

	// Case 3: length-stop overflow (Xiaomi MiMo style): the server truncates
	// oversized input to fill the window, leaving no room for output.
	if contextWindow > 0 && message.StopReason == StopLength && message.Usage.Output == 0 {
		inputTokens := float64(message.Usage.Input) + float64(message.Usage.CacheRead)
		if inputTokens >= float64(contextWindow)*0.99 {
			return true
		}
	}

	return false
}

// IsRecoverableLength reports whether a length stop ended below the intended
// output limit, which permits one bounded compact-and-retry attempt.
// desiredMaxOutput must be the original limit before any context clamping.
func IsRecoverableLength(message *AssistantMessage, desiredMaxOutput int64) bool {
	if message == nil {
		return false
	}
	return message.StopReason == StopLength && desiredMaxOutput > 0 && message.Usage.Output < desiredMaxOutput
}

// GetOverflowPatterns exposes the overflow patterns (for tests).
func GetOverflowPatterns() []*regexp.Regexp {
	return append([]*regexp.Regexp{}, overflowPatterns...)
}
