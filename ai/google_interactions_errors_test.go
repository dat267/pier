package ai

import (
	"net/http"
	"strings"
	"testing"
)

// Port of packages/ai/test/google-interactions-errors.test.ts (pi v1.10.0
// e456b5e5d). The stream-level cases (no retry of a final error, retry of a
// per-minute 429) arrive with the Google Interactions API port.

const googleUltraAllowanceMessage = "You've reached your monthly Google AI Ultra allowance in third-party apps. Switch to a Gemini API key (https://aistudio.google.com/apikey) or wait for it to reset."

const googleUltraAllowanceBody = `{"error":{"code":"too_many_requests","message":"` + googleUltraAllowanceMessage + `"}}`

const googleUltraLearnMore = "Learn more: https://ai.dev/connect"

func classifyGoogleUltra(status int, body string, headers http.Header, modelID string) GoogleInteractionsError {
	if modelID == "" {
		modelID = "gemini-4-hydrogen"
	}
	return ClassifyGoogleInteractionsError(status, headers, body, modelID)
}

func googleUltraQuotaBody(quotaID, quotaValue string) string {
	return `{"error":{"message":"Resource exhausted.","details":[{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"` + quotaID + `","quotaValue":"` + quotaValue + `"}]}]}}`
}

const googleUltraZeroLimitBody = `{"error":{"message":"Rate limit exceeded for model gemini-4-argon (limit: 0 tokens per day)"}}`

