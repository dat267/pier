package ai

import (
	"bytes"
	"cmp"
	ctxpkg "context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dat267/pier/internal/jsnum"

	"github.com/dat267/pier/internal/boundedio"
)

// vertexTokenBodyLimit bounds an ADC token document: the instance-metadata
// server's or an authorized-user file's refresh endpoint. A real response is a
// fraction of a KB; the cap stops a misconfigured or hostile host from
// buffering without bound, and failing at the cap reports the protocol error
// D341 promises instead of accepting a truncated body.
const vertexTokenBodyLimit = 1 << 20

// Port of api/google-vertex.ts and the Google Application Default Credentials
// resolution its client performs.

// GoogleVertexAPIVersion is the Vertex API version the adapter targets.
const GoogleVertexAPIVersion = "v1"

// GCPVertexCredentialsMarker marks a credential-store value that stands for
// "use Application Default Credentials".
const GCPVertexCredentialsMarker = "gcp-vertex-credentials"

// GoogleVertexOptions are the Vertex stream options.
type GoogleVertexOptions struct {
	GoogleOptions
	// Project overrides the resolved Google Cloud project.
	Project string
	// Location overrides the resolved Vertex location.
	Location string
}

// StreamGoogleVertex streams a Vertex AI generateContent call
// (upstream stream).
func StreamGoogleVertex(model *Model, context TranscriptContext, options *GoogleVertexOptions) *AssistantMessageEventStream {
	googleOptions := &GoogleOptions{}
	project := ""
	location := ""
	if options != nil {
		googleOptions = &options.GoogleOptions
		project = options.Project
		location = options.Location
	}
	ctx := bgCtx()
	if googleOptions.Ctx != nil {
		ctx = googleOptions.Ctx
	}
	if googleOptions.Env == nil {
		googleOptions.Env = providerEnvMap()
	}
	if googleOptions.APIKey == "" && !googleOptions.APIKeySet {
		googleOptions.APIKey = GetProviderEnvValueOr("GOOGLE_CLOUD_API_KEY", googleOptions.Env)
	}
	if project == "" {
		project = GetProviderEnvValueOr("GOOGLE_CLOUD_PROJECT", googleOptions.Env)
		if project == "" {
			project = GetProviderEnvValueOr("GCLOUD_PROJECT", googleOptions.Env)
		}
	}
	if location == "" {
		location = GetProviderEnvValueOr("GOOGLE_CLOUD_LOCATION", googleOptions.Env)
	}
	if googleOptions.Headers == nil {
		googleOptions.Headers = ProviderHeaders{}
	}

	config := &googleStreamConfig{
		api: APIGoogleVertex,
		preflight: func(model *Model, options *GoogleOptions) error {
			if ResolveVertexAPIKey(options.APIKey) != "" {
				return nil
			}
			if project == "" {
				return errors.New("Vertex AI requires a project ID. Set GOOGLE_CLOUD_PROJECT/GCLOUD_PROJECT or pass project in options.")
			}
			if location == "" {
				return errors.New("Vertex AI requires a location. Set GOOGLE_CLOUD_LOCATION or pass location in options.")
			}
			_, err := vertexAccessToken(ctx, options.Env)
			return err
		},
		request: func(requestCtx ctxpkg.Context, model *Model, body []byte, options *GoogleOptions) (*http.Response, error) {
			requestURL, err := vertexRequestURL(model, project, location, ResolveVertexAPIKey(options.APIKey) != "")
			if err != nil {
				return nil, err
			}
			token := ""
			if ResolveVertexAPIKey(options.APIKey) == "" {
				token, err = vertexAccessToken(requestCtx, options.Env)
				if err != nil {
					return nil, err
				}
			}
			return retryVertexRequest(requestCtx, model, requestURL, body, options, token)
		},
		noFinishReasonMessage: "Google Vertex stream ended without a finish reason",
		providerName:          "Google Vertex",
	}
	return streamGoogle(model, context, googleOptions, config)
}

