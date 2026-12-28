package ai

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of auth/oauth/github-copilot.ts: the GitHub Copilot device flow, the
// Copilot token exchange, and the account model policy handling.

// GitHubCopilotClientID is the pi OAuth client id (upstream decodes it from
// base64).
const GitHubCopilotClientID = "Iv1.b507a08c87ecfe98"

// CopilotAPIVersion is the GitHub API version the flow requests.
const CopilotAPIVersion = "2026-06-01"

// GitHubCopilotHeaders are the Copilot client headers.
var GitHubCopilotHeaders = map[string]string{
	"User-Agent":             "GitHubCopilotChat/0.35.0",
	"Editor-Version":         "vscode/1.107.0",
	"Editor-Plugin-Version":  "copilot-chat/0.35.0",
	"Copilot-Integration-Id": "vscode-chat",
}

// COPILOTEnterpriseKey / COPILOTModelsKey are the credential extra fields.
const (
	CopilotEnterpriseURLKey  = "enterpriseUrl"
	CopilotAvailableModelKey = "availableModelIds"
	// CopilotAvailableClassifierModelKey records the decision models the
	// account may call, kept apart from the picker list (upstream
	// credential.availableClassifierModelIds).
	CopilotAvailableClassifierModelKey = "availableClassifierModelIds"
)

// NormalizeGitHubDomain turns a URL or bare domain into a hostname.
func NormalizeGitHubDomain(input string) (string, bool) {
	trimmed := JSTrim(input)
	if trimmed == "" {
		return "", false
	}
	candidate := trimmed
	if !strings.Contains(trimmed, "://") {
		candidate = "https://" + trimmed
	}
	// D820: WHATWG's parser treats a backslash as "/" while reading the
	// authority of a special scheme, so "https://github.com\\" names
	// github.com and "https://github.com\\@evil.com" is github.com with a path.
	// Go's url.Parse refuses the character, which reported a perfectly usable
	// enterprise URL as invalid.
	candidate = strings.ReplaceAll(candidate, string('\\'), "/")
	// The reference does `new URL(...).hostname` for ANY parseable URL, not only
	// http(s): "ftp://github.com" still names github.com. It fails only when the
	// URL does not parse or has no host at all ("file:///etc"). WHATWG also
	// recovers a scheme-only prefix ("https:///host"), which Go leaves hostless.
	parsed, err := url.Parse(candidate)
	if err != nil {
		return "", false
	}
	// WHATWG's "special" schemes (file:, ws:, wss:) always take a host slot, so
	// "file:///etc" has NO hostname and its /// is a path. Only the other schemes
	// recover a host from a scheme-only prefix.
	scheme := strings.ToLower(parsed.Scheme)
	if parsed.Hostname() == "" && scheme != "file" && scheme != "ws" && scheme != "wss" {
		_, after, ok := strings.Cut(candidate, ":")
		if !ok {
			return "", false
		}
		remainder := strings.TrimLeft(strings.ReplaceAll(after, string('\\'), "/"), "/")
		if remainder == "" {
			return "", false
		}
		parsed, err = url.Parse(strings.SplitN(candidate, ":", 2)[0] + "://" + remainder)
		if err != nil {
			return "", false
		}
	}
	// `new URL` refuses a port above 65535 while parsing, so the reference's
	// normalizeDomain returns null and the caller reports an invalid enterprise
	// URL. Go keeps the port and Hostname() drops it, which silently accepted the
	// domain and dropped the port (D706).
	if port := parsed.Port(); port != "" {
		number, portErr := strconv.Atoi(port)
		if portErr != nil || number < 0 || number > 65535 {
			return "", false
		}
	}
	hostname := parsed.Hostname()
	if hostname == "" {
		return "", false
	}
	// WHATWG hostnames are lowercased and IDNA-encoded; Go's url.Hostname
	// preserves case and Unicode.
	hostname = normalizeWHATWGHostname(hostname)
	if hostname == "" {
		return "", false
	}
	// WHATWG keeps the brackets around an IPv6 literal
	// (new URL("https://[::1]/").hostname is "[::1]"), and the caller builds
	// "https://" + domain, so dropping them yields an unusable URL.
	if strings.Contains(hostname, ":") {
		hostname = "[" + hostname + "]"
	}
	return hostname, true
}