func TestClassifyGoogleInteractionsError(t *testing.T) {
	retryAfter := func(value string) http.Header {
		return http.Header{"Retry-After": {value}}
	}

	t.Run("keeps Google's allowance text, adding only the reset (for a Retry-After of 5 minutes or more) and the guide", func(t *testing.T) {
		got := classifyGoogleUltra(429, googleUltraAllowanceBody, retryAfter("1050000"), "")
		want := GoogleInteractionsError{
			Message: "429 " + googleUltraAllowanceMessage + " Resets in 12d 3h. " + googleUltraLearnMore,
			Final:   true,
		}
		if got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
		// Google sends a short default Retry-After when it has no reset time.
		got = classifyGoogleUltra(429, googleUltraAllowanceBody, retryAfter("30"), "")
		want = GoogleInteractionsError{Message: "429 " + googleUltraAllowanceMessage + " " + googleUltraLearnMore, Final: true}
		if got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	})

	t.Run("explains the allowance itself when Google's text does not", func(t *testing.T) {
		reached := "Monthly Google AI Ultra allowance reached"
		hint := "Use a Gemini API key until then. " + googleUltraLearnMore
		got := classifyGoogleUltra(429, googleUltraQuotaBody("GenerateTokensPer30DaysPerUser", "1000000"), nil, "")
		if want := "429 Resource exhausted. " + reached + ". " + hint; got.Message != want || !got.Final {
			t.Errorf("quota violation = %+v, want %q final", got, want)
		}
		sanitized := `{"error":{"message":"Rate limit exceeded (usage per month)"}}`
		if got := classifyGoogleUltra(429, sanitized, nil, ""); !strings.Contains(got.Message, reached) || !got.Final {
			t.Errorf("sanitized text = %+v, want the allowance explanation", got)
		}
		plain := `{"error":{"message":"Too many requests."}}`
		got = classifyGoogleUltra(429, plain, retryAfter("19104"), "")
		if want := "429 Too many requests. " + reached + " (resets in 5h 19m). " + hint; got.Message != want || !got.Final {
			t.Errorf("long retry-after = %+v, want %q final", got, want)
		}
	})

	t.Run("reports a limit of zero as a model the plan does not include", func(t *testing.T) {
		hint := "gemini-4-hydrogen is not available on the Google AI Ultra plan. Choose another model."
		got := classifyGoogleUltra(429, googleUltraQuotaBody("GenerateRequestsPerMinutePerUserPerModel", "0"), nil, "")
		if want := "429 Resource exhausted. " + hint; got.Message != want || !got.Final {
			t.Errorf("zero quota = %+v, want %q final", got, want)
		}
		got = classifyGoogleUltra(429, googleUltraZeroLimitBody, nil, "")
		if want := "429 Rate limit exceeded for model gemini-4-argon (limit: 0 tokens per day) " + hint; got.Message != want || !got.Final {
			t.Errorf("zero limit = %+v, want %q final", got, want)
		}
		upgrade := `{"error":{"message":"Quota exceeded. Please upgrade your tier."}}`
		got = classifyGoogleUltra(429, upgrade, nil, "")
		if want := "429 Quota exceeded. Please upgrade your tier. " + hint; got.Message != want || !got.Final {
			t.Errorf("upgrade tier = %+v, want %q final", got, want)
		}
	})

	t.Run("leaves a per-minute 429 to the shared retry rules", func(t *testing.T) {
		body := `{"error":{"message":"Too many requests."}}`
		got := classifyGoogleUltra(429, body, nil, "")
		if want := (GoogleInteractionsError{Message: "429 Too many requests.", Final: false}); got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
		if got := classifyGoogleUltra(429, body, retryAfter("30"), ""); got.Final {
			t.Errorf("short retry-after = %+v, want retryable", got)
		}
	})

	t.Run("reports models outside the plan", func(t *testing.T) {
		classify400 := func(message string) string {
			body := `{"error":{"message":"` + message + `","code":"invalid_request"}}`
			return classifyGoogleUltra(400, body, nil, "gemini-4-argon").Message
		}
		hint := "gemini-4-argon is not available on the Google AI Ultra plan. Choose another model."
		if got, want := classify400("Model gemini-4-argon is not supported for per-user quota requests."), "400 Model gemini-4-argon is not supported for per-user quota requests. "+hint; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		if got, want := classify400("Model gemini-4-argon isn't supported for this request."), "400 Model gemini-4-argon isn't supported for this request. "+hint; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("asks to sign in again on 401 bodies sent as JSON arrays", func(t *testing.T) {
		body := `[{"error":{"code":401,"message":"Request had invalid authentication credentials.","status":"UNAUTHENTICATED"}}]`
		if got, want := classifyGoogleUltra(401, body, nil, "").Message, "401 Request had invalid authentication credentials. Run /login to sign in again."; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})

	t.Run("tells scope, disabled-service and plan errors apart", func(t *testing.T) {
		errorInfo := func(reason string) string {
			return `[{"error":{"code":403,"message":"Permission denied.","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"` + reason + `"}]}}]`
		}
		if got, want := classifyGoogleUltra(403, errorInfo("ACCESS_TOKEN_SCOPE_INSUFFICIENT"), nil, "").Message, "403 Permission denied. Run /login to sign in again."; got != want {
			t.Errorf("scope = %q, want %q", got, want)
		}
		scopes := `{"error":{"message":"Request had insufficient authentication scopes."}}`
		if got, want := classifyGoogleUltra(403, scopes, nil, "").Message, "403 Request had insufficient authentication scopes. Run /login to sign in again."; got != want {
			t.Errorf("message scope = %q, want %q", got, want)
		}
		if got, want := classifyGoogleUltra(403, errorInfo("SERVICE_DISABLED"), nil, "").Message, "403 Permission denied. The Google AI Ultra plan is currently unavailable in Pi."; got != want {
			t.Errorf("disabled = %q, want %q", got, want)
		}
		plain := `{"error":{"message":"Permission denied."}}`
		plan := "Your Google account does not have an eligible Google AI Ultra plan. Upgrade at https://ai.dev/ultra, or use a Gemini API key."
		if got, want := classifyGoogleUltra(403, plain, nil, "").Message, "403 Permission denied. "+plan; got != want {
			t.Errorf("plan = %q, want %q", got, want)
		}
	})

	t.Run("reads the message from an SSE error frame", func(t *testing.T) {
		body := "event: error\ndata: {\"error\":{\"message\":\"Function call is missing a thought_signature.\",\"code\":\"invalid_request\"},\"event_type\":\"error\"}\n\n"
		got := classifyGoogleUltra(400, body, nil, "")
		if want := (GoogleInteractionsError{Message: "400 Function call is missing a thought_signature.", Final: false}); got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
	})
}

// pi v1.10.0 23b38e60d api/google-interactions-errors.ts reads Retry-After
// with Number(): signed radix literals and numeric separators are NaN, and
// binary/octal literals are finite.
func TestGoogleInteractionsRetryAfterUsesJavaScriptNumber(t *testing.T) {
	retryAfter := func(value string) http.Header {
		return http.Header{"Retry-After": {value}}
	}
	if got, want := classifyGoogleUltra(429, ``, retryAfter("+0x200"), ""),
		(GoogleInteractionsError{Message: "429", Final: false}); got != want {
		t.Errorf("signed hex = %+v, want %+v", got, want)
	}
	if got, want := classifyGoogleUltra(429, ``, retryAfter("1_000"), ""),
		(GoogleInteractionsError{Message: "429", Final: false}); got != want {
		t.Errorf("separator = %+v, want %+v", got, want)
	}
	got := classifyGoogleUltra(429, `{"error":{"message":"Please upgrade your tier"}}`, retryAfter("0b10000000000"), "")
	want := GoogleInteractionsError{
		Message: "429 Please upgrade your tier Monthly Google AI Ultra allowance reached (resets in 18m). Use a Gemini API key until then. " + googleUltraLearnMore,
		Final:   true,
	}
	if got != want {
		t.Errorf("binary = %+v, want %+v", got, want)
	}
}

// pi v1.10.0 23b38e60d api/google-interactions-errors.ts uses JavaScript
// regexes without /u: /i folds ASCII only, `.` stops at CR/U+2028/U+2029, and
// `\S` excludes the JavaScript whitespace class (including NBSP).
func TestGoogleInteractionsErrorRegexesFollowJavaScript(t *testing.T) {
	planHint := "Your Google account does not have an eligible Google AI Ultra plan. Upgrade at " +
		googleInteractionsUpgradeURL + ", or use a Gemini API key."
	scope := classifyGoogleUltra(403, `{"error":{"message":"inſufficient authentication scopes"}}`, nil, "")
	if scope.Message != "403 inſufficient authentication scopes "+planHint {
		t.Fatalf("long-s scope = %q", scope.Message)
	}
	sanitized := `{"error":{"message":"rate limit exceeded (limit: 0 requeſts per day)"}}`
	if got := classifyGoogleUltra(429, sanitized, nil, ""); got.Final || strings.Contains(got.Message, "not available") {
		t.Fatalf("long-s sanitized = %+v, want per-minute", got)
	}
	dot := `{"error":{"message":"reached your monthly x\rallowance"}}`
	if got := classifyGoogleUltra(429, dot, nil, ""); got.Final {
		t.Fatalf("CR allowance = %+v, want per-minute", got)
	}
	nbsp := `{"error":{"message":"rate limit exceeded for model foo\u00a0bar (limit: 0 requests per day)"}}`
	if got := classifyGoogleUltra(429, nbsp, nil, ""); got.Final {
		t.Fatalf("NBSP model = %+v, want per-minute", got)
	}
}

// pi v1.10.0 e456b5e5d (api/google-interactions-errors.ts classifyGoogleInteractionsError):
// the message joins status, body text and hint, dropping empty parts, so an
// empty body and an empty hint leave no double or trailing space.
func TestClassifyGoogleInteractionsErrorJoinsNonEmptyParts(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{status: 400, body: "", want: "400"},
		{status: 401, body: "", want: "401 " + googleInteractionsSignInAgain},
		{status: 402, body: "", want: "402 Your Google account does not have an eligible Google AI Ultra plan. " +
			"Upgrade at " + googleInteractionsUpgradeURL + ", or use a Gemini API key."},
	}
	for _, testCase := range cases {
		got := ClassifyGoogleInteractionsError(testCase.status, http.Header{}, testCase.body, "gemini-4-hydrogen")
		if got.Message != testCase.want {
			t.Errorf("status %d body %q: message = %q, want %q", testCase.status, testCase.body, got.Message, testCase.want)
		}
	}
}

// pi v1.10.0 23b38e60d api/google-interactions-errors.ts trims with
// String.prototype.trim(), which removes U+FEFF and keeps U+0085, and checks a
// quota string with value.trim().
func TestGoogleInteractionsErrorUsesJavaScriptTrim(t *testing.T) {
	if got, want := classifyGoogleUltra(500, "\uFEFFboom", nil, ""),
		(GoogleInteractionsError{Message: "500 boom", Final: false}); got != want {
		t.Errorf("BOM body = %+v, want %+v", got, want)
	}
	if got, want := classifyGoogleUltra(500, "boom\u0085", nil, ""),
		(GoogleInteractionsError{Message: "500 boom\u0085", Final: false}); got != want {
		t.Errorf("NEL body = %+v, want %+v", got, want)
	}
	quota := classifyGoogleUltra(429, googleUltraQuotaBody("PerDay", "\uFEFF0"), nil, "")
	hint := "gemini-4-hydrogen is not available on the Google AI Ultra plan. Choose another model."
	if want := (GoogleInteractionsError{Message: "429 Resource exhausted. " + hint, Final: true}); quota != want {
		t.Errorf("quota BOM zero = %+v, want %+v", quota, want)
	}
	if got, want := classifyGoogleUltra(429, googleUltraQuotaBody("GenerateRequestsPerMinute", "\uFEFF"), nil, ""),
		(GoogleInteractionsError{Message: "429 Resource exhausted.", Final: false}); got != want {
		t.Errorf("quota only BOM = %+v, want %+v", got, want)
	}
	body := "event: error\ndata:\uFEFF{\"error\":{\"message\":\"trimmed\"}}\n\n"
	if got, want := classifyGoogleUltra(400, body, nil, ""),
		(GoogleInteractionsError{Message: "400 trimmed", Final: false}); got != want {
		t.Errorf("BOM data line = %+v, want %+v", got, want)
	}
}

// pi v1.10.0 23b38e60d api/google-interactions-errors.ts parseErrorBody uses
// JSON.parse, which admits a number outside float64 range as Infinity, so one
// unread overflow field must not discard the error message.
func TestGoogleInteractionsErrorBodyAcceptsOutOfRangeNumbers(t *testing.T) {
	body := `{"error":{"message":"x","quota":1e400}}`
	got := classifyGoogleUltra(429, body, nil, "")
	if want := (GoogleInteractionsError{Message: "429 x", Final: false}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// pi v1.10.0 23b38e60d api/google-interactions-errors.ts reads
// headers.get("retry-after"); Fetch Headers combines repeated fields with
// ", ", so two numeric values parse as NaN rather than as the first value.
func TestGoogleInteractionsRetryAfterCombinesRepeatedHeaders(t *testing.T) {
	headers := http.Header{"Retry-After": {"600", "600"}}
	got := classifyGoogleUltra(429, "", headers, "")
	if want := (GoogleInteractionsError{Message: "429", Final: false}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// pi v1.10.0 23b38e60d api/google-interactions-errors.ts formatDuration keeps
// Math.ceil/floor in doubles, so a huge Retry-After still formats through the
// JavaScript number string rather than overflowing an integer conversion.
func TestGoogleInteractionsFormatDurationKeepsFloatMath(t *testing.T) {
	seconds := "1e21"
	got := classifyGoogleUltra(429, "", http.Header{"Retry-After": {seconds}}, "")
	want := GoogleInteractionsError{
		Message: "429 Monthly Google AI Ultra allowance reached (resets in 11574074074074074d 14h). Use a Gemini API key until then. " + googleUltraLearnMore,
		Final:   true,
	}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// pi v1.10.0 23b38e60d api/google-interactions-errors.ts parseErrorBody uses
// details.find for ErrorInfo and QuotaFailure, so the first detail of each type
// decides even when its reason is missing or its violations list is empty.
func TestGoogleInteractionsErrorDetailsUseFirstMatchingDetail(t *testing.T) {
	scope := `{"error":{"message":"x","details":[` +
		`{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":null},` +
		`{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT"}]}}`
	planHint := "Your Google account does not have an eligible Google AI Ultra plan. Upgrade at " +
		googleInteractionsUpgradeURL + ", or use a Gemini API key."
	if got, want := classifyGoogleUltra(403, scope, nil, ""),
		(GoogleInteractionsError{Message: "403 x " + planHint, Final: false}); got != want {
		t.Errorf("first ErrorInfo = %+v, want %+v", got, want)
	}
	quota := `{"error":{"message":"x","details":[` +
		`{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[]},` +
		`{"@type":"type.googleapis.com/google.rpc.QuotaFailure","violations":[{"quotaId":"PerDay","quotaValue":"0"}]}]}}`
	if got, want := classifyGoogleUltra(429, quota, nil, ""),
		(GoogleInteractionsError{Message: "429 x", Final: false}); got != want {
		t.Errorf("first QuotaFailure = %+v, want %+v", got, want)
	}
}

// pi v1.10.0 23b38e60d api/google-interactions-errors.ts parseErrorBody
// matches String(d["@type"]).endsWith(...), so a one-element array @type
// stringifies to its element and is recognized.
func TestGoogleInteractionsErrorDetailTypeUsesJavaScriptString(t *testing.T) {
	body := `{"error":{"message":"x","details":[` +
		`{"@type":["type.googleapis.com/google.rpc.ErrorInfo"],"reason":"ACCESS_TOKEN_SCOPE_INSUFFICIENT"}]}}`
	if got, want := classifyGoogleUltra(403, body, nil, ""),
		(GoogleInteractionsError{Message: "403 x Run /login to sign in again.", Final: false}); got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
