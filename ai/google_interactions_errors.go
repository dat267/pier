package ai

// Port of packages/ai/src/api/google-interactions-errors.ts (pi v1.10.0
// e456b5e5d): error responses of the Google AI Ultra plan endpoint turned into
// messages for the user.
//
// The message is always Google's own text, plus a hint where that text does not
// say what to do (sign in again, upgrade, switch model). Only 429s need a retry
// decision: a per-minute limit is retried, while the monthly allowance (one
// pool shared by all plan models) or a model the plan does not include must fail
// at once.

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// GoogleInteractionsError is what the user sees, and whether the request fails
// at once instead of going through the shared retry rules.
type GoogleInteractionsError struct {
	Message string
	Final   bool
}

const (
	googleInteractionsUpgradeURL  = "https://ai.dev/ultra"
	googleInteractionsGuideURL    = "https://ai.dev/connect"
	googleInteractionsSignInAgain = "Run /login to sign in again."
	// Google sends a short default Retry-After (such as 30 s) when it has no
	// reset time; only longer values are a reset.
	googleInteractionsMinResetSeconds = 300
)

var (
	// Google's allowance text, e.g. "You've reached your monthly Google AI
	// Ultra allowance in third-party apps. ...".
	googleInteractionsAllowanceMessage = compileOverflowPattern(`(?i)reached (?:your monthly|today's) .*?(?:allowance|limit)`)
	googleInteractionsSanitizedLimit   = compileOverflowPattern(`(?i)rate limit exceeded(?: for model \S+)? \((?:limit: (\d+) )?(?:tokens|requests|usage|allowance) per (?:month|day)\)`)
	googleInteractionsNotOnPlan400     = compileOverflowPattern(`(?i)not supported for per-user quota|(?:isn't|aren't) supported for this request`)
	googleInteractionsScope403         = compileOverflowPattern(`(?i)insufficient authentication scopes`)
	googleInteractionsKillSwitch403    = compileOverflowPattern(`(?i)oauth client is not authorized`)
	googleInteractionsAllowanceQuotaID = regexp.MustCompile(`Month|Per30Days|Week|PerDay`)
)

// googleInteractionsErrorBody is the parsed part of an error response the
// classifier reads.
type googleInteractionsErrorBody struct {
	message string
	// reason is ErrorInfo.reason, e.g. ACCESS_TOKEN_SCOPE_INSUFFICIENT.
	reason    string
	hasReason bool
	quota     *googleInteractionsQuota
}

// googleInteractionsQuota is the QuotaFailure violation: the allowance one when
// present, else the first.
type googleInteractionsQuota struct {
	allowance bool
	limit     float64
	hasLimit  bool
}

type googleInteractionsRateLimitKind int

const (
	googleInteractionsPerMinute googleInteractionsRateLimitKind = iota
	googleInteractionsNotOnPlan
	googleInteractionsAllowance
)

// googleInteractionsRateLimit follows the classifier in Google's partner docs
// (errors-and-limits).
type googleInteractionsRateLimit struct {
	kind googleInteractionsRateLimitKind
	// explained: Google's own text says the allowance is used up and what to do.
	explained    bool
	resetSeconds float64
	hasReset     bool
}

// ClassifyGoogleInteractionsError classifies a non-2xx response into Google's
// message plus a hint, and whether a 429 must not be retried.
func ClassifyGoogleInteractionsError(status int, headers http.Header, body, modelID string) GoogleInteractionsError {
	parsed := parseGoogleInteractionsErrorBody(body)
	message := func(hint string) string {
		parts := make([]string, 0, 3)
		for _, part := range []string{strconv.Itoa(status), parsed.message, hint} {
			if part != "" {
				parts = append(parts, part)
			}
		}
		return strings.Join(parts, " ")
	}

	if status == 429 {
		limit := classifyGoogleInteractionsRateLimit(parsed, headers)
		switch limit.kind {
		case googleInteractionsPerMinute:
			return GoogleInteractionsError{Message: message(""), Final: false}
		case googleInteractionsNotOnPlan:
			return GoogleInteractionsError{Message: message(googleInteractionsNotOnPlanHint(modelID)), Final: true}
		case googleInteractionsAllowance:
			resetsIn := ""
			if limit.hasReset {
				resetsIn = googleInteractionsFormatDuration(limit.resetSeconds)
			}
			learnMore := "Learn more: " + googleInteractionsGuideURL
			var hint string
			if limit.explained {
				// Google's text is kept as the explanation; the reset time and
				// the guide link are the parts it lacks.
				parts := []string{}
				if resetsIn != "" {
					parts = append(parts, "Resets in "+resetsIn+".")
				}
				parts = append(parts, learnMore)
				hint = strings.Join(parts, " ")
			} else {
				text := "Monthly Google AI Ultra allowance reached"
				if resetsIn != "" {
					text += " (resets in " + resetsIn + ")"
				}
				hint = text + ". Use a Gemini API key until then. " + learnMore
			}
			return GoogleInteractionsError{Message: message(hint), Final: true}
		}
	}
	return GoogleInteractionsError{Message: message(googleInteractionsHintFor(status, parsed, modelID)), Final: false}
}