// GitHubCopilotURLs are the per-domain endpoints.
type GitHubCopilotURLs struct {
	DeviceCodeURL   string
	AccessTokenURL  string
	CopilotTokenURL string
}

// githubCopilotURLsBuilder and githubCopilotBaseURLBuilder are overridable so
// tests can point the flow at a local server (upstream mocks fetch).
var (
	githubCopilotURLsBuilder    = GitHubCopilotURLsFor
	githubCopilotBaseURLBuilder = GetGitHubCopilotBaseURL
)

// GitHubCopilotURLsFor builds the endpoints for a GitHub domain.
func GitHubCopilotURLsFor(domain string) GitHubCopilotURLs {
	return GitHubCopilotURLs{
		DeviceCodeURL:   "https://" + domain + "/login/device/code",
		AccessTokenURL:  "https://" + domain + "/login/oauth/access_token",
		CopilotTokenURL: "https://api." + domain + "/copilot_internal/v2/token",
	}
}

// GetBaseURLFromCopilotToken extracts the proxy endpoint from a Copilot token
// (`proxy-ep=proxy.individual.githubcopilot.com;` -> https://api.individual...).
func GetBaseURLFromCopilotToken(token string) (string, bool) {
	// The reference matches /proxy-ep=([^;]+)/, which skips an empty value and
	// keeps looking, so "proxy-ep=;proxy-ep=host;" resolves to host. Cutting at
	// the first occurrence and giving up on an empty value lost that endpoint
	// and fell back to the public host or the enterprise one (D626).
	rest := token
	var proxyHost string
	for {
		_, after, ok := strings.Cut(rest, "proxy-ep=")
		if !ok {
			return "", false
		}
		host, _, _ := strings.Cut(after, ";")
		if host != "" {
			proxyHost = host
			break
		}
		rest = after
	}
	// proxy.xxx -> api.xxx
	apiHost := proxyHost
	if rest, ok := strings.CutPrefix(apiHost, "proxy."); ok {
		apiHost = "api." + rest
	}
	return "https://" + apiHost, true
}

// GetGitHubCopilotBaseURL resolves the API base URL for a token and optional
// enterprise domain.
func GetGitHubCopilotBaseURL(token, enterpriseDomain string) string {
	if token != "" {
		if fromToken, ok := GetBaseURLFromCopilotToken(token); ok {
			return fromToken
		}
	}
	if enterpriseDomain != "" {
		return "https://copilot-api." + enterpriseDomain
	}
	return "https://api.individual.githubcopilot.com"
}

// CopilotModelCatalog is the parsed account model list.
type CopilotModelCatalog struct {
	AvailableModelIDs []string
	// ClassifierModelIDs are the decision models the account may call. The
	// reference keeps them apart from the picker list, because they are never
	// picker-enabled (upstream classifierModelIds).
	ClassifierModelIDs []string
	PolicyModelIDs     []string
}

// builtinCopilotModelIDs is the set of catalog model ids the policy fallback
// checks (upstream GITHUB_COPILOT_MODELS).
//
// It is built on first use rather than at package init. GetBuiltinModels
// decodes the whole embedded catalog (every model of every provider), so a
// package-level call here made every process start pay for it — measured at
// 49 ms clock and 41,295 allocations in the `ai` init task, on the 924 KB
// models_catalog.json, before main ran and even for `--version`. The set is
// identical, just later; nothing else in the package reads the catalog at init.
var (
	builtinCopilotModelIDsOnce sync.Once
	builtinCopilotModelIDsSet  map[string]bool
)

func builtinCopilotModelIDs() map[string]bool {
	builtinCopilotModelIDsOnce.Do(func() {
		ids := map[string]bool{}
		for _, model := range GetBuiltinModels("github-copilot") {
			ids[model.ID] = true
		}
		builtinCopilotModelIDsSet = ids
	})
	return builtinCopilotModelIDsSet
}

