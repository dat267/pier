package ai

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dat267/pier/internal/jsnum"

	"github.com/dat267/pier/internal/whatwgurl"
)

const deviceCodeGrantType = "urn:ietf:params:oauth:grant-type:device_code"

// Port of auth/oauth/xai.ts and auth/oauth/kimi-coding.ts (both RFC 8628
// device-authorization flows over the shared poller).

// xAI OAuth constants.
const (
	XAIClientID = "b1a00492-073a-47ea-816f-4c329264a828"
	XAIScope    = "openid profile email offline_access grok-cli:access api:access"
)

// The xAI endpoints are variables so tests can point them at a local server
// (upstream keeps constants and mocks fetch).
var (
	xaiDeviceCodeURL = "https://auth.x.ai/oauth2/device/code"
	xaiTokenURLValue = "https://auth.x.ai/oauth2/token"
)

const (
	// xaiRefreshSkewMS refreshes slightly before the reported expiry.
	xaiRefreshSkewMS            = 5 * 60 * 1000
	xaiDefaultTokenLifetimeSecs = 3600
)

// Kimi Code OAuth constants.
const (
	KimiCodingClientID            = "17e5f671-d194-4dfb-9706-5516cb48c098"
	KimiCodingDefaultOAuthHost    = "https://auth.kimi.com"
	KimiCodingDeviceTimeoutSecs   = 15 * 60
	KimiCodingDefaultPollInterval = 5
	KimiCodingRequestTimeout      = 30 * time.Second
	KimiCodingRefreshMaxRetries   = 3
)

// oauthHTTPResponse is one JSON form-POST outcome.
type oauthHTTPResponse struct {
	OK     bool
	Status int
	Body   map[string]any
	// Decoded is the object-or-array value readJson returns (anything else or
	// malformed JSON is nil, which JSON.stringify renders as null).
	Decoded any
	// DocumentJSON is JSON.stringify of the parsed object or array, preserving
	// wire member order and rendering non-finite numbers as null. It is "null"
	// when Decoded is nil.
	DocumentJSON string
	// Text is the raw response body (used in failure messages).
	Text string
}

// oauthPostForm posts urlencoded fields and decodes a JSON object body. When
// failOnInvalidJSON is false a non-JSON body is kept in Text for callers that
// check the status first (Kimi reports the raw text on failures).
func oauthPostForm(ctx context.Context, requestURL string, fields map[string]string, failOnInvalidJSON bool, invalidJSONMessage func(int) string) (oauthHTTPResponse, error) {
	form := url.Values{}
	for key, value := range fields {
		form.Set(key, value)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, strings.NewReader(form.Encode()))
	if err != nil {
		return oauthHTTPResponse{}, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := doBoundedRequest(request)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return oauthHTTPResponse{}, errLoginCancelled
		}
		return oauthHTTPResponse{}, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, readErr := readCappedDocument(response.Body, oauthDocumentBodyLimit)
	ok := response.StatusCode < 400
	if ok && readErr != nil {
		// D341: a successful document fails at its cap and surfaces a read
		// error instead of being read as a silent prefix.
		if ctx != nil && ctx.Err() != nil {
			return oauthHTTPResponse{}, errLoginCancelled
		}
		return oauthHTTPResponse{}, readErr
	}
	body := map[string]any{}
	var decoded any
	documentJSON := "null"
	if parsedValue, parseErr := decodeOrderedJSON(raw); parseErr == nil {
		bodyValue := jsAnyValue(parsedValue)
		switch typed := bodyValue.(type) {
		case map[string]any:
			body, decoded = typed, typed
			documentJSON = string(encodeSchemaValue(parsedValue))
		case []any:
			// readJson accepts an array because typeof [] === "object"; it is
			// not a field record, but error messages print JSON.stringify of it.
			decoded = typed
			documentJSON = string(encodeSchemaValue(parsedValue))
		}
	} else if failOnInvalidJSON {
		if ctx != nil && ctx.Err() != nil {
			return oauthHTTPResponse{}, errLoginCancelled
		}
		return oauthHTTPResponse{}, errors.New(invalidJSONMessage(response.StatusCode))
	}
	return oauthHTTPResponse{OK: ok, Status: response.StatusCode, Body: body, Decoded: decoded, DocumentJSON: documentJSON, Text: string(raw)}, nil
}

