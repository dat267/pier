package ai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Tests for auth/oauth/xai.ts and auth/oauth/kimi-coding.ts.

func TestValidateXaiVerificationURI(t *testing.T) {
	if _, err := ValidateXaiVerificationURI("https://x.ai/device"); err != nil {
		t.Fatalf("err = %v", err)
	}
	// `new URL` throws on a port above 65535, so the reference's
	// validateVerificationUri refuses it while net/url kept it (D705).
	for _, raw := range []string{"http://x.ai/device", "not a url", "javascript:alert(1)", "https:", "",
		"https://x.ai:99999/device"} {
		if _, err := ValidateXaiVerificationURI(raw); err == nil ||
			err.Error() != "Untrusted verification URI in xAI OAuth response" {
			t.Errorf("ValidateXaiVerificationURI(%q) err = %v", raw, err)
		}
	}
}

func TestValidateXaiVerificationURINormalizesSpecialHTTPScheme(t *testing.T) {
	got, err := ValidateXaiVerificationURI("https:example.com/device")
	if err != nil {
		t.Fatal(err)
	}
	if got != "https://example.com/device" {
		t.Fatalf("URI = %q, want WHATWG-normalized URI", got)
	}
}

// validateVerificationUri returns `new URL(raw).href`, so the stored URI is the
// WHATWG serialization: host lowercased, the scheme's default port dropped, a
// root path added, dot segments resolved and an IDN host punycoded (D705).
func TestValidateXaiVerificationURIReturnsTheWHATWGSerialization(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"HTTPS://EXAMPLE.COM/DEVICE", "https://example.com/DEVICE"},
		{"https://example.com", "https://example.com/"},
		{"https://example.com:443/device", "https://example.com/device"},
		{"https://example.com/a/../b", "https://example.com/b"},
		{"https://example.com/a/./b", "https://example.com/a/b"},
		{"https://\u00e9.example/d", "https://xn--9ca.example/d"},
		{"https://\u00c9.example/d", "https://xn--9ca.example/d"},
		{"https://\u00c9XAMPLE.\u4f8b\u3048/d", "https://xn--xample-9ua.xn--r8jz45g/d"},
		{"https://\uff25\uff38\uff21\uff2d\uff30\uff2c\uff25.com/d", "https://example.com/d"},
		{"https://\u00e9\u3002example/d", "https://xn--9ca.example/d"},
		{"  https://example.com/d  ", "https://example.com/d"},
		{"https://example.com/d\n", "https://example.com/d"},
		{"https://ex%41mple.com/d", "https://example.com/d"},
	} {
		got, err := ValidateXaiVerificationURI(tc.in)
		if err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%q = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseXaiDeviceCode(t *testing.T) {
	device, err := parseXaiDeviceCode(map[string]any{
		"device_code":               "device-1",
		"user_code":                 "ABCD-1234",
		"verification_uri":          "https://x.ai/device",
		"verification_uri_complete": "https://x.ai/device?user_code=ABCD-1234",
		"interval":                  float64(5),
		"expires_in":                float64(600),
	})
	if err != nil {
		t.Fatal(err)
	}
	if device.DeviceCode != "device-1" || device.UserCode != "ABCD-1234" || device.ExpiresInSeconds != 600 ||
		device.IntervalSeconds == nil || *device.IntervalSeconds != 5 {
		t.Fatalf("device = %+v", device)
	}
	if device.VerificationURIComplete != "https://x.ai/device?user_code=ABCD-1234" {
		t.Fatalf("complete = %s", device.VerificationURIComplete)
	}

	// A non-positive interval falls back to the poller default.
	device, err = parseXaiDeviceCode(map[string]any{
		"device_code": "d", "user_code": "u",
		"verification_uri": "https://x.ai/device", "interval": float64(0), "expires_in": float64(60),
	})
	if err != nil || device.IntervalSeconds != nil {
		t.Fatalf("device = %+v err = %v", device, err)
	}

	// Missing or invalid fields report the upstream message.
	for name, body := range map[string]map[string]any{
		"missing device code":    {"user_code": "u", "verification_uri": "https://x.ai/d", "expires_in": float64(1)},
		"untrusted verification": {"device_code": "d", "user_code": "u", "verification_uri": "http://x.ai/d", "expires_in": float64(1)},
		"non-positive expiry":    {"device_code": "d", "user_code": "u", "verification_uri": "https://x.ai/d", "expires_in": float64(0)},
		"untrusted complete uri": {"device_code": "d", "user_code": "u", "verification_uri": "https://x.ai/d", "expires_in": float64(1), "verification_uri_complete": "javascript:x"},
	} {
		if _, err := parseXaiDeviceCode(body); err == nil {
			t.Errorf("%s: expected an error", name)
		} else if !strings.HasPrefix(err.Error(), "Invalid xAI OAuth response field: ") &&
			err.Error() != "Untrusted verification URI in xAI OAuth response" {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// pi v1.4.0 auth/oauth/xai.ts accepts finite positive expiry seconds; Go must not
// turn a far-future device authorization into a negative int duration.
func TestParseXaiDeviceCodeSaturatesLargeFiniteExpiry(t *testing.T) {
	device, err := parseXaiDeviceCode(map[string]any{
		"device_code": "d", "user_code": "u", "verification_uri": "https://x.ai/device",
		"expires_in": float64(1e308),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := int(^uint(0) >> 1)
	if device.ExpiresInSeconds != want {
		t.Fatalf("expires_in seconds = %d, want saturated %d", device.ExpiresInSeconds, want)
	}
}

func TestXaiCredentialsFromTokenResponse(t *testing.T) {
	credential, err := xaiCredentialsFromTokenResponse(map[string]any{
		"access_token": "access", "refresh_token": "refresh", "expires_in": float64(100),
	}, "")
	if err != nil || credential.Access != "access" || credential.Refresh != "refresh" {
		t.Fatalf("credential = %+v err = %v", credential, err)
	}
	// A refresh response without a rotated token keeps the previous one.
	credential, err = xaiCredentialsFromTokenResponse(map[string]any{"access_token": "access-2"}, "refresh-1")
	if err != nil || credential.Refresh != "refresh-1" {
		t.Fatalf("credential = %+v err = %v", credential, err)
	}
	// A missing expiry uses the default lifetime.
	if _, err := xaiCredentialsFromTokenResponse(map[string]any{"access_token": "a", "refresh_token": "r"}, ""); err != nil {
		t.Fatalf("err = %v", err)
	}
	// A missing refresh token with no previous value is an error.
	if _, err := xaiCredentialsFromTokenResponse(map[string]any{"access_token": "a"}, ""); err == nil {
		t.Fatal("expected an error")
	}
}

func TestXaiDeviceCodeFlow(t *testing.T) {
	fastDeviceCodeFlows(t)
	var tokenCalls int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/oauth2/device/code":
			body := readForm(t, request)
			if body.Get("client_id") != XAIClientID || body.Get("referrer") != "pi" {
				t.Errorf("device body = %v", body)
			}
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(`{"device_code":"device-1","user_code":"CODE","verification_uri":"https://x.ai/device","expires_in":600,"interval":1}`))
		case "/oauth2/token":
			tokenCalls++
			body := readForm(t, request)
			if body.Get("grant_type") != "urn:ietf:params:oauth:grant-type:device_code" {
				t.Errorf("grant = %s", body.Get("grant_type"))
			}
			writer.Header().Set("Content-Type", "application/json")
			if tokenCalls == 1 {
				writer.WriteHeader(http.StatusBadRequest)
				_, _ = writer.Write([]byte(`{"error":"authorization_pending"}`))
				return
			}
			_, _ = writer.Write([]byte(`{"access_token":"xai-access","refresh_token":"xai-refresh","expires_in":3600}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	withXaiURLs(t, server.URL, func() {
		var notified []AuthEvent
		credential, err := LoginXai(&AuthInteraction{
			Ctx:    context.Background(),
			Notify: func(event AuthEvent) { notified = append(notified, event) },
		})
		if err != nil {
			t.Fatal(err)
		}
		if credential.Access != "xai-access" || credential.Refresh != "xai-refresh" {
			t.Fatalf("credential = %+v", credential)
		}
		if len(notified) != 1 || notified[0].Type != AuthEventDeviceCode || notified[0].UserCode != "CODE" ||
			notified[0].VerificationURI != "https://x.ai/device" || notified[0].ExpiresSeconds != 600 {
			t.Fatalf("notifications = %+v", notified)
		}
	})

	// Error responses map to the upstream messages.
	failServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/oauth2/device/code":
			writer.WriteHeader(http.StatusBadRequest)
			_, _ = writer.Write([]byte(`{"error":"invalid_client","error_description":"bad client"}`))
		default:
			writer.WriteHeader(http.StatusBadRequest)
			_, _ = writer.Write([]byte(`{"error":"access_denied"}`))
		}
	}))
	defer failServer.Close()
	withXaiURLs(t, failServer.URL, func() {
		_, err := RequestXaiDeviceCode(context.Background())
		if err == nil || err.Error() != "xAI OAuth device authorization failed (HTTP 400): invalid_client: bad client" {
			t.Fatalf("err = %v", err)
		}
		_, err = PollXaiForTokens(context.Background(), &XaiDeviceCode{
			DeviceCode: "d", VerificationURI: "https://x.ai/d", ExpiresInSeconds: 60, IntervalSeconds: new(float64(1)),
		})
		if err == nil || err.Error() != "xAI device authorization was denied" {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestXaiRefresh(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body := readForm(t, request)
		if body.Get("grant_type") != "refresh_token" || body.Get("refresh_token") != "refresh-1" {
			t.Errorf("body = %v", body)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"access_token":"new-access"}`))
	}))
	defer server.Close()
	withXaiURLs(t, server.URL, func() {
		credential, err := RefreshXaiToken(context.Background(), "refresh-1")
		if err != nil {
			t.Fatal(err)
		}
		if credential.Access != "new-access" || credential.Refresh != "refresh-1" {
			t.Fatalf("credential = %+v", credential)
		}
	})
}

func TestKimiDeviceCodeFlow(t *testing.T) {
	fastDeviceCodeFlows(t)
	t.Setenv("KIMI_CODE_OAUTH_HOST", "")
	t.Setenv("KIMI_OAUTH_HOST", "")
	if host := KimiCodingOAuthHost(); host != KimiCodingDefaultOAuthHost {
		t.Fatalf("host = %s", host)
	}
	t.Setenv("KIMI_CODE_OAUTH_HOST", "https://override.example///")
	if host := KimiCodingOAuthHost(); host != "https://override.example" {
		t.Fatalf("host = %s", host)
	}
	t.Setenv("KIMI_CODE_OAUTH_HOST", "")
	t.Setenv("KIMI_OAUTH_HOST", "https://env2.example")
	if host := KimiCodingOAuthHost(); host != "https://env2.example" {
		t.Fatalf("host = %s", host)
	}
	t.Setenv("KIMI_OAUTH_HOST", "")

	polls := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/api/oauth/device_authorization":
			body := readForm(t, request)
			if body.Get("client_id") != KimiCodingClientID {
				t.Errorf("body = %v", body)
			}
			_, _ = writer.Write([]byte(`{"device_code":"d1","user_code":"U1","verification_uri":"https://auth.kimi.com/device","verification_uri_complete":"https://auth.kimi.com/device?code=U1","interval":1,"expires_in":600}`))
		case "/api/oauth/token":
			polls++
			if polls == 1 {
				writer.WriteHeader(http.StatusBadRequest)
				_, _ = writer.Write([]byte(`{"error":"slow_down","interval":1}`))
				return
			}
			_, _ = writer.Write([]byte(`{"access_token":"kimi-access","refresh_token":"kimi-refresh","expires_in":1800}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	// Point the flow at the test host through the env override.
	t.Setenv("KIMI_CODE_OAUTH_HOST", server.URL)
	var notified []AuthEvent
	credential, err := LoginKimiCoding(&AuthInteraction{
		Ctx:    context.Background(),
		Notify: func(event AuthEvent) { notified = append(notified, event) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if credential.Access != "kimi-access" || credential.Refresh != "kimi-refresh" {
		t.Fatalf("credential = %+v", credential)
	}
	if len(notified) != 1 || notified[0].Type != AuthEventDeviceCode ||
		notified[0].VerificationURI != "https://auth.kimi.com/device?code=U1" ||
		notified[0].IntervalSeconds != 1 || notified[0].ExpiresSeconds != 600 {
		t.Fatalf("notifications = %+v", notified)
	}
	if polls < 2 {
		t.Fatalf("polls = %d", polls)
	}
}

// kimi-coding.ts trustedHttpUrl uses WHATWG URL and returns its normalized href.
func TestTrustedHTTPURLMatchesWHATWGSpecialSchemes(t *testing.T) {
	if got, ok := trustedHTTPURL("https:"); ok {
		t.Fatalf("https: resolved to %q; want invalid URL", got)
	}
	if got, ok := trustedHTTPURL("http:example.com/mcp"); !ok || got != "http://example.com/mcp" {
		t.Fatalf("special-scheme URL = %q, %v; want normalized HTTP URL", got, ok)
	}
}

func TestKimiDeviceAuthorizationValidation(t *testing.T) {
	// A missing field or an untrusted verification URI is rejected.
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"device_code":"d","user_code":"u","verification_uri":"javascript:x","verification_uri_complete":"javascript:y"}`))
	}))
	defer server.Close()
	if _, err := StartKimiDeviceAuthorization(context.Background(), server.URL); err == nil ||
		!strings.HasPrefix(err.Error(), "Invalid Kimi Code device authorization response: ") {
		t.Fatalf("err = %v", err)
	}

	// The reference's field test is typeof, not a non-empty check: an empty
	// device_code or user_code is a valid string and is accepted, and only a
	// missing or wrong-typed member is rejected (D629).
	emptyServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"device_code":"","user_code":"","verification_uri":"https://kimi.example/","verification_uri_complete":"https://kimi.example/?c=1"}`))
	}))
	defer emptyServer.Close()
	device, err := StartKimiDeviceAuthorization(context.Background(), emptyServer.URL)
	if err != nil {
		t.Fatalf("an empty device_code must pass the typeof field check: %v", err)
	}
	if device.DeviceCode != "" || device.UserCode != "" {
		t.Fatalf("device = %+v", device)
	}
	// A wrong-typed member is still rejected.
	numberServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"device_code":7,"user_code":"u","verification_uri":"https://kimi.example/","verification_uri_complete":"https://kimi.example/?c=1"}`))
	}))
	defer numberServer.Close()
	if _, err := StartKimiDeviceAuthorization(context.Background(), numberServer.URL); err == nil {
		t.Fatal("a numeric device_code must be rejected")
	}

	// D760: kimi-coding.ts:91-94 keeps the raw JavaScript number, so a fractional
	// `interval` survives to the poll loop, which floors interval*1000. D759 widened
	// this struct's field to float64 but left the truncating local in place, so
	// `interval: 2.7` still arrived as 2.
	fractionalServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"device_code":"d","user_code":"u","verification_uri":"https://kimi.example/","verification_uri_complete":"https://kimi.example/?c=1","interval":2.7}`))
	}))
	defer fractionalServer.Close()
	fractional, err := StartKimiDeviceAuthorization(context.Background(), fractionalServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	if fractional.IntervalSeconds != 2.7 {
		t.Fatalf("interval = %v, want 2.7", fractional.IntervalSeconds)
	}
	if got := deviceCodeIntervalDurationFromSeconds(fractional.IntervalSeconds).Milliseconds(); got != 2700 {
		t.Fatalf("poll interval = %d ms, want 2700", got)
	}

	// A failing status reports upstream's message.
	failServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusBadGateway)
		_, _ = writer.Write([]byte("  "))
	}))
	defer failServer.Close()
	// The raw response text is appended, matching upstream's `: ${text}`.
	if _, err := StartKimiDeviceAuthorization(context.Background(), failServer.URL); err == nil ||
		err.Error() != "Kimi Code device authorization failed with status 502:   " {
		t.Fatalf("err = %v", err)
	}
}

func TestKimiTokenPollErrors(t *testing.T) {
	fastDeviceCodeFlows(t)
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{500, `{"error":"server_error"}`, `Kimi Code device token request failed with status 500: {"error":"server_error"}`},
		{400, `{"error":"expired_token"}`, "Kimi Code device authorization expired. Please restart login."},
		{400, `{"error":"access_denied"}`, "Kimi Code login was denied."},
		{400, `{"error":"weird","error_description":"because"}`, "Kimi Code device token request failed (status 400): weird: because"},
	}
	for _, testCase := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			writer.WriteHeader(testCase.status)
			_, _ = writer.Write([]byte(testCase.body))
		}))
		device := &KimiDeviceAuthorization{
			DeviceCode: "d", IntervalSeconds: 1, ExpiresInSeconds: 60,
			VerificationURI: "https://auth.kimi.com/device", VerificationURIComplete: "https://auth.kimi.com/device",
		}
		_, err := PollKimiForToken(context.Background(), server.URL, device)
		server.Close()
		if err == nil || err.Error() != testCase.want {
			t.Errorf("status %d body %s: err = %v, want %q", testCase.status, testCase.body, err, testCase.want)
		}
	}

	// A 2xx response without an access token reports the field error.
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"access_token":"a"}`))
	}))
	defer server.Close()
	device := &KimiDeviceAuthorization{DeviceCode: "d", IntervalSeconds: 1, ExpiresInSeconds: 60}
	if _, err := PollKimiForToken(context.Background(), server.URL, device); err == nil ||
		!strings.Contains(err.Error(), "Kimi Code token poll response missing fields") {
		t.Fatalf("err = %v", err)
	}
}