// ParseGitHubCopilotModelCatalog parses the Copilot models response
// (upstream parseGitHubCopilotModelCatalog).
func ParseGitHubCopilotModelCatalog(raw map[string]any, allowPolicyFallback bool) (*CopilotModelCatalog, error) {
	data, ok := raw["data"].([]any)
	if !ok {
		return nil, errors.New("Invalid Copilot models response")
	}
	type accountModel struct {
		id             string
		capabilityType string
		pickerEnabled  bool
		policyState    string
	}
	var accountModels []accountModel
	for _, item := range data {
		record, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id, ok := record["id"].(string)
		if !ok {
			continue
		}
		capabilityType := ""
		if capabilities, ok := record["capabilities"].(map[string]any); ok {
			if supports, ok := capabilities["supports"].(map[string]any); ok {
				if toolCalls, present := supports["tool_calls"].(bool); present && !toolCalls {
					continue
				}
			}
			capabilityType, _ = capabilities["type"].(string)
		}
		state := ""
		if policy, ok := record["policy"].(map[string]any); ok {
			state, _ = policy["state"].(string)
		}
		accountModels = append(accountModels, accountModel{
			id:             id,
			capabilityType: capabilityType,
			pickerEnabled:  record["model_picker_enabled"] == true,
			policyState:    state,
		})
	}

	// Decision models are never picker-enabled; the catalog lists the ones the
	// account can call under capabilities.type "decisions".
	var classifierModelIDs []string
	for _, model := range accountModels {
		if model.capabilityType == "decisions" && model.policyState != "disabled" {
			classifierModelIDs = append(classifierModelIDs, model.id)
		}
	}
	var pickerModelIDs []string
	for _, model := range accountModels {
		if model.pickerEnabled && model.policyState != "disabled" {
			pickerModelIDs = append(pickerModelIDs, model.id)
		}
	}
	usePolicyFallback := allowPolicyFallback && len(pickerModelIDs) == 0
	available := pickerModelIDs
	if len(pickerModelIDs) == 0 && allowPolicyFallback {
		available = nil
		for _, model := range accountModels {
			if model.policyState == "enabled" {
				available = append(available, model.id)
			}
		}
	}

	// Upstream always yields an array, so an account with no picker models
	// stores [] and not null.
	if available == nil {
		available = []string{}
	}
	var policyModelIDs []string
	for _, model := range accountModels {
		if model.policyState != "unconfigured" {
			continue
		}
		if !builtinCopilotModelIDs()[model.id] {
			continue
		}
		if model.pickerEnabled || usePolicyFallback {
			policyModelIDs = append(policyModelIDs, model.id)
		}
	}
	return &CopilotModelCatalog{
		AvailableModelIDs:  available,
		ClassifierModelIDs: classifierModelIDs,
		PolicyModelIDs:     policyModelIDs,
	}, nil
}

// CopilotRetryPolicy bounds the rate-limit retry loop.
type CopilotRetryPolicy struct {
	MaxRetries   int
	MaxElapsedMS int64
}