// parseJavaScriptRecord decodes one JSON object the way JSON.parse does when
// encoding/json refuses it: a number outside float64 range becomes ±Infinity,
// which JSON.parse admits and every reader then rejects through its own
// Number.isFinite check. Only numbers are tolerated, so a genuinely malformed
// document is still rejected by the caller. ok is false for anything that is not
// exactly one JSON object.
// ParseJavaScriptRecord is parseJavaScriptRecord for callers outside this
// package that decode a persisted file with the reference's JSON.parse, so an
// out-of-range number cannot discard the whole document (D843).
func ParseJavaScriptRecord(raw []byte) (map[string]any, bool) {
	return parseJavaScriptRecord(raw)
}

func parseJavaScriptRecord(raw []byte) (map[string]any, bool) {
	value, err := decodeOrderedJSON(raw)
	if err != nil || value.Object == nil {
		return nil, false
	}
	record := make(map[string]any, len(value.Object.values))
	for key, member := range value.Object.values {
		record[key] = jsAnyValue(member)
	}
	return record, true
}

// jsAnyValue converts a decoded value into the shape encoding/json produces, so
// every existing reader keeps working: a number becomes the float64 JSON.parse
// would have produced (an out-of-range one its ±Infinity), and a nested object
// its own map.
func jsAnyValue(value *schemaValue) any {
	switch {
	case value == nil:
		return nil
	case value.IsNumber:
		// decodeOrderedToken keeps an out-of-range number as the ±Infinity
		// JSON.parse produces, so the value is already the JavaScript one.
		return value.Number
	case value.IsString:
		return value.String
	case value.IsBool:
		return value.Bool
	case value.IsArray:
		array := make([]any, 0, len(value.Array))
		for _, element := range value.Array {
			array = append(array, jsAnyValue(element))
		}
		return array
	case value.Object != nil:
		mapped := make(map[string]any, len(value.Object.values))
		for key, member := range value.Object.values {
			mapped[key] = jsAnyValue(member)
		}
		return mapped
	}
	return nil
}

// ─── xAI ─────────────────────────────────────────────────────────────────────

// XaiDeviceCode is one device authorization.
type XaiDeviceCode struct {
	DeviceCode              string
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	IntervalSeconds         *float64
	ExpiresInSeconds        int
}

// oauthFinitePositive reports a positive, finite JSON number, the shape every
// OAuth device-flow gate uses: the reference's positiveNumber is
// `typeof value === "number" && Number.isFinite(value) && value > 0`. The
// finiteness half matters because a JSON number outside float64 range latches to
// +Infinity (D839, D840), and `Infinity > 0` is true: an infinite interval
// makes the poll loop sleep for zero time (D841).
func oauthFinitePositive(value any) (*float64, bool) {
	number, ok := value.(float64)
	if !ok || math.IsNaN(number) || math.IsInf(number, 0) || number <= 0 {
		return nil, false
	}
	return &number, true
}

func oauthRequiredString(body map[string]any, field string) (string, error) {
	value, ok := body[field].(string)
	if !ok || value == "" {
		return "", fmt.Errorf("Invalid xAI OAuth response field: %s", field)
	}
	return value, nil
}

func oauthPositiveNumber(body map[string]any, field string) (float64, error) {
	value, ok := body[field].(float64)
	// Number.isFinite: an out-of-range JSON number parses to ±Infinity, which
	// the reference rejects as a field error rather than reading as a lifetime
	// or an interval (D839).
	if !ok || math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
		return 0, fmt.Errorf("Invalid xAI OAuth response field: %s", field)
	}
	return value, nil
}