func TestKimiRefresh(t *testing.T) {
	delays := fastOAuthRetries(t)
	t.Setenv("KIMI_CODE_OAUTH_HOST", "")
	t.Setenv("KIMI_OAUTH_HOST", "")

	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		attempts++
		writer.Header().Set("Content-Type", "application/json")
		if attempts == 1 {
			// A retryable status is retried with backoff.
			writer.WriteHeader(http.StatusServiceUnavailable)
			_, _ = writer.Write([]byte(`{"error":"unavailable"}`))
			return
		}
		_, _ = writer.Write([]byte(`{"access_token":"new","refresh_token":"rotated","expires_in":900}`))
	}))
	defer server.Close()

	token, err := RefreshKimiToken(context.Background(), server.URL, "refresh-1")
	if err != nil {
		t.Fatal(err)
	}
	if token.Access != "new" || token.Refresh != "rotated" || attempts != 2 {
		t.Fatalf("token = %+v attempts = %d", token, attempts)
	}
	// The 503 was retried after a 1000ms backoff (1000ms*(1<<(attempt-1))).
	if want := []time.Duration{time.Second}; !reflect.DeepEqual(*delays, want) {
		t.Fatalf("backoff schedule = %v, want %v", *delays, want)
	}

	// A 401 is terminal with upstream's message.
	authServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusUnauthorized)
		_, _ = writer.Write([]byte(`{"error_description":"expired"}`))
	}))
	defer authServer.Close()
	if _, err := RefreshKimiToken(context.Background(), authServer.URL, "r"); err == nil ||
		!strings.Contains(err.Error(), "Kimi Code token refresh unauthorized (status 401)") {
		t.Fatalf("err = %v", err)
	}

	// A non-retryable 400 reports the body.
	badServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusBadRequest)
		_, _ = writer.Write([]byte(`{"error":"invalid_request"}`))
	}))
	defer badServer.Close()
	if _, err := RefreshKimiToken(context.Background(), badServer.URL, "r"); err == nil ||
		!strings.Contains(err.Error(), "Kimi Code token refresh failed with status 400") {
		t.Fatalf("err = %v", err)
	}
}