// ResolveVertexAPIKey returns the usable Vertex API key, or "" when the
// configured value is absent, the ADC marker, or a placeholder
// (upstream resolveApiKey).
func ResolveVertexAPIKey(apiKey string) string {
	trimmed := JSTrim(apiKey)
	if trimmed == "" || trimmed == GCPVertexCredentialsMarker || isPlaceholderAPIKey(trimmed) {
		return ""
	}
	return trimmed
}

var placeholderAPIKeyPattern = regexp.MustCompile(`^<[^>]+>$`)

func isPlaceholderAPIKey(apiKey string) bool {
	return placeholderAPIKeyPattern.MatchString(apiKey)
}

// VertexRequestURL builds the streaming endpoint for a model
// (upstream buildHttpOptions plus the SDK's URL layout).
func VertexRequestURL(model *Model, project, location string) (string, error) {
	return vertexRequestURL(model, project, location, false)
}

func vertexRequestURL(model *Model, project, location string, express bool) (string, error) {
	base := JSTrim(model.BaseURL)
	custom := ""
	if base != "" && !strings.Contains(base, "{location}") {
		custom = base
	}
	version := GoogleVertexAPIVersion
	if custom != "" && baseURLIncludesAPIVersion(custom) {
		version = ""
	}
	modelPath, err := googleVertexModelPath(model.ID)
	if err != nil {
		return "", err
	}
	// The project/location prefix is prepended only when the client has both and
	// the base URL is not a custom one: the reference sets
	// baseUrlResourceScope = COLLECTION for a custom base URL, and
	// shouldPrependVertexProjectPath returns false for that, for an absent
	// project or location, and for a path already starting with "projects/".
	prefix := ""
	if !express && custom == "" && project != "" && location != "" && !strings.HasPrefix(modelPath, "projects/") {
		prefix = fmt.Sprintf("projects/%s/locations/%s/", project, location)
	}
	path := prefix + modelPath + ":streamGenerateContent?alt=sse"
	if custom != "" {
		segments := []string{strings.TrimSuffix(custom, "/")}
		if version != "" {
			segments = append(segments, version)
		}
		segments = append(segments, path)
		return strings.Join(segments, "/"), nil
	}
	if base != "" {
		// A generated Vertex base URL is a {location} template.
		host := strings.ReplaceAll(base, "{location}", location)
		if version != "" {
			return strings.TrimSuffix(host, "/") + "/" + version + "/" + path, nil
		}
		return strings.TrimSuffix(host, "/") + "/" + path, nil
	}
	if version != "" {
		return "https://aiplatform.googleapis.com/" + version + "/" + path, nil
	}
	return "https://aiplatform.googleapis.com/" + path, nil
}

// googleVertexModelPath reproduces @google/genai tModel for Vertex requests.
func googleVertexModelPath(model string) (string, error) {
	if model == "" {
		return "", errors.New("model is required and must be a string")
	}
	if strings.Contains(model, "..") || strings.Contains(model, "?") || strings.Contains(model, "&") {
		return "", errors.New("invalid model parameter")
	}
	if strings.HasPrefix(model, "publishers/") || strings.HasPrefix(model, "projects/") || strings.HasPrefix(model, "models/") {
		return model, nil
	}
	if before, after, ok := strings.Cut(model, "/"); ok {
		publisher := before
		name := after
		if next := strings.IndexByte(name, '/'); next >= 0 {
			name = name[:next]
		}
		return "publishers/" + publisher + "/models/" + name, nil
	}
	return "publishers/google/models/" + model, nil
}

// baseURLIncludesAPIVersion reports whether a base URL already carries an API
// version segment.
func baseURLIncludesAPIVersion(baseURL string) bool {
	if parsed, err := url.Parse(baseURL); err == nil {
		return slices.ContainsFunc(strings.Split(parsed.Path, "/"), apiVersionPattern.MatchString)
	}
	return baseURLAPIVersionPattern.MatchString(baseURL)
}