// normalizeOAuthHTTPURL reproduces the WHATWG URL constructor's special-scheme
// host resolution for HTTP(S) URLs before returning a net/url representation.
func normalizeOAuthHTTPURL(raw string) (*url.URL, string, bool) {
	// `new URL` runs its preprocessing first: leading and trailing C0 controls
	// and spaces are stripped and interior tab/CR/LF removed, so a padded value
	// is still a URL (D705).
	raw = whatwgurl.StripWhitespace(raw)
	if decoded, ok := whatwgurl.DecodeHostEscapes(raw); ok {
		raw = decoded
	} else {
		return nil, "", false
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, "", false
	}
	if parsed.Host == "" {
		_, after, ok := strings.Cut(raw, ":")
		if !ok {
			return nil, "", false
		}
		remainder := strings.ReplaceAll(after, string('\\'), "/")
		remainder = strings.TrimLeft(remainder, "/")
		if remainder == "" {
			return nil, "", false
		}
		parsed, err = url.Parse(parsed.Scheme + "://" + remainder)
		if err != nil || parsed.Host == "" {
			return nil, "", false
		}
	}
	if parsed.Hostname() == "" {
		return nil, "", false
	}
	// `new URL` refuses a port above 65535, so the reference's parse throws and
	// the URI is untrusted (D705).
	if port := parsed.Port(); port != "" {
		number, portErr := strconv.Atoi(port)
		if portErr != nil || number < 0 || number > 65535 {
			return nil, "", false
		}
	}
	// `new URL` punycodes a non-ASCII host, so `é.example` serializes as its
	// A-label (D705).
	if !isASCIIString(parsed.Hostname()) {
		parsed.Host = idnaHostForSerialization(parsed)
	}
	normalized := whatwgurl.Serialize(parsed)
	if normalized == "" {
		return nil, "", false
	}
	parsed, err = url.Parse(normalized)
	if err != nil {
		return nil, "", false
	}
	return parsed, normalized, true
}