func TestDeviceFlowAuthDefinitions(t *testing.T) {
	xai := XaiOAuth()
	if xai.Name != "xAI (Grok/X subscription)" || !xai.IsSubscription ||
		xai.LoginLabel != "Sign in with SuperGrok or X Premium" {
		t.Fatalf("xai = %+v", xai)
	}
	modelAuth, err := xai.ToAuth(&OAuthCredential{Access: "access"})
	if err != nil || modelAuth.APIKey != "access" {
		t.Fatalf("model auth = %+v err = %v", modelAuth, err)
	}

	kimi := KimiCodingOAuth()
	if kimi.Name != "Kimi Code (subscription)" || kimi.LoginLabel != "Sign in with Kimi Code" {
		t.Fatalf("kimi = %+v", kimi)
	}
	modelAuth, err = kimi.ToAuth(&OAuthCredential{Access: "access"})
	if err != nil || modelAuth.Headers["Authorization"] == nil || *modelAuth.Headers["Authorization"] != "Bearer access" {
		t.Fatalf("model auth = %+v err = %v", modelAuth, err)
	}
	if _, err := kimi.ToAuth(nil); err == nil {
		t.Fatal("nil credentials must be rejected")
	}
}

func readForm(t *testing.T, request *http.Request) url.Values {
	t.Helper()
	raw, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatalf("read form: %v", err)
	}
	values, err := url.ParseQuery(string(raw))
	if err != nil {
		t.Fatalf("form = %q: %v", raw, err)
	}
	return values
}