// FetchWithCopilotRateLimitRetry retries 429 responses within a budget
// (upstream fetchWithRateLimitRetry).
func FetchWithCopilotRateLimitRetry(
	ctx context.Context,
	requestURL string,
	buildRequest func(ctx context.Context) (*http.Request, error),
	policy CopilotRetryPolicy,
) (result *http.Response, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	retryBudget := time.Duration(0)
	deadline := time.Time{}
	if policy.MaxRetries > 0 && policy.MaxElapsedMS > 0 {
		if err := jsnum.CheckAbortSignalTimeout(policy.MaxElapsedMS); err != nil {
			return nil, err
		}
		retryBudget = jsnum.TimeoutDuration(policy.MaxElapsedMS)
		deadline = time.Now().Add(time.Duration(policy.MaxElapsedMS) * time.Millisecond)
	}
	if retryBudget > 0 {
		var cancelBudget context.CancelFunc
		ctx, cancelBudget = context.WithTimeout(ctx, retryBudget)
		defer func() {
			if result == nil {
				cancelBudget()
			} else {
				// The shared budget also covers the returned response body.
				result.Body = &cancelOnCloseBody{ReadCloser: result.Body, cancel: cancelBudget}
			}
		}()
	}

	for retry := 0; ; retry++ {
		requestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		request, err := buildRequest(requestCtx)
		if err != nil {
			cancel()
			return nil, err
		}
		response, err := doFetchRequest(request)
		if err != nil {
			cancel()
			return nil, err
		}
		// Headers do not finish the response. Keep the attempt budget alive
		// until the caller consumes and closes the body, or we discard it.
		response.Body = &cancelOnCloseBody{ReadCloser: response.Body, cancel: cancel}
		if response.StatusCode != http.StatusTooManyRequests || retry == policy.MaxRetries {
			return response, nil
		}

		delay := time.Duration(500*(1<<retry)) * time.Millisecond
		if retryAfter := response.Header.Get("retry-after"); retryAfter != "" {
			// Upstream uses Number.parseFloat: a numeric prefix counts, a
			// non-finite result gives up on the retry, and only a value with no
			// numeric prefix falls back to the HTTP-date form.
			if seconds, ok := parseJSFloatPrefix(retryAfter); ok {
				if math.IsNaN(seconds) || math.IsInf(seconds, 0) {
					return response, nil
				}
				delay = retryHeaderDelay(max(seconds*1000, 0))
			} else if when, err := parseHTTPDateLikeDateParse(retryAfter); err == nil {
				delay = max(time.Until(when), 0)
			} else {
				return response, nil
			}
		}
		delay = max(delay, 0)
		if !deadline.IsZero() && delay >= time.Until(deadline) {
			return response, nil
		}
		// Cancel an abandoned rate-limit body without waiting for its bytes.
		_ = response.Body.Close()
		if err := oauthRetrySleep(ctx, delay, "Login cancelled"); err != nil {
			return nil, err
		}
	}
}

// FetchGitHubCopilotModels lists the account's models (upstream
// fetchGitHubCopilotModels).
func FetchGitHubCopilotModels(ctx context.Context, copilotToken, enterpriseDomain string, policy CopilotRetryPolicy) (*CopilotModelCatalog, error) {
	baseURL := githubCopilotBaseURLBuilder(copilotToken, enterpriseDomain)
	// Some Individual accounts report false for every picker flag despite
	// explicit enabled policies, so the fallback is limited to that endpoint.
	allowPolicyFallback := baseURL == "https://api.individual.githubcopilot.com"
	response, err := FetchWithCopilotRateLimitRetry(ctx, baseURL+"/models", func(requestCtx context.Context) (*http.Request, error) {
		request, err := http.NewRequestWithContext(requestCtx, http.MethodGet, baseURL+"/models", nil)
		if err != nil {
			return nil, err
		}
		request.Header.Set("Accept", "application/json")
		request.Header.Set("Authorization", "Bearer "+copilotToken)
		for name, value := range GitHubCopilotHeaders {
			request.Header.Set(name, value)
		}
		request.Header.Set("X-GitHub-Api-Version", CopilotAPIVersion)
		return request, nil
	}, policy)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := readCopilotJSONBody(response)
	if err != nil {
		return nil, err
	}
	payload, object, decodeErr := decodeCopilotJSONObject(raw)
	if decodeErr != nil {
		return nil, decodeErr
	}
	if !object {
		return nil, errors.New("Invalid Copilot models response")
	}
	return ParseGitHubCopilotModelCatalog(payload, allowPolicyFallback)
}

// GitHubDeviceCodeResponse is one device authorization.
type GitHubDeviceCodeResponse struct {
	DeviceCode      string
	UserCode        string
	VerificationURI string
	IntervalSeconds *float64
	ExpiresIn       int
}