// baseURLAPIVersionPattern matches an API version path segment (v1, v1beta1)
// anywhere in a base URL.
var baseURLAPIVersionPattern = regexp.MustCompile(`(?:^|/)v\d+(?:beta\d*)?(?:/|$)`)

var apiVersionPattern = regexp.MustCompile(`^v\d+(?:beta\d*)?$`)

// retryVertexRequest issues the Vertex call with the shared provider retry
// policy, reporting a failed response to OnResponse as every other provider
// does (upstream retryGoogleRequest serves both Google APIs).
func retryVertexRequest(
	ctx ctxpkg.Context,
	model *Model,
	requestURL string,
	body []byte,
	options *GoogleOptions,
	accessToken string,
) (*http.Response, error) {
	return RetryProviderRequest(ctx, func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		ApplyIdentityHeaders(req.Header, model, options.Identity)
		if accessToken != "" {
			req.Header.Set("Authorization", "Bearer "+accessToken)
		} else {
			req.Header.Set("x-goog-api-key", options.APIKey)
		}
		for name, value := range model.Headers {
			req.Header.Set(name, value)
		}
		applyProviderHeaders(req.Header, options.Headers)
		resp, err := DoProviderRequestWithIdleTimeout(req, options.TimeoutMs, options.HTTPIdleTimeoutMs)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			_ = resp.Body.Close()
			return nil, &ProviderError{
				Status: resp.StatusCode, Headers: resp.Header,
				Message: googleAPIErrorMessage(resp.StatusCode, resp.Status, resp.Header.Get("Content-Type"), raw),
			}
		}
		return resp, nil
	}, &ProviderRetryOptions{MaxRetries: options.MaxRetries, MaxRetryDelayMS: options.MaxRetryDelayMs,
		OnErrorResponse: errorResponseReporter(options.OnResponse, model)})
}

// StreamGoogleVertexSimple maps reasoning levels onto the Vertex thinking
// controls (upstream streamSimple).
func StreamGoogleVertexSimple(model *Model, context TranscriptContext, options *SimpleStreamOptions) *AssistantMessageEventStream {
	if options == nil {
		options = &SimpleStreamOptions{}
	}
	stream := NewAssistantMessageEventStream()
	go func() {
		vertexOptions := &GoogleVertexOptions{
			StreamOptions: withSimpleMaxTokens(model, context, options.StreamOptions), ToolChoice: deref(options.ToolChoice)}
		if options.Reasoning == "" {
			vertexOptions.Thinking = &GoogleThinkingOption{Enabled: false}
			forwardStream(stream, StreamGoogleVertex(model, context, vertexOptions))
			return
		}
		clamped := ClampThinkingLevel(model, options.Reasoning)
		if clamped == ThinkOff {
			vertexOptions.Thinking = &GoogleThinkingOption{Enabled: false}
			forwardStream(stream, StreamGoogleVertex(model, context, vertexOptions))
			return
		}
		resolved, err := ResolveGoogleThinkingLevel(model, clamped)
		if err != nil {
			endStreamWithError(stream, model, err.Error())
			return
		}
		if UsesGoogleThinkingLevel(model) {
			vertexOptions.Thinking = &GoogleThinkingOption{Enabled: true, Level: ToGoogleThinkingLevel(resolved)}
		} else {
			budget := GetGoogleBudget(model, resolved, options.ThinkingBudgets)
			vertexOptions.Thinking = &GoogleThinkingOption{Enabled: true, BudgetTokens: &budget}
		}
		forwardStream(stream, StreamGoogleVertex(model, context, vertexOptions))
	}()
	return stream
}

// providerEnvMap snapshots the process environment for provider env lookups.
func providerEnvMap() ProviderEnv {
	env := ProviderEnv{}
	for _, entry := range os.Environ() {
		if index := strings.Index(entry, "="); index > 0 {
			env[entry[:index]] = entry[index+1:]
		}
	}
	return env
}

// ─── Application Default Credentials ─────────────────────────────────────────