// isASCIIString reports whether every byte is plain ASCII.
func isASCIIString(text string) bool {
	for index := range len(text) {
		if text[index] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// idnaHostForSerialization returns the authority with each non-ASCII label
// replaced by its `xn--` A-label, keeping the port.
func idnaHostForSerialization(parsed *url.URL) string {
	host := normalizeWHATWGHostname(parsed.Hostname())
	if port := parsed.Port(); port != "" {
		host = net.JoinHostPort(host, port)
	}
	return host
}

// normalizeWHATWGHostname applies the host parser's UTS #46 mapping before
// serialization: fullwidth forms and dot variants map to ASCII, ignored
// characters drop, the result is NFC and lowercased, and non-ASCII labels are
// punycoded. Lowercasing after mapping handles an uppercase non-ASCII label
// (É and ÉXAMPLE) without changing the label's punycode payload.
func normalizeWHATWGHostname(hostname string) string {
	if isASCIIString(hostname) {
		return strings.ToLower(hostname)
	}
	hostname = normalizeIDNHostname(hostname)
	hostname = normalizeIDNHostname(strings.ToLower(hostname))
	labels := strings.Split(hostname, ".")
	for index, label := range labels {
		if label == "" || isASCIIString(label) {
			continue
		}
		labels[index] = "xn--" + PunycodeEncode(label)
	}
	return strings.Join(labels, ".")
}

// ValidateXaiVerificationURI only trusts https verification URIs, because the
// URI is opened in the user's browser.
func ValidateXaiVerificationURI(raw string) (string, error) {
	parsed, normalized, ok := normalizeOAuthHTTPURL(raw)
	if !ok || parsed.Scheme != "https" {
		return "", errors.New("Untrusted verification URI in xAI OAuth response")
	}
	return normalized, nil
}

func xaiRequestFailure(action string, response oauthHTTPResponse) error {
	errText, _ := response.Body["error"].(string)
	description, _ := response.Body["error_description"].(string)
	detail := ""
	if errText != "" && description != "" {
		detail = errText + ": " + description
	} else if errText != "" {
		detail = errText
	} else if description != "" {
		detail = description
	}
	message := fmt.Sprintf("xAI OAuth %s failed (HTTP %d)", action, response.Status)
	if detail != "" {
		message += ": " + detail
	}
	return errors.New(message)
}

func parseXaiDeviceCode(body map[string]any) (*XaiDeviceCode, error) {
	device := &XaiDeviceCode{}
	var err error
	if device.DeviceCode, err = oauthRequiredString(body, "device_code"); err != nil {
		return nil, err
	}
	if device.UserCode, err = oauthRequiredString(body, "user_code"); err != nil {
		return nil, err
	}
	verificationURI, err := oauthRequiredString(body, "verification_uri")
	if err != nil {
		return nil, err
	}
	if device.VerificationURI, err = ValidateXaiVerificationURI(verificationURI); err != nil {
		return nil, err
	}
	// RFC 8628 allows interval 0 (no minimum wait), so non-positive or malformed
	// values fall back to the poller's default.
	if interval, ok := oauthFinitePositive(body["interval"]); ok {
		device.IntervalSeconds = interval
	}
	if complete, ok := body["verification_uri_complete"].(string); ok && complete != "" {
		if device.VerificationURIComplete, err = ValidateXaiVerificationURI(complete); err != nil {
			return nil, err
		}
	}
	expires, err := oauthPositiveNumber(body, "expires_in")
	if err != nil {
		return nil, err
	}
	device.ExpiresInSeconds = jsnum.ToInt(expires)
	return device, nil
}

func xaiCredentialsFromTokenResponse(body map[string]any, previousRefreshToken string) (*OAuthCredential, error) {
	access, err := oauthRequiredString(body, "access_token")
	if err != nil {
		return nil, err
	}
	// xAI may omit refresh_token on refresh when the token is not rotated.
	refresh := previousRefreshToken
	if _, present := body["refresh_token"]; present || refresh == "" {
		if refresh, err = oauthRequiredString(body, "refresh_token"); err != nil {
			return nil, err
		}
	}
	expiresIn := float64(xaiDefaultTokenLifetimeSecs)
	if _, present := body["expires_in"]; present {
		if expiresIn, err = oauthPositiveNumber(body, "expires_in"); err != nil {
			return nil, err
		}
	}
	return &OAuthCredential{
		Access:  access,
		Refresh: refresh,
		Expires: oauthExpiryFromLifetime(expiresIn, float64(xaiRefreshSkewMS))}, nil
}

// RequestXaiDeviceCode starts the xAI device authorization.
func RequestXaiDeviceCode(ctx context.Context) (*XaiDeviceCode, error) {
	response, err := oauthPostForm(ctx, xaiDeviceCodeURL, map[string]string{
		"client_id": XAIClientID,
		"scope":     XAIScope,
		"referrer":  "pi",
	}, true, func(status int) string {
		return fmt.Sprintf("xAI OAuth returned invalid JSON (HTTP %d)", status)
	})
	if err != nil {
		return nil, err
	}
	if !response.OK {
		return nil, xaiRequestFailure("device authorization", response)
	}
	return parseXaiDeviceCode(response.Body)
}

// PollXaiForTokens polls the xAI token endpoint until it completes.
func PollXaiForTokens(ctx context.Context, device *XaiDeviceCode) (*OAuthCredential, error) {
	intervalSeconds := device.IntervalSeconds
	expiresIn := device.ExpiresInSeconds
	return PollOAuthDeviceCodeFlow(OAuthDeviceCodePollOptions[*OAuthCredential]{
		IntervalSeconds:     intervalSeconds,
		ExpiresInSeconds:    &expiresIn,
		WaitBeforeFirstPoll: true,
		Ctx:                 ctx,
		Poll: func() (OAuthDeviceCodePollResult[*OAuthCredential], error) {
			response, err := oauthPostForm(ctx, xaiTokenURLValue, map[string]string{
				"grant_type":  deviceCodeGrantType,
				"client_id":   XAIClientID,
				"device_code": device.DeviceCode,
			}, true, func(status int) string {
				return fmt.Sprintf("xAI OAuth returned invalid JSON (HTTP %d)", status)
			})
			if err != nil {
				return OAuthDeviceCodePollResult[*OAuthCredential]{Status: "failed", Message: err.Error()}, nil
			}
			if response.OK {
				credential, cerr := xaiCredentialsFromTokenResponse(response.Body, "")
				if cerr != nil {
					return OAuthDeviceCodePollResult[*OAuthCredential]{Status: "failed", Message: cerr.Error()}, nil
				}
				return OAuthDeviceCodePollResult[*OAuthCredential]{Status: "complete", Value: credential}, nil
			}
			errorCode, _ := response.Body["error"].(string)
			switch errorCode {
			case "authorization_pending":
				return OAuthDeviceCodePollResult[*OAuthCredential]{Status: "pending"}, nil
			case "slow_down":
				result := OAuthDeviceCodePollResult[*OAuthCredential]{Status: "slow_down"}
				if interval, ok := oauthFinitePositive(response.Body["interval"]); ok {
					result.IntervalSeconds = interval
				}
				return result, nil
			case "access_denied", "authorization_denied":
				return OAuthDeviceCodePollResult[*OAuthCredential]{
					Status: "failed", Message: "xAI device authorization was denied",
				}, nil
			case "expired_token":
				return OAuthDeviceCodePollResult[*OAuthCredential]{
					Status: "failed", Message: "xAI device code expired",
				}, nil
			default:
				return OAuthDeviceCodePollResult[*OAuthCredential]{
					Status: "failed", Message: xaiRequestFailure("device token polling", response).Error(),
				}, nil
			}
		},
	})
}

// RefreshXaiToken refreshes an xAI credential.
func RefreshXaiToken(ctx context.Context, refreshToken string) (*OAuthCredential, error) {
	response, err := oauthPostForm(ctx, xaiTokenURLValue, map[string]string{
		"grant_type":    "refresh_token",
		"client_id":     XAIClientID,
		"refresh_token": refreshToken,
	}, true, func(status int) string {
		return fmt.Sprintf("xAI OAuth returned invalid JSON (HTTP %d)", status)
	})
	if err != nil {
		return nil, err
	}
	if !response.OK {
		return nil, xaiRequestFailure("token refresh", response)
	}
	return xaiCredentialsFromTokenResponse(response.Body, refreshToken)
}

// LoginXai runs the xAI device-code login (upstream loginXai).
func LoginXai(interaction *AuthInteraction) (*OAuthCredential, error) {
	if interaction == nil {
		return nil, errAuthInteractionRequired
	}
	ctx := interaction.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	device, err := RequestXaiDeviceCode(ctx)
	if err != nil {
		return nil, err
	}
	verificationURI := device.VerificationURI
	if device.VerificationURIComplete != "" {
		verificationURI = device.VerificationURIComplete
	}
	if interaction.Notify != nil {
		event := AuthEvent{
			Type: AuthEventDeviceCode, UserCode: device.UserCode, VerificationURI: verificationURI,
			ExpiresSeconds: device.ExpiresInSeconds,
		}
		if device.IntervalSeconds != nil {
			event.IntervalSeconds = *device.IntervalSeconds
		}
		interaction.Notify(event)
	}
	return PollXaiForTokens(ctx, device)
}

// XaiOAuth is the xAI OAuth auth definition (upstream xaiOAuth).
func XaiOAuth() *OAuthAuth {
	return &OAuthAuth{
		Name:           "xAI (Grok/X subscription)",
		IsSubscription: true,
		LoginLabel:     "Sign in with SuperGrok or X Premium",
		Login:          LoginXai,
		Refresh:        refreshWithToken(RefreshXaiToken),
		ToAuth:         accessTokenAuth,
	}
}

// ─── Kimi Code ───────────────────────────────────────────────────────────────

// KimiCodingOAuthHost resolves the OAuth host (KIMI_CODE_OAUTH_HOST or
// KIMI_OAUTH_HOST override).
func KimiCodingOAuthHost() string {
	host := os.Getenv("KIMI_CODE_OAUTH_HOST")
	if host == "" {
		host = os.Getenv("KIMI_OAUTH_HOST")
	}
	if host == "" {
		host = KimiCodingDefaultOAuthHost
	}
	return strings.TrimRight(host, "/")
}

// KimiDeviceAuthorization is one Kimi device authorization.
type KimiDeviceAuthorization struct {
	DeviceCode              string
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	IntervalSeconds         float64
	ExpiresInSeconds        int
}

// trustedHTTPURL accepts only http(s) verification URIs (they are opened in the
// user's browser).
func trustedHTTPURL(value any) (string, bool) {
	text, ok := value.(string)
	if !ok || text == "" {
		return "", false
	}
	_, normalized, valid := normalizeOAuthHTTPURL(text)
	return normalized, valid
}

// StartKimiDeviceAuthorization begins the Kimi Code device authorization.
func StartKimiDeviceAuthorization(ctx context.Context, oauthHost string) (*KimiDeviceAuthorization, error) {
	requestCtx, cancel := context.WithTimeout(ctx, KimiCodingRequestTimeout)
	defer cancel()
	response, err := oauthPostForm(requestCtx, oauthHost+"/api/oauth/device_authorization",
		map[string]string{"client_id": KimiCodingClientID}, false, func(status int) string {
			return fmt.Sprintf("Kimi Code device authorization returned invalid JSON (status %d)", status)
		})
	if err != nil {
		return nil, err
	}
	if !response.OK {
		message := fmt.Sprintf("Kimi Code device authorization failed with status %d", response.Status)
		if text := response.Text; text != "" {
			message += ": " + text
		}
		return nil, errors.New(message)
	}
	body := response.Body
	// The reference's field test is `typeof x !== "string"`, so an empty string
	// is a valid device_code or user_code; only a missing or wrong-typed member
	// is rejected. The two verification URIs still have to pass trustedHttpUrl,
	// which rejects a non-string and an empty value alike (D629).
	deviceCode, deviceCodeOK := body["device_code"].(string)
	userCode, userCodeOK := body["user_code"].(string)
	complete, completeOK := trustedHTTPURL(body["verification_uri_complete"])
	trustedVerification, verificationOK := trustedHTTPURL(body["verification_uri"])
	if !deviceCodeOK || !userCodeOK || !completeOK || !verificationOK {
		return nil, fmt.Errorf("Invalid Kimi Code device authorization response: %s", response.DocumentJSON)
	}
	// kimi-coding.ts:91-94 keeps the raw JavaScript number, so a fractional
	// interval survives to the poll loop, which floors interval*1000 (D760).
	intervalSeconds := float64(KimiCodingDefaultPollInterval)
	if interval, ok := oauthFinitePositive(body["interval"]); ok {
		intervalSeconds = *interval
	}
	expiresInSeconds := KimiCodingDeviceTimeoutSecs
	if expires, ok := oauthFinitePositive(body["expires_in"]); ok {
		expiresInSeconds = jsnum.ToInt(*expires)
	}
	return &KimiDeviceAuthorization{
		DeviceCode: deviceCode, UserCode: userCode,
		VerificationURI: trustedVerification, VerificationURIComplete: complete,
		IntervalSeconds: intervalSeconds, ExpiresInSeconds: expiresInSeconds,
	}, nil
}

type kimiTokenResponse struct {
	Access  string
	Refresh string
	Expires int64
}

func parseKimiTokenResponse(body map[string]any, operation string) (*kimiTokenResponse, error) {
	encoded, _ := MarshalJSON(body)
	return parseKimiTokenResponseDocument(body, string(encoded), operation)
}

func parseKimiTokenResponseDocument(body map[string]any, documentJSON, operation string) (*kimiTokenResponse, error) {
	access, _ := body["access_token"].(string)
	refresh, _ := body["refresh_token"].(string)
	expiresIn, hasExpires := body["expires_in"].(float64)
	// Number.isFinite: an out-of-range JSON number latches to ±Infinity (D839),
	// and an infinite lifetime pinned the credential's expiry to MaxInt64.
	if access == "" || refresh == "" || !hasExpires || math.IsNaN(expiresIn) || math.IsInf(expiresIn, 0) || expiresIn <= 0 {
		return nil, fmt.Errorf("Kimi Code token %s response missing fields: %s", operation, documentJSON)
	}
	return &kimiTokenResponse{
		Access: access, Refresh: refresh,
		Expires: oauthExpiryFromLifetime(expiresIn, 0),
	}, nil
}

// PollKimiForToken polls the Kimi token endpoint until it completes.
func PollKimiForToken(ctx context.Context, oauthHost string, device *KimiDeviceAuthorization) (*kimiTokenResponse, error) {
	intervalSeconds := device.IntervalSeconds
	expiresInSeconds := device.ExpiresInSeconds
	return PollOAuthDeviceCodeFlow(OAuthDeviceCodePollOptions[*kimiTokenResponse]{
		IntervalSeconds:     &intervalSeconds,
		ExpiresInSeconds:    &expiresInSeconds,
		WaitBeforeFirstPoll: true,
		Ctx:                 ctx,
		Poll: func() (OAuthDeviceCodePollResult[*kimiTokenResponse], error) {
			requestCtx, cancel := context.WithTimeout(ctx, KimiCodingRequestTimeout)
			defer cancel()
			response, err := oauthPostForm(requestCtx, oauthHost+"/api/oauth/token", map[string]string{
				"client_id":   KimiCodingClientID,
				"device_code": device.DeviceCode,
				"grant_type":  deviceCodeGrantType,
			}, false, func(status int) string {
				return fmt.Sprintf("Kimi Code device token request returned invalid JSON (status %d)", status)
			})
			if err != nil {
				return OAuthDeviceCodePollResult[*kimiTokenResponse]{Status: "failed", Message: err.Error()}, nil
			}
			if response.Status >= 500 {
				message := fmt.Sprintf("Kimi Code device token request failed with status %d", response.Status)
				if text := response.Text; text != "" {
					message += ": " + text
				}
				return OAuthDeviceCodePollResult[*kimiTokenResponse]{Status: "failed", Message: message}, nil
			}
			if response.OK {
				if _, hasAccess := response.Body["access_token"].(string); hasAccess {
					token, terr := parseKimiTokenResponseDocument(response.Body, response.DocumentJSON, "poll")
					if terr != nil {
						return OAuthDeviceCodePollResult[*kimiTokenResponse]{Status: "failed", Message: terr.Error()}, nil
					}
					return OAuthDeviceCodePollResult[*kimiTokenResponse]{Status: "complete", Value: token}, nil
				}
			}
			errorCode, _ := response.Body["error"].(string)
			description := ""
			if text, ok := response.Body["error_description"].(string); ok {
				description = ": " + text
			}
			switch errorCode {
			case "authorization_pending":
				return OAuthDeviceCodePollResult[*kimiTokenResponse]{Status: "pending"}, nil
			case "slow_down":
				result := OAuthDeviceCodePollResult[*kimiTokenResponse]{Status: "slow_down"}
				if interval, ok := oauthFinitePositive(response.Body["interval"]); ok {
					result.IntervalSeconds = interval
				}
				return result, nil
			case "expired_token":
				return OAuthDeviceCodePollResult[*kimiTokenResponse]{
					Status: "failed", Message: "Kimi Code device authorization expired. Please restart login.",
				}, nil
			case "access_denied":
				return OAuthDeviceCodePollResult[*kimiTokenResponse]{Status: "failed", Message: "Kimi Code login was denied."}, nil
			default:
				message := fmt.Sprintf("Kimi Code device token request failed (status %d)", response.Status)
				if errorCode != "" {
					message += ": " + errorCode + description
				}
				return OAuthDeviceCodePollResult[*kimiTokenResponse]{Status: "failed", Message: message}, nil
			}
		},
	})
}

// RefreshKimiToken refreshes a Kimi credential with exponential backoff.
func RefreshKimiToken(ctx context.Context, oauthHost, refreshToken string) (*kimiTokenResponse, error) {
	var lastErr error
	for attempt := 0; attempt <= KimiCodingRefreshMaxRetries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1000*(1<<(attempt-1))) * time.Millisecond
			if err := oauthRetrySleep(ctx, backoff, "Kimi Code token refresh aborted"); err != nil {
				return nil, err
			}
		}
		if ctx != nil && ctx.Err() != nil {
			return nil, errors.New("Kimi Code token refresh aborted")
		}
		requestCtx, cancel := context.WithTimeout(ctx, KimiCodingRequestTimeout)
		response, err := oauthPostForm(requestCtx, oauthHost+"/api/oauth/token", map[string]string{
			"client_id":     KimiCodingClientID,
			"grant_type":    "refresh_token",
			"refresh_token": refreshToken,
		}, false, func(status int) string {
			return fmt.Sprintf("Kimi Code token refresh returned invalid JSON (status %d)", status)
		})
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		if response.OK {
			if _, ok := response.Decoded.(map[string]any); !ok {
				return nil, fmt.Errorf("Kimi Code token refresh response missing fields: %s", response.DocumentJSON)
			}
			return parseKimiTokenResponseDocument(response.Body, response.DocumentJSON, "refresh")
		}
		errorCode, _ := response.Body["error"].(string)
		description := ""
		if text, ok := response.Body["error_description"].(string); ok {
			description = ": " + text
		}
		// Unauthorized: the stored credential is dead, so the caller clears it
		// and prompts for a new login.
		if response.Status == 401 || response.Status == 403 || errorCode == "invalid_grant" {
			return nil, fmt.Errorf("Kimi Code token refresh unauthorized (status %d)%s", response.Status, description)
		}
		if (response.Status == 429 || response.Status >= 500) && attempt < KimiCodingRefreshMaxRetries {
			lastErr = fmt.Errorf("Kimi Code token refresh failed with status %d", response.Status)
			continue
		}
		encoded := response.DocumentJSON
		return nil, fmt.Errorf("Kimi Code token refresh failed with status %d: %s", response.Status, encoded)
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, errors.New("Kimi Code token refresh failed")
}