// StartGitHubDeviceFlow starts the GitHub device authorization.
func StartGitHubDeviceFlow(ctx context.Context, domain string) (*GitHubDeviceCodeResponse, error) {
	urls := githubCopilotURLsBuilder(domain)
	form := url.Values{}
	form.Set("client_id", GitHubCopilotClientID)
	form.Set("scope", "read:user")
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, urls.DeviceCodeURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("User-Agent", "GitHubCopilotChat/0.35.0")
	response, err := doBoundedRequest(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := readCopilotJSONBody(response)
	if err != nil {
		return nil, err
	}
	data, object, decodeErr := decodeCopilotJSONObject(raw)
	if decodeErr != nil {
		return nil, decodeErr
	}
	if !object {
		return nil, errors.New("Invalid device code response")
	}
	// The reference's field test is `typeof x !== "string"`, so an empty string
	// is a valid field; only a missing or wrong-typed member is rejected. An
	// empty verification_uri is caught by the trusted-URL check just below
	// (URL.canParse("") is false), as it is upstream (D626).
	deviceCode, deviceCodeOK := data["device_code"].(string)
	userCode, userCodeOK := data["user_code"].(string)
	verificationURI, verificationURIOK := data["verification_uri"].(string)
	expiresIn, hasExpiry := data["expires_in"].(float64)
	intervalRaw, hasInterval := data["interval"]
	if !deviceCodeOK || !userCodeOK || !verificationURIOK || !hasExpiry {
		return nil, errors.New("Invalid device code response fields")
	}
	_, trustedVerificationURI, trusted := normalizeOAuthHTTPURL(verificationURI)
	if !trusted {
		return nil, errors.New("Untrusted verification_uri in device code response")
	}
	device := &GitHubDeviceCodeResponse{
		DeviceCode: deviceCode, UserCode: userCode, VerificationURI: trustedVerificationURI,
		ExpiresIn: jsnum.ToInt(expiresIn),
	}
	if hasInterval {
		interval, ok := intervalRaw.(float64)
		if !ok {
			return nil, errors.New("Invalid device code response fields")
		}
		device.IntervalSeconds = &interval
	}
	return device, nil
}

// PollForGitHubAccessToken polls the GitHub access-token endpoint.
func PollForGitHubAccessToken(ctx context.Context, domain string, device *GitHubDeviceCodeResponse) (string, error) {
	urls := githubCopilotURLsBuilder(domain)
	expiresIn := device.ExpiresIn
	return PollOAuthDeviceCodeFlow(OAuthDeviceCodePollOptions[string]{
		IntervalSeconds:     device.IntervalSeconds,
		ExpiresInSeconds:    &expiresIn,
		WaitBeforeFirstPoll: true,
		Ctx:                 ctx,
		Poll: func() (OAuthDeviceCodePollResult[string], error) {
			form := url.Values{}
			form.Set("client_id", GitHubCopilotClientID)
			form.Set("device_code", device.DeviceCode)
			form.Set("grant_type", deviceCodeGrantType)
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, urls.AccessTokenURL, strings.NewReader(form.Encode()))
			if err != nil {
				return OAuthDeviceCodePollResult[string]{Status: "failed", Message: err.Error()}, nil
			}
			request.Header.Set("Accept", "application/json")
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			request.Header.Set("User-Agent", "GitHubCopilotChat/0.35.0")
			response, err := doBoundedRequest(request)
			if err != nil {
				return OAuthDeviceCodePollResult[string]{Status: "failed", Message: err.Error()}, nil
			}
			defer func() { _ = response.Body.Close() }()
			raw, readErr := readCappedDocument(response.Body, oauthDocumentBodyLimit)
			if response.StatusCode < 200 || response.StatusCode >= 300 {
				return OAuthDeviceCodePollResult[string]{Status: "failed", Message: fmt.Sprintf("%d %s: %s", response.StatusCode, http.StatusText(response.StatusCode), string(raw))}, nil
			}
			if readErr != nil {
				return OAuthDeviceCodePollResult[string]{Status: "failed", Message: readErr.Error()}, nil
			}
			payload, object, decodeErr := decodeCopilotJSONObject(raw)
			if decodeErr != nil {
				return OAuthDeviceCodePollResult[string]{Status: "failed", Message: decodeErr.Error()}, nil
			}
			if !object {
				payload = map[string]any{}
			}
			if accessToken, ok := payload["access_token"].(string); ok && accessToken != "" {
				return OAuthDeviceCodePollResult[string]{Status: "complete", Value: accessToken}, nil
			}
			if errorCode, ok := payload["error"].(string); ok {
				description, _ := payload["error_description"].(string)
				switch errorCode {
				case "authorization_pending":
					return OAuthDeviceCodePollResult[string]{Status: "pending"}, nil
				case "slow_down":
					result := OAuthDeviceCodePollResult[string]{Status: "slow_down"}
					if interval, ok := payload["interval"].(float64); ok {
						result.IntervalSeconds = &interval
					}
					return result, nil
				default:
					suffix := ""
					if description != "" {
						suffix = ": " + description
					}
					return OAuthDeviceCodePollResult[string]{
						Status: "failed", Message: "Device flow failed: " + errorCode + suffix,
					}, nil
				}
			}
			return OAuthDeviceCodePollResult[string]{Status: "failed", Message: "Invalid device token response"}, nil
		},
	})
}

