package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of auth/oauth/meta.ts.
//
// Meta splits identity from API access: the RFC 8628 device flow yields an
// identity token that inference does not accept, so it is exchanged for a
// Model API key via the Muse Code key-mint endpoint (minted keys live about a
// day). The identity token is stored as `refresh` and the minted key as
// `access`, so the standard OAuth scheduler re-mints the key when it expires
// with no bespoke renewal machinery. The identity token is not renewable
// (auth.meta.com issues no refresh_token), so a 401/403 from mint means the
// session is dead and the user must sign in again.

const (
	// metaOAuthClientID is the Muse Code CLI client id.
	metaOAuthClientID    = "1031625952748946"
	metaOAuthHost        = "https://auth.meta.com"
	metaAPIKeyLifetimeMS = int64(24 * 60 * 60 * 1000)
	metaRequestTimeout   = 30 * time.Second
)

var (
	metaDeviceAuthorizationURL = metaOAuthHost + "/oidc/device/authorization/"
	metaDeviceTokenURL         = metaOAuthHost + "/oidc/device/token/"
	metaAPIKeyMintURL          = "https://api.meta.ai/muse-code/key"
)

// metaDeviceAuthorization is one device authorization.
type metaDeviceAuthorization struct {
	DeviceCode       string
	UserCode         string
	VerificationURI  string
	IntervalSeconds  *float64
	ExpiresInSeconds *int
}

// metaTrustedHTTPURL only trusts http(s) URLs, because the verification URI is
// opened in the user's browser (upstream trustedHttpUrl).
func metaTrustedHTTPURL(value any) string {
	raw, ok := value.(string)
	if !ok || raw == "" {
		return ""
	}
	_, normalized, ok := normalizeOAuthHTTPURL(raw)
	if !ok {
		return ""
	}
	return normalized
}

// metaErrorDetail renders the first present error detail field (upstream
// errorDetail).
func metaErrorDetail(body map[string]any) string {
	for _, key := range []string{"error_description", "detail", "message", "error"} {
		if value, ok := body[key].(string); ok && JSTrim(value) != "" {
			return ": " + JSTrim(value)
		}
	}
	return ""
}

func metaRequestContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, metaRequestTimeout)
}

// metaDo runs one request and decodes a JSON body. The status is returned even
// on an error response so callers can branch on it, and the raw parsed value is
// returned alongside the object view: upstream's readJson yields `null` for a
// body that is not a JSON object, and the invalid-response error echoes the
// parsed value, so `null`, `[]` and `[1,2]` must render as themselves rather
// than collapsing to `{}`.
func metaDo(loginCtx context.Context, request *http.Request) (int, map[string]any, any, error) {
	response, err := doFetchRequest(request)
	if err != nil {
		if loginCtx != nil && loginCtx.Err() != nil {
			return 0, nil, nil, errors.New(DeviceCodeCancelMessage)
		}
		return 0, nil, nil, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, readErr := readCappedDocument(response.Body, oauthDocumentBodyLimit)
	if response.StatusCode < 400 && readErr != nil {
		return 0, nil, nil, readErr
	}
	// The object view stays empty for a body that is not an object, but the raw
	// value keeps what parsed so the error can print it the way upstream does.
	body := map[string]any{}
	var parsed any
	if err := json.Unmarshal(raw, &parsed); err == nil {
		if record, ok := parsed.(map[string]any); ok {
			body = record
		}
	} else if record, ok := parseJavaScriptRecord(raw); ok {
		// encoding/json rejects a document holding a number outside float64
		// range, where JSON.parse keeps an Infinity the reader then ignores; a
		// field this port never reads must not discard a live access token
		// (D839). The raw view follows, so a printed error shows the body too.
		body, parsed = record, record
	}
	return response.StatusCode, body, parsed, nil
}

func metaPostForm(ctx context.Context, requestURL string, fields map[string]string) (int, map[string]any, any, error) {
	requestCtx, cancel := metaRequestContext(ctx)
	defer cancel()
	form := url.Values{}
	for key, value := range fields {
		form.Set(key, value)
	}
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, requestURL, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, nil, nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return metaDo(ctx, request)
}

// metaParsedBodyJSON renders a parsed body the way upstream's
// `JSON.stringify(json)` does: a body that did not parse as an object is
// `null`, because readJson returns null and JSON.stringify(null) is "null".
func metaParsedBodyJSON(parsed any) string {
	if parsed == nil {
		return "null"
	}
	encoded, err := MarshalJSON(parsed)
	if err != nil {
		return "null"
	}
	return string(encoded)
}

func metaStartDeviceAuthorization(ctx context.Context) (*metaDeviceAuthorization, error) {
	status, body, parsedBody, err := metaPostForm(ctx, metaDeviceAuthorizationURL, map[string]string{"client_id": metaOAuthClientID})
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("Meta device authorization failed with status %d%s", status, metaErrorDetail(body))
	}
	deviceCode, _ := body["device_code"].(string)
	userCode, _ := body["user_code"].(string)
	verificationURI := metaTrustedHTTPURL(body["verification_uri_complete"])
	if verificationURI == "" {
		verificationURI = metaTrustedHTTPURL(body["verification_uri"])
	}
	if deviceCode == "" || userCode == "" || verificationURI == "" {
		return nil, fmt.Errorf("Invalid Meta device authorization response: %s", metaParsedBodyJSON(parsedBody))
	}
	device := &metaDeviceAuthorization{DeviceCode: deviceCode, UserCode: userCode, VerificationURI: verificationURI}
	// positiveNumber requires Number.isFinite as well as `> 0`, so an
	// out-of-range JSON number (which latches to Infinity, D839) is ignored
	// rather than read as an interval or a lifetime (D841).
	if interval, ok := oauthFinitePositive(body["interval"]); ok {
		device.IntervalSeconds = interval
	}
	if expires, ok := oauthFinitePositive(body["expires_in"]); ok {
		seconds := jsnum.ToInt(*expires)
		device.ExpiresInSeconds = &seconds
	}
	return device, nil
}