// withXaiURLs points the xAI endpoints at a test server.
func withXaiURLs(t *testing.T, base string, run func()) {
	t.Helper()
	originalDevice, originalToken := xaiDeviceCodeURL, xaiTokenURLValue
	xaiDeviceCodeURL = base + "/oauth2/device/code"
	xaiTokenURLValue = base + "/oauth2/token"
	defer func() {
		xaiDeviceCodeURL = originalDevice
		xaiTokenURLValue = originalToken
	}()
	run()
}

// D759: device-code.ts:52-53 and :85 compute the poll interval in MILLISECONDS
// from a JavaScript `number`: Math.floor(seconds * 1000), floored at 1000 ms.
// The port converted an `int`, so a fractional server interval lost its
// fraction before the multiply — `interval: 2.7` polled every 2000 ms where the
// reference polls every 2700 ms, a 26% faster loop that invites a `slow_down`.
func TestDeviceCodeIntervalKeepsAFractionalInterval(t *testing.T) {
	for _, tc := range []struct {
		seconds float64
		wantMS  int64
	}{
		{2.7, 2700},
		{1.5, 1500},
		{1.999, 1999},
		{0.5, 1000}, // floored at the 1 s minimum
		{0.0001, 1000},
		{5, 5000},
	} {
		got := deviceCodeIntervalDurationFromSeconds(tc.seconds)
		if got.Milliseconds() != tc.wantMS {
			t.Errorf("interval %v s = %d ms, want %d", tc.seconds, got.Milliseconds(), tc.wantMS)
		}
	}
}