// RefreshGitHubCopilotAccessToken exchanges a GitHub token for a Copilot token
// (upstream refreshGitHubCopilotAccessToken).
func RefreshGitHubCopilotAccessToken(ctx context.Context, refreshToken, enterpriseDomain string) (*OAuthCredential, error) {
	domain := cmp.Or(enterpriseDomain, "github.com")
	urls := githubCopilotURLsBuilder(domain)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, urls.CopilotTokenURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+refreshToken)
	for name, value := range GitHubCopilotHeaders {
		request.Header.Set(name, value)
	}
	response, err := doBoundedRequest(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := readCopilotJSONBody(response)
	if err != nil {
		return nil, err
	}
	payload, object, decodeErr := decodeCopilotJSONObject(raw)
	if decodeErr != nil {
		return nil, decodeErr
	}
	if !object {
		return nil, errors.New("Invalid Copilot token response")
	}
	token, _ := payload["token"].(string)
	expiresAt, hasExpiry := payload["expires_at"].(float64)
	if token == "" || !hasExpiry {
		return nil, errors.New("Invalid Copilot token response fields")
	}
	extra := map[string]json.RawMessage{}
	// Upstream stores enterpriseUrl only when a domain was given; JSON.stringify
	// drops the key for github.com, so an empty value is not written.
	if enterpriseDomain != "" {
		extra[CopilotEnterpriseURLKey] = jsonRawString(enterpriseDomain)
	}
	return &OAuthCredential{
		Refresh: refreshToken,
		Access:  token,
		Expires: oauthExpiryFromUnixSeconds(expiresAt, 5*60*1000),
		Extra:   extra}, nil
}

// RefreshGitHubCopilotToken refreshes the Copilot token and its model list.
func RefreshGitHubCopilotToken(ctx context.Context, refreshToken, enterpriseDomain string) (*OAuthCredential, error) {
	credentials, err := RefreshGitHubCopilotAccessToken(ctx, refreshToken, enterpriseDomain)
	if err != nil {
		return nil, err
	}
	catalog, err := FetchGitHubCopilotModels(ctx, credentials.Access, enterpriseDomain, CopilotRetryPolicy{})
	if err != nil {
		return nil, err
	}
	if credentials.Extra == nil {
		credentials.Extra = map[string]json.RawMessage{}
	}
	credentials.Extra[CopilotAvailableModelKey] = jsonRawStringSlice(catalog.AvailableModelIDs)
	credentials.Extra[CopilotAvailableClassifierModelKey] = jsonRawStringSlice(catalog.ClassifierModelIDs)
	return credentials, nil
}