func classifyGoogleInteractionsRateLimit(parsed googleInteractionsErrorBody, headers http.Header) googleInteractionsRateLimit {
	wait, hasWait := googleInteractionsRetryAfter(headers)
	allowanceMessage := googleInteractionsAllowanceMessage.MatchString(parsed.message)
	sanitized := googleInteractionsSanitizedLimit.FindStringSubmatch(parsed.message)
	// A tier-upgrade text with no retry time is Google's zero-limit answer for
	// a model or feature outside the plan.
	upgradeOnly := strings.Contains(parsed.message, "Please upgrade your tier") &&
		!strings.Contains(parsed.message, "Please retry in") && !hasWait
	zeroLimit := len(sanitized) > 1 && sanitized[1] == "0"
	quotaZero := parsed.quota != nil && parsed.quota.hasLimit && parsed.quota.limit == 0
	if zeroLimit || (!allowanceMessage && (quotaZero || upgradeOnly)) {
		return googleInteractionsRateLimit{kind: googleInteractionsNotOnPlan}
	}
	if allowanceMessage || len(sanitized) > 0 || (parsed.quota != nil && parsed.quota.allowance) ||
		(hasWait && wait >= googleInteractionsMinResetSeconds) {
		return googleInteractionsRateLimit{
			kind:         googleInteractionsAllowance,
			explained:    allowanceMessage,
			resetSeconds: wait,
			hasReset:     hasWait && wait >= googleInteractionsMinResetSeconds,
		}
	}
	return googleInteractionsRateLimit{kind: googleInteractionsPerMinute}
}

func googleInteractionsHintFor(status int, parsed googleInteractionsErrorBody, modelID string) string {
	if status == 400 && googleInteractionsNotOnPlan400.MatchString(parsed.message) {
		return googleInteractionsNotOnPlanHint(modelID)
	}
	if status == 401 {
		return googleInteractionsSignInAgain
	}
	// Flat error bodies carry no ErrorInfo, so Google's classifier also
	// matches the message.
	if status == 403 && (parsed.reason == "ACCESS_TOKEN_SCOPE_INSUFFICIENT" || googleInteractionsScope403.MatchString(parsed.message)) {
		return googleInteractionsSignInAgain
	}
	// Our project's API is disabled or the client is blocked (the kill
	// switch); the user cannot fix that.
	if status == 403 && (parsed.reason == "SERVICE_DISABLED" || googleInteractionsKillSwitch403.MatchString(parsed.message)) {
		return "The Google AI Ultra plan is currently unavailable in Pi."
	}
	if status == 402 || status == 403 {
		return "Your Google account does not have an eligible Google AI Ultra plan. Upgrade at " +
			googleInteractionsUpgradeURL + ", or use a Gemini API key."
	}
	return ""
}

// googleInteractionsNotOnPlanHint marks the message as not retryable for the
// agent-level retry.
func googleInteractionsNotOnPlanHint(modelID string) string {
	return modelID + " is not available on the Google AI Ultra plan. Choose another model."
}

// googleInteractionsFormatDuration renders "12d 4h", "5h 18m" or "7m",
// rounded up to whole minutes.
func googleInteractionsFormatDuration(seconds float64) string {
	totalMinutes := int64(math.Ceil(seconds / 60))
	days := totalMinutes / 1440
	hours := (totalMinutes % 1440) / 60
	minutes := totalMinutes % 60
	if days > 0 {
		return fmt.Sprintf("%dd %dh", days, hours)
	}
	if hours > 0 {
		return fmt.Sprintf("%dh %dm", hours, minutes)
	}
	return fmt.Sprintf("%dm", minutes)
}