// LoginKimiCoding runs the Kimi Code device-code login.
func LoginKimiCoding(interaction *AuthInteraction) (*OAuthCredential, error) {
	if interaction == nil {
		return nil, errAuthInteractionRequired
	}
	ctx := interaction.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	oauthHost := KimiCodingOAuthHost()
	device, err := StartKimiDeviceAuthorization(ctx, oauthHost)
	if err != nil {
		return nil, err
	}
	if interaction.Notify != nil {
		interaction.Notify(AuthEvent{
			Type: AuthEventDeviceCode, UserCode: device.UserCode,
			VerificationURI: device.VerificationURIComplete,
			IntervalSeconds: device.IntervalSeconds, ExpiresSeconds: device.ExpiresInSeconds,
		})
	}
	token, err := PollKimiForToken(ctx, oauthHost, device)
	if err != nil {
		return nil, err
	}
	return &OAuthCredential{
		Access: token.Access, Refresh: token.Refresh, Expires: token.Expires}, nil
}

// KimiCodingOAuth is the Kimi Code OAuth auth definition (upstream
// kimiCodingOAuth).
func KimiCodingOAuth() *OAuthAuth {
	return &OAuthAuth{
		Name:           "Kimi Code (subscription)",
		IsSubscription: true,
		LoginLabel:     "Sign in with Kimi Code",
		Login:          LoginKimiCoding,
		Refresh: func(ctx context.Context, credential *OAuthCredential) (*OAuthCredential, error) {
			if credential == nil {
				return nil, errCredentialRequired
			}
			token, err := RefreshKimiToken(ctx, KimiCodingOAuthHost(), credential.Refresh)
			if err != nil {
				return nil, err
			}
			return &OAuthCredential{
				Access: token.Access, Refresh: token.Refresh, Expires: token.Expires}, nil
		},
		ToAuth: func(credential *OAuthCredential) (*ModelAuth, error) {
			if credential == nil {
				return nil, errCredentialRequired
			}
			bearer := "Bearer " + credential.Access
			return &ModelAuth{Headers: ProviderHeaders{"Authorization": &bearer}}, nil
		},
	}
}