// A JSON number outside float64 range (`1e400`) makes `encoding/json` reject the
// whole document, where JavaScript's `JSON.parse` yields `Infinity`/`-Infinity`
// and the reference only rejects the field it reads (`JSON.parse` then
// `Number.isFinite`, auth/oauth/xai.ts:41-48). A field the port never reads must
// therefore not discard a token response. D839.
func TestOAuthResponseToleratesOutOfRangeNumbers(t *testing.T) {
	// A field neither flow reads, out of range: the document still parses, and
	// the access/refresh token it carries is kept.
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"access_token":"a","refresh_token":"r","expires_in":3600,"x_quota":1e400}`))
	}))
	defer server.Close()
	response, err := oauthPostForm(context.Background(), server.URL, map[string]string{}, true,
		func(status int) string { return "unexpected" })
	if err != nil {
		t.Fatalf("an out-of-range field the port never reads discarded the response: %v", err)
	}
	if response.Body["access_token"] != "a" || response.Body["refresh_token"] != "r" {
		t.Fatalf("body = %v, want the access and refresh token", response.Body)
	}
	// The field a flow does read still fails, and names the field rather than
	// reporting the whole document as invalid JSON.
	server2 := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"device_code":"d","user_code":"u","verification_uri":"https://x.ai/device","expires_in":1e400}`))
	}))
	defer server2.Close()
	response, err = oauthPostForm(context.Background(), server2.URL, map[string]string{}, true,
		func(status int) string { return "unexpected" })
	if err != nil {
		t.Fatalf("posting a device-code document with an out-of-range expires_in: %v", err)
	}
	if _, err := parseXaiDeviceCode(response.Body); err == nil || !strings.Contains(err.Error(), "expires_in") {
		t.Fatalf("err = %v, want an expires_in field error", err)
	}
	// The Meta flow reads `access_token` from the same shape, so it must keep
	// the token too.
	server3 := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"access_token":"tok","x_quota":1e400}`))
	}))
	defer server3.Close()
	request, err := http.NewRequest(http.MethodGet, server3.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, body, _, err := metaDo(context.Background(), request)
	if err != nil {
		t.Fatalf("meta response: %v", err)
	}
	if body["access_token"] != "tok" {
		t.Fatalf("meta body = %v, want the access token", body)
	}
}

// pi v1.10.0 23b38e60d auth/oauth/kimi-coding.ts parseTokenResponse gates
// expires_in with Number.isFinite, so a number JSON.parse latches to +Infinity
// (an out-of-range literal, D839) rejects the response instead of being
// accepted. Accepting it wrote an expiry of math.MaxInt64, so the credential
// never refreshed again.
func TestParseKimiTokenResponseRejectsNonFiniteExpiry(t *testing.T) {
	body, ok := ParseJavaScriptRecord([]byte(`{"access_token":"a","refresh_token":"r","expires_in":1e400}`))
	if !ok {
		t.Fatal("the record did not decode; the fixture must reach the field gate")
	}
	if _, err := parseKimiTokenResponse(body, "refresh"); err == nil {
		t.Fatal("an infinite expires_in was accepted, want the missing-fields error")
	}
}

// Reference: pi v1.10.0 (23b38e60d) auth/oauth/kimi-coding.ts:91-95 gates the
// interval with Number.isFinite. JSON.parse maps an out-of-range literal to
// Infinity, so the reference keeps the 5-second default; the port stored
// Infinity, which the poll loop treats as a ~24.8-day sleep.
func TestKimiDeviceAuthorizationDefaultsNonFiniteInterval(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"device_code":"d","user_code":"u","verification_uri":"https://kimi.example/","verification_uri_complete":"https://kimi.example/?c=1","interval":1e400}`))
	}))
	defer server.Close()
	device, err := StartKimiDeviceAuthorization(context.Background(), server.URL)
	if err != nil {
		t.Fatal(err)
	}
	if device.IntervalSeconds != KimiCodingDefaultPollInterval {
		t.Fatalf("interval = %v, want %d", device.IntervalSeconds, KimiCodingDefaultPollInterval)
	}
}