// googleInteractionsRetryAfter reads Retry-After the way Number() does; a
// missing, non-finite or negative value is no reset.
func googleInteractionsRetryAfter(headers http.Header) (float64, bool) {
	values, ok := headers[http.CanonicalHeaderKey("retry-after")]
	if !ok || len(values) == 0 {
		return 0, false
	}
	value := googleInteractionsJSNumber(values[0])
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 {
		return 0, false
	}
	return value, true
}

// googleInteractionsJSNumber parses a number the way JavaScript's Number()
// does for the shapes a header carries; unparsable text is NaN.
func googleInteractionsJSNumber(text string) float64 {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0
	}
	sign := ""
	digits := trimmed
	if strings.HasPrefix(digits, "+") || strings.HasPrefix(digits, "-") {
		sign, digits = digits[:1], digits[1:]
	}
	if len(digits) > 2 && (strings.HasPrefix(digits, "0x") || strings.HasPrefix(digits, "0X")) {
		if value, err := strconv.ParseUint(digits[2:], 16, 64); err == nil {
			if sign == "-" {
				return -float64(value)
			}
			return float64(value)
		}
		return math.NaN()
	}
	value, err := strconv.ParseFloat(trimmed, 64)
	if err != nil {
		return math.NaN()
	}
	return value
}

// parseGoogleInteractionsErrorBody reads message, ErrorInfo.reason and the
// quota violation from any of the three body shapes: a JSON object, a JSON
// array of google.rpc.Status objects, and an SSE "event: error" frame. It falls
// back to the raw text.
func parseGoogleInteractionsErrorBody(body string) googleInteractionsErrorBody {
	trimmed := strings.TrimSpace(body)
	jsonText := trimmed
	if !strings.HasPrefix(trimmed, "{") && !strings.HasPrefix(trimmed, "[") {
		jsonText = ""
		for line := range strings.SplitSeq(trimmed, "\n") {
			if strings.HasPrefix(line, "data:") {
				jsonText = strings.TrimSpace(line[len("data:"):])
				break
			}
		}
	}
	var parsed any
	if jsonText == "" || json.Unmarshal([]byte(jsonText), &parsed) != nil {
		return googleInteractionsErrorBody{message: trimmed}
	}
	first := parsed
	if list, ok := parsed.([]any); ok && len(list) > 0 {
		first = list[0]
	}
	object, ok := first.(map[string]any)
	if !ok {
		return googleInteractionsErrorBody{message: trimmed}
	}
	errorObject, ok := object["error"].(map[string]any)
	if !ok {
		return googleInteractionsErrorBody{message: trimmed}
	}
	message, ok := errorObject["message"].(string)
	if !ok {
		return googleInteractionsErrorBody{message: trimmed}
	}
	result := googleInteractionsErrorBody{message: message}
	details, _ := errorObject["details"].([]any)
	var violation any
	foundViolation := false
	for _, raw := range details {
		detail, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		kind := fmt.Sprint(detail["@type"])
		if !result.hasReason && strings.HasSuffix(kind, "google.rpc.ErrorInfo") {
			if reason, ok := detail["reason"].(string); ok {
				result.reason, result.hasReason = reason, true
			}
		}
		if !foundViolation && strings.HasSuffix(kind, "google.rpc.QuotaFailure") {
			violations, _ := detail["violations"].([]any)
			if len(violations) > 0 {
				violation, foundViolation = violations[0], true
				for _, candidate := range violations {
					if googleInteractionsIsAllowanceQuota(candidate) {
						violation = candidate
						break
					}
				}
			}
		}
	}
	if foundViolation {
		quota := &googleInteractionsQuota{allowance: googleInteractionsIsAllowanceQuota(violation)}
		if fields, ok := violation.(map[string]any); ok {
			if value, present := fields["quotaValue"]; present {
				quota.limit, quota.hasLimit = googleInteractionsQuotaLimit(value)
			}
		}
		result.quota = quota
	}
	return result
}

func googleInteractionsIsAllowanceQuota(violation any) bool {
	fields, ok := violation.(map[string]any)
	if !ok {
		return false
	}
	quotaID, ok := fields["quotaId"].(string)
	return ok && googleInteractionsAllowanceQuotaID.MatchString(quotaID)
}

// googleInteractionsQuotaLimit reads quotaValue, which JSON carries as a
// number or an int64 string.
func googleInteractionsQuotaLimit(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return 0, false
		}
		return typed, true
	case string:
		if strings.TrimSpace(typed) == "" {
			return 0, false
		}
		limit := googleInteractionsJSNumber(typed)
		if math.IsNaN(limit) || math.IsInf(limit, 0) {
			return 0, false
		}
		return limit, true
	}
	return 0, false
}