// vertexTokenCache caches minted ADC tokens per credential source.
var vertexTokenCache = struct {
	mu      sync.Mutex
	entries map[string]cachedVertexToken
}{entries: map[string]cachedVertexToken{}}

type cachedVertexToken struct {
	token       string
	expires     time.Time
	fingerprint string
}

// vertexAccessToken resolves an ADC access token: an authorized-user
// credential file (GOOGLE_APPLICATION_CREDENTIALS or the gcloud ADC file)
// refreshed against its token endpoint, or the GCE metadata server.
//
// Upstream delegates to google-auth-library, which also signs
// service-account keys and speaks workload identity; the Go port implements the
// refresh-token and metadata flows and reports the unimplemented credential
// types explicitly.
func vertexAccessToken(ctx ctxpkg.Context, env ProviderEnv) (string, error) {
	path := GetProviderEnvValueOr("GOOGLE_APPLICATION_CREDENTIALS", env)
	if path == "" {
		path = gcloudADCPath(env)
	}
	if path != "" {
		credentials, err := readAuthorizedUserCredentials(path)
		if err != nil {
			return "", err
		}
		if credentials != nil {
			return refreshAuthorizedUserToken(ctx, "authorized-user:"+path, credentials)
		}
	}
	return metadataAccessToken(ctx, env)
}

func gcloudADCPath(env ProviderEnv) string {
	configDir := GetProviderEnvValueOr("CLOUDSDK_CONFIG", env)
	if configDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		configDir = filepath.Join(home, ".config", "gcloud")
	}
	path := filepath.Join(configDir, "application_default_credentials.json")
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}