// Reference: pi v1.11.0 968e93846 auth/oauth/kimi-coding.ts readJson catches a
// malformed response body and returns null. Starting the authorization reports
// that null in the invalid-response error (or the parsed array), and a refresh
// treats a 2xx malformed body as the missing-fields error without retrying.
func TestKimiMalformedJSONResponsesMatchReadJson(t *testing.T) {
	serve := func(body string) (*httptest.Server, *int) {
		calls := 0
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			calls++
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(body))
		}))
		return server, &calls
	}
	invalidServer, _ := serve("not json")
	defer invalidServer.Close()
	if _, err := StartKimiDeviceAuthorization(context.Background(), invalidServer.URL); err == nil ||
		err.Error() != "Invalid Kimi Code device authorization response: null" {
		t.Fatalf("invalid JSON start err = %v", err)
	}
	arrayServer, _ := serve("[]")
	defer arrayServer.Close()
	if _, err := StartKimiDeviceAuthorization(context.Background(), arrayServer.URL); err == nil ||
		err.Error() != "Invalid Kimi Code device authorization response: []" {
		t.Fatalf("array start err = %v", err)
	}

	delays := fastOAuthRetries(t)
	refreshServer, refreshCalls := serve("not json")
	defer refreshServer.Close()
	if _, err := RefreshKimiToken(context.Background(), refreshServer.URL, "refresh"); err == nil ||
		err.Error() != "Kimi Code token refresh response missing fields: null" {
		t.Fatalf("invalid JSON refresh err = %v", err)
	}
	if *refreshCalls != 1 || len(*delays) != 0 {
		t.Fatalf("invalid JSON refresh calls = %d delays = %v, want one attempt", *refreshCalls, *delays)
	}
}