// EnableGitHubCopilotModel enables one model for the account (upstream
// enableGitHubCopilotModel).
func EnableGitHubCopilotModel(ctx context.Context, token, modelID, enterpriseDomain string) (bool, error) {
	baseURL := githubCopilotBaseURLBuilder(token, enterpriseDomain)
	response, err := FetchWithCopilotRateLimitRetry(ctx, baseURL+"/models/"+modelID+"/policy",
		func(requestCtx context.Context) (*http.Request, error) {
			request, err := http.NewRequestWithContext(requestCtx, http.MethodPost,
				baseURL+"/models/"+modelID+"/policy", strings.NewReader(`{"state":"enabled"}`))
			if err != nil {
				return nil, err
			}
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Authorization", "Bearer "+token)
			for name, value := range GitHubCopilotHeaders {
				request.Header.Set(name, value)
			}
			request.Header.Set("openai-intent", "chat-policy")
			request.Header.Set("x-interaction-type", "chat-policy")
			return request, nil
		}, CopilotRetryPolicy{MaxRetries: 2, MaxElapsedMS: 5000})
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return false, err
		}
		return false, nil
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusTooManyRequests {
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		return false, fmt.Errorf("%d %s: %s", response.StatusCode, http.StatusText(response.StatusCode), string(raw))
	}
	return response.StatusCode < 400, nil
}

// EnableGitHubCopilotModels enables the requested models, stopping at the first
// failure (upstream enableGitHubCopilotModels).
func EnableGitHubCopilotModels(ctx context.Context, token string, modelIDs []string, enterpriseDomain string) ([]string, error) {
	var enabled []string
	for _, modelID := range modelIDs {
		ok, err := EnableGitHubCopilotModel(ctx, token, modelID, enterpriseDomain)
		if err != nil {
			if ctx != nil && ctx.Err() != nil {
				return enabled, err
			}
			break
		}
		if ok {
			enabled = append(enabled, modelID)
		}
	}
	return enabled, nil
}

// LoginGitHubCopilot runs the Copilot login (upstream loginGitHubCopilot).
func LoginGitHubCopilot(interaction *AuthInteraction) (*OAuthCredential, error) {
	if interaction == nil {
		return nil, errAuthInteractionRequired
	}
	ctx := interaction.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	input, err := interaction.Prompt(AuthPrompt{
		Type:        AuthPromptText,
		Message:     "GitHub Enterprise URL/domain (blank for github.com)",
		Placeholder: "company.ghe.com",
	})
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, errLoginCancelled
	}
	trimmed := JSTrim(input)
	enterpriseDomain, valid := NormalizeGitHubDomain(input)
	if trimmed != "" && !valid {
		return nil, errors.New("Invalid GitHub Enterprise URL/domain")
	}
	domain := cmp.Or(enterpriseDomain, "github.com")

	device, err := StartGitHubDeviceFlow(ctx, domain)
	if err != nil {
		return nil, err
	}
	if interaction.Notify != nil {
		event := AuthEvent{
			Type: AuthEventDeviceCode, UserCode: device.UserCode,
			VerificationURI: device.VerificationURI, ExpiresSeconds: device.ExpiresIn,
		}
		if device.IntervalSeconds != nil {
			event.IntervalSeconds = *device.IntervalSeconds
		}
		interaction.Notify(event)
	}

	githubAccessToken, err := PollForGitHubAccessToken(ctx, domain, device)
	if err != nil {
		return nil, err
	}
	credentials, err := RefreshGitHubCopilotAccessToken(ctx, githubAccessToken, enterpriseDomain)
	if err != nil {
		return nil, err
	}
	catalog, err := FetchGitHubCopilotModels(ctx, credentials.Access, enterpriseDomain,
		CopilotRetryPolicy{MaxRetries: 2, MaxElapsedMS: 5000})
	if err != nil {
		return nil, err
	}
	var enabledModelIDs []string
	if len(catalog.PolicyModelIDs) > 0 {
		if interaction.Notify != nil {
			interaction.Notify(AuthEvent{Type: AuthEventProgress, Message: "Enabling models..."})
		}
		var enableErr error
		enabledModelIDs, enableErr = EnableGitHubCopilotModels(ctx, credentials.Access, catalog.PolicyModelIDs, enterpriseDomain)
		// Upstream rethrows a model-enable failure only when the login signal
		// aborted; other failures are best-effort and leave the credential.
		if enableErr != nil && ctx.Err() != nil {
			return nil, enableErr
		}
	}
	merged := append([]string{}, catalog.AvailableModelIDs...)
	for _, modelID := range enabledModelIDs {
		if !slices.Contains(merged, modelID) {
			merged = append(merged, modelID)
		}
	}
	if credentials.Extra == nil {
		credentials.Extra = map[string]json.RawMessage{}
	}
	credentials.Extra[CopilotAvailableModelKey] = jsonRawStringSlice(merged)
	credentials.Extra[CopilotAvailableClassifierModelKey] = jsonRawStringSlice(catalog.ClassifierModelIDs)
	if enterpriseDomain != "" {
		credentials.Extra[CopilotEnterpriseURLKey] = jsonRawString(enterpriseDomain)
	}
	return credentials, nil
}