type authorizedUserCredentials struct {
	Type         string `json:"type"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RefreshToken string `json:"refresh_token"`
	TokenURI     string `json:"token_uri"`
}

// readAuthorizedUserCredentials reads a credential file, returning nil for a
// non authorized-user file (so the caller falls back to the metadata server).
func readAuthorizedUserCredentials(path string) (*authorizedUserCredentials, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("could not read Google credentials %s: %w", path, err)
	}
	var credentials authorizedUserCredentials
	if err := json.Unmarshal(raw, &credentials); err != nil {
		return nil, fmt.Errorf("could not parse Google credentials %s: %w", path, err)
	}
	switch credentials.Type {
	case "authorized_user":
		return &credentials, nil
	case "service_account":
		return nil, errors.New("service-account key files are not supported by the Go port; " +
			"use an authorized-user credential, the gcloud ADC file, or a Vertex API key")
	default:
		return nil, nil
	}
}

func refreshAuthorizedUserToken(ctx ctxpkg.Context, cacheKey string, credentials *authorizedUserCredentials) (string, error) {
	encodedCredentials, _ := json.Marshal(credentials)
	fingerprint := sha256.Sum256(encodedCredentials)
	fingerprintText := hex.EncodeToString(fingerprint[:])
	vertexTokenCache.mu.Lock()
	if cached, ok := vertexTokenCache.entries[cacheKey]; ok && cached.token != "" &&
		cached.fingerprint == fingerprintText && time.Now().Before(cached.expires) {
		vertexTokenCache.mu.Unlock()
		return cached.token, nil
	}
	vertexTokenCache.mu.Unlock()

	tokenURI := cmp.Or(credentials.TokenURI, "https://oauth2.googleapis.com/token")
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("client_id", credentials.ClientID)
	form.Set("client_secret", credentials.ClientSecret)
	form.Set("refresh_token", credentials.RefreshToken)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := doBoundedRequest(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// The body is the error message, so a capped read still says something.
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, vertexTokenBodyLimit))
		return "", &ProviderError{
			Status: resp.StatusCode, Headers: resp.Header,
			Message: fmt.Sprintf("%d %s: %s", resp.StatusCode, http.StatusText(resp.StatusCode), string(raw)),
			Body:    string(raw),
		}
	}
	// A successful token document fails at the cap and surfaces a read error,
	// as D341 requires of the other OAuth documents.
	raw, err := boundedio.ReadAll(resp.Body, vertexTokenBodyLimit)
	if err != nil {
		return "", err
	}
	return cacheVertexToken(raw, cacheKey, fingerprintText, "Google credential refresh returned no access token")
}

func vertexTokenExpiry(expiresIn int64) time.Time {
	// google-auth-library's OAuth2Client refreshes when the token has at most
	// five minutes left (DEFAULT_EAGER_REFRESH_THRESHOLD_MILLIS), so the cache
	// entry expires early by that threshold.
	const eagerRefresh = 5 * time.Minute
	maxSeconds := (math.MaxInt64 / int64(time.Second))
	if expiresIn > maxSeconds {
		return time.Now().Add(time.Duration(math.MaxInt64) - eagerRefresh)
	}
	return time.Now().Add(time.Duration(expiresIn)*time.Second - eagerRefresh)
}

func metadataAccessToken(ctx ctxpkg.Context, env ProviderEnv) (string, error) {
	host := cmp.Or(GetProviderEnvValueOr("GCE_METADATA_HOST", env), "169.254.169.254")
	requestURL := "http://" + host + "/computeMetadata/v1/instance/service-accounts/default/token"
	cacheKey := "metadata:" + host
	vertexTokenCache.mu.Lock()
	if cached, ok := vertexTokenCache.entries[cacheKey]; ok && cached.token != "" && time.Now().Before(cached.expires) {
		vertexTokenCache.mu.Unlock()
		return cached.token, nil
	}
	vertexTokenCache.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	resp, err := doBoundedRequest(req)
	if err != nil {
		return "", fmt.Errorf("no Google Cloud credentials found: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("no Google Cloud credentials found: metadata server returned %d", resp.StatusCode)
	}
	raw, err := boundedio.ReadAll(resp.Body, vertexTokenBodyLimit)
	if err != nil {
		return "", err
	}
	return cacheVertexToken(raw, cacheKey, "", "no Google Cloud credentials found")
}

// cacheVertexToken decodes an OAuth token response, caches the access token
// under cacheKey until shortly before it expires (an absent or non-positive
// expires_in counts as an hour), and returns it. A response without a token
// fails with missingTokenMessage.
func cacheVertexToken(raw []byte, cacheKey, fingerprint, missingTokenMessage string) (string, error) {
	// expires_in is a JSON number, so a fractional lifetime decodes instead of
	// failing the whole document (the ADC metadata server reports whole seconds,
	// but a proxy in front of it need not). Keep the number token raw so an
	// out-of-range value follows JSON.parse to Infinity instead of failing the
	// whole document (google-auth-library reads it with JSON.parse).
	var payload struct {
		AccessToken string          `json:"access_token"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", err
	}
	if payload.AccessToken == "" {
		return "", errors.New(missingTokenMessage)
	}
	expiresIn := int64(0)
	if trimmed := bytes.TrimSpace(payload.ExpiresIn); len(trimmed) > 0 {
		if trimmed[0] == '-' || (trimmed[0] >= '0' && trimmed[0] <= '9') {
			value, err := decodeOrderedJSON(trimmed)
			if err != nil {
				return "", err
			}
			if !value.IsNumber {
				return "", errors.New("invalid expires_in")
			}
			expiresIn = jsnum.ToInt64(value.Number)
		} else {
			var number float64
			if err := json.Unmarshal(trimmed, &number); err != nil {
				return "", err
			}
			expiresIn = jsnum.ToInt64(number)
		}
	}
	if expiresIn <= 0 {
		expiresIn = 3600
	}
	vertexTokenCache.mu.Lock()
	vertexTokenCache.entries[cacheKey] = cachedVertexToken{
		token: payload.AccessToken, expires: vertexTokenExpiry(expiresIn), fingerprint: fingerprint,
	}
	vertexTokenCache.mu.Unlock()
	return payload.AccessToken, nil
}