// Reference: pi v1.11.0 968e93846 auth/oauth/kimi-coding.ts readJson and
// xai.ts postForm parse with JSON.parse and stringify error payloads with
// JSON.stringify: an out-of-range number in an array parses to Infinity and
// serializes as null, and object members keep wire order.
func TestOAuthResponseDocumentsPreserveOrderAndArrays(t *testing.T) {
	serve := func(body string) *httptest.Server {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(body))
		}))
		t.Cleanup(server.Close)
		return server
	}

	arrayServer := serve(`[1e400]`)
	if _, err := StartKimiDeviceAuthorization(context.Background(), arrayServer.URL); err == nil ||
		err.Error() != "Invalid Kimi Code device authorization response: [null]" {
		t.Fatalf("array with out-of-range number err = %v", err)
	}

	orderedServer := serve(`{"verification_uri":"https://kimi.example/","user_code":"u"}`)
	if _, err := StartKimiDeviceAuthorization(context.Background(), orderedServer.URL); err == nil ||
		err.Error() != `Invalid Kimi Code device authorization response: {"verification_uri":"https://kimi.example/","user_code":"u"}` {
		t.Fatalf("ordered invalid response err = %v", err)
	}

	refreshServer := serve(`{"refresh_token":"r","access_token":1,"z":2}`)
	if _, err := RefreshKimiToken(context.Background(), refreshServer.URL, "refresh"); err == nil ||
		err.Error() != `Kimi Code token refresh response missing fields: {"refresh_token":"r","access_token":1,"z":2}` {
		t.Fatalf("ordered refresh error = %v", err)
	}

	xaiServer := serve(`[1e400]`)
	withXaiURLs(t, xaiServer.URL, func() {
		if _, err := RequestXaiDeviceCode(context.Background()); err == nil ||
			err.Error() != "Invalid xAI OAuth response field: device_code" {
			t.Fatalf("xAI array with out-of-range number err = %v", err)
		}
	})
}