// GitHubCopilotOAuth is the Copilot OAuth auth definition (upstream
// githubCopilotOAuth).
func GitHubCopilotOAuth() *OAuthAuth {
	return &OAuthAuth{
		Name:           "GitHub Copilot",
		IsSubscription: true,
		LoginLabel:     "Sign in with GitHub Copilot",
		Login:          LoginGitHubCopilot,
		Refresh: func(ctx context.Context, credential *OAuthCredential) (*OAuthCredential, error) {
			if credential == nil {
				return nil, errCredentialRequired
			}
			return RefreshGitHubCopilotToken(ctx, credential.Refresh, copilotEnterpriseDomain(credential))
		},
		ToAuth: func(credential *OAuthCredential) (*ModelAuth, error) {
			if credential == nil {
				return nil, errCredentialRequired
			}
			return &ModelAuth{
				APIKey:  credential.Access,
				BaseURL: GetGitHubCopilotBaseURL(credential.Access, copilotEnterpriseDomain(credential)),
			}, nil
		},
	}
}

// copilotEnterpriseDomain reads the enterprise domain from a credential.
func copilotEnterpriseDomain(credential *OAuthCredential) string {
	if credential == nil || credential.Extra == nil {
		return ""
	}
	raw, ok := credential.Extra[CopilotEnterpriseURLKey]
	if !ok {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil || value == "" {
		return ""
	}
	domain, ok := NormalizeGitHubDomain(value)
	if !ok {
		return ""
	}
	return domain
}

func jsonRawString(value string) json.RawMessage {
	encoded, err := MarshalJSON(value)
	if err != nil {
		return json.RawMessage(`""`)
	}
	return encoded
}

func jsonRawStringSlice(values []string) json.RawMessage {
	encoded, err := MarshalJSON(values)
	if err != nil {
		return json.RawMessage(`[]`)
	}
	return encoded
}

// decodeCopilotJSONObject decodes a response body like JSON.parse: a number
// outside float64 range becomes ±Infinity instead of discarding the document
// (D840). Arrays are objects in JavaScript, so they yield an empty record;
// null and scalars are not objects.
func decodeCopilotJSONObject(raw []byte) (map[string]any, bool, error) {
	value, err := decodeOrderedJSON(raw)
	if err != nil {
		return nil, false, err
	}
	switch decoded := jsAnyValue(value).(type) {
	case map[string]any:
		return decoded, true, nil
	case []any:
		return map[string]any{}, true, nil
	default:
		return nil, false, nil
	}
}

// readCopilotJSONBody reads a capped response body, failing a non-OK status
// with its status line and body text first (the response half of upstream
// github-copilot.ts fetchJson).
func readCopilotJSONBody(response *http.Response) ([]byte, error) {
	raw, readErr := readCappedDocument(response.Body, oauthDocumentBodyLimit)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("%d %s: %s", response.StatusCode, http.StatusText(response.StatusCode), string(raw))
	}
	return raw, readErr
}