func metaPollForIdentityToken(ctx context.Context, device *metaDeviceAuthorization) (string, error) {
	return PollOAuthDeviceCodeFlow(OAuthDeviceCodePollOptions[string]{
		IntervalSeconds:     device.IntervalSeconds,
		ExpiresInSeconds:    device.ExpiresInSeconds,
		WaitBeforeFirstPoll: true,
		Ctx:                 ctx,
		Poll: func() (OAuthDeviceCodePollResult[string], error) {
			status, body, _, err := metaPostForm(ctx, metaDeviceTokenURL, map[string]string{
				"grant_type":  deviceCodeGrantType,
				"device_code": device.DeviceCode,
				"client_id":   metaOAuthClientID,
			})
			if err != nil {
				return OAuthDeviceCodePollResult[string]{}, err
			}
			if status >= 200 && status < 300 {
				if token, ok := body["access_token"].(string); ok && token != "" {
					return OAuthDeviceCodePollResult[string]{Status: "complete", Value: token}, nil
				}
			}
			switch errCode, _ := body["error"].(string); errCode {
			case "authorization_pending":
				return OAuthDeviceCodePollResult[string]{Status: "pending"}, nil
			case "slow_down":
				result := OAuthDeviceCodePollResult[string]{Status: "slow_down"}
				if interval, ok := oauthFinitePositive(body["interval"]); ok {
					result.IntervalSeconds = interval
				}
				return result, nil
			case "access_denied":
				return OAuthDeviceCodePollResult[string]{Status: "failed", Message: "Meta login was denied."}, nil
			case "expired_token":
				return OAuthDeviceCodePollResult[string]{Status: "failed", Message: "Meta device authorization expired. Please restart login."}, nil
			default:
				return OAuthDeviceCodePollResult[string]{
					Status:  "failed",
					Message: fmt.Sprintf("Meta device token request failed with status %d%s", status, metaErrorDetail(body)),
				}, nil
			}
		},
	})
}

// metaMintAPIKey exchanges an identity token for a Model API key. Keys are
// valid for about a day.
func metaMintAPIKey(ctx context.Context, identityToken string) (*OAuthCredential, error) {
	requestCtx, cancel := metaRequestContext(ctx)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, metaAPIKeyMintURL, strings.NewReader("{}"))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Authorization", "Bearer "+identityToken)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("x-api-version", "1.0.0")
	status, body, _, err := metaDo(ctx, request)
	if err != nil {
		return nil, err
	}
	if status == 401 || status == 403 {
		// The identity token is not renewable (see the file header); only a
		// fresh device flow helps.
		return nil, fmt.Errorf("Meta session expired (status %d). Run `/login meta` to sign in again.%s", status, metaErrorDetail(body))
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("Meta API key mint failed with status %d%s", status, metaErrorDetail(body))
	}
	apiKey, _ := body["api_key"].(string)
	if apiKey == "" {
		if actionURL := metaTrustedHTTPURL(body["action_url"]); actionURL != "" {
			return nil, fmt.Errorf("Meta did not issue an API key. Complete setup at %s", actionURL)
		}
		return nil, errors.New("Meta did not issue an API key.")
	}
	return &OAuthCredential{
		Refresh: identityToken,
		Access:  apiKey,
		Expires: time.Now().UnixMilli() + metaAPIKeyLifetimeMS}, nil
}

func loginMeta(interaction *AuthInteraction) (*OAuthCredential, error) {
	device, err := metaStartDeviceAuthorization(interaction.Ctx)
	if err != nil {
		return nil, err
	}
	if interaction.Notify != nil {
		interaction.Notify(AuthEvent{
			Type:            AuthEventDeviceCode,
			UserCode:        device.UserCode,
			VerificationURI: device.VerificationURI,
			IntervalSeconds: deref(device.IntervalSeconds),
			ExpiresSeconds:  deref(device.ExpiresInSeconds),
		})
	}
	identityToken, err := metaPollForIdentityToken(interaction.Ctx, device)
	if err != nil {
		return nil, err
	}
	if interaction.Notify != nil {
		interaction.Notify(AuthEvent{Type: AuthEventProgress, Message: "Enabling Meta Model API access..."})
	}
	return metaMintAPIKey(interaction.Ctx, identityToken)
}

// MetaOAuth is the Meta Muse subscription OAuth auth (upstream metaOAuth).
func MetaOAuth() *OAuthAuth {
	return &OAuthAuth{
		Name:           "Meta (Muse subscription)",
		IsSubscription: true,
		LoginLabel:     "Sign in with Meta",
		Login: func(interaction *AuthInteraction) (*OAuthCredential, error) {
			if interaction == nil {
				return nil, errAuthInteractionRequired
			}
			credential, err := loginMeta(interaction)
			if err != nil {
				// An in-flight fetch rejects with a DOMException on abort; the
				// login UI matches on this message (upstream loginMeta's catch).
				if interaction.Ctx != nil && interaction.Ctx.Err() != nil {
					return nil, errLoginCancelled
				}
				return nil, err
			}
			return credential, nil
		},
		Refresh: refreshWithToken(metaMintAPIKey),
		ToAuth:  accessTokenAuth,
	}
}
