package ai

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// Port of the Anthropic SDK's OIDC federation exchange (pi a9424cd43).

func TestRequireSecureTokenEndpoint(t *testing.T) {
	for _, baseURL := range []string{"", "https://api.anthropic.com", "http://127.0.0.1:8080", "http://localhost", "http://[::1]:1"} {
		if err := RequireSecureTokenEndpoint(baseURL); err != nil {
			t.Fatalf("%q: %v", baseURL, err)
		}
	}
	for _, baseURL := range []string{"http://example.com", "ftp://api.anthropic.com", "://bad"} {
		if err := RequireSecureTokenEndpoint(baseURL); err == nil {
			t.Fatalf("%q must be rejected", baseURL)
		}
	}
}

func TestRedactSensitive(t *testing.T) {
	redacted := RedactSensitive(`{"error":"invalid_grant","error_description":"bad","access_token":"secret","assertion":"jwt"}`)
	var decoded map[string]any
	if err := json.Unmarshal([]byte(redacted), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["error"] != "invalid_grant" || decoded["error_description"] != "bad" {
		t.Fatalf("redacted = %s", redacted)
	}
	if _, present := decoded["access_token"]; present {
		t.Fatalf("redacted = %s", redacted)
	}
	// A non-JSON body is truncated.
	long := strings.Repeat("x", 2500)
	truncated := RedactSensitive(long)
	if !strings.Contains(truncated, "more chars>") || len(truncated) > 2050 {
		t.Fatalf("truncated = %q", truncated)
	}
	// The limit counts characters, as String.prototype.slice does, so a
	// multi-byte body must not be cut inside a rune: a byte cut leaves invalid
	// UTF-8 that MarshalJSON turns into U+FFFD.
	multiByte := strings.Repeat("\u4e2d", 2500)
	truncatedMulti := RedactSensitive(multiByte)
	if !utf8.ValidString(truncatedMulti) {
		t.Fatalf("truncated multi-byte body is not valid UTF-8: %q", truncatedMulti)
	}
	if want := strings.Repeat("\u4e2d", maxErrorBodyChars) + "... <500 more chars>"; truncatedMulti != want {
		t.Fatalf("truncated multi-byte body = %q, want the first %d characters then the marker", truncatedMulti, maxErrorBodyChars)
	}
	// The unit is the UTF-16 code unit, so an astral character counts as two:
	// 1500 of them are 3000 units and must be truncated, which a rune count of
	// 1500 would not do.
	astral := strings.Repeat("\U0001F600", 1500)
	truncatedAstral := RedactSensitive(astral)
	if !strings.Contains(truncatedAstral, "<1000 more chars>") {
		t.Fatalf("truncated astral body = %q, want 3000 units seen as 2000 kept and 1000 removed", truncatedAstral)
	}
	if !utf8.ValidString(truncatedAstral) {
		t.Fatalf("truncated astral body is not valid UTF-8: %q", truncatedAstral)
	}
	// A mix keeps the byte-independent count too.
	mixed := strings.Repeat("a\u4e2d", 1200)
	if got, want := RedactSensitive(mixed), strings.Repeat("a\u4e2d", 1000)+"... <400 more chars>"; got != want {
		t.Fatalf("truncated mixed body = %q, want %q", got, want)
	}
}

func writeIdentityToken(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExchangeFederationToken(t *testing.T) {
	var received map[string]string
	var beta, userAgent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != FederationTokenEndpoint {
			t.Errorf("path = %s", r.URL.Path)
		}
		beta = r.Header.Get("anthropic-beta")
		userAgent = r.Header.Get("User-Agent")
		_ = json.NewDecoder(r.Body).Decode(&received)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"tok","token_type":"Bearer","expires_in":3600}`))
	}))
	defer server.Close()
	config := FederationConfig{
		IdentityTokenFile: writeIdentityToken(t, "jwt-assertion"),
		FederationRuleID:  "fdr-1", OrganizationID: "org-1", ServiceAccountID: "svc-1", WorkspaceID: "wrkspc_1",
		BaseURL: server.URL,
		Now:     func() time.Time { return time.Unix(1_000_000, 0) },
	}
	token, err := ExchangeFederationToken(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	if token.Token != "tok" || token.ExpiresAtUnix != 1_000_000+3600 {
		t.Fatalf("token = %+v", token)
	}
	if received["grant_type"] != GrantTypeJWTBearer || received["assertion"] != "jwt-assertion" ||
		received["federation_rule_id"] != "fdr-1" || received["organization_id"] != "org-1" ||
		received["service_account_id"] != "svc-1" || received["workspace_id"] != "wrkspc_1" {
		t.Fatalf("body = %+v", received)
	}
	if beta != OAuthAPIBetaHeader+","+FederationBetaHeader || userAgent == "" {
		t.Fatalf("headers = %q, %q", beta, userAgent)
	}
}

func TestExchangeFederationTokenErrors(t *testing.T) {
	// A 401 surfaces the guidance and the request id.
	unauthorized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Request-Id", "req-1")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","access_token":"secret"}`))
	}))
	defer unauthorized.Close()
	config := FederationConfig{IdentityTokenFile: writeIdentityToken(t, "jwt"), FederationRuleID: "r",
		OrganizationID: "o", BaseURL: unauthorized.URL}
	_, err := ExchangeFederationToken(context.Background(), config)
	if err == nil {
		t.Fatal("a 401 must fail")
	}
	var identityError *WorkloadIdentityError
	if !errors.As(err, &identityError) || identityError.Status != 401 || identityError.RequestID != "req-1" {
		t.Fatalf("err = %+v", err)
	}
	if !strings.Contains(identityError.Message, "Workload identity page") ||
		!strings.Contains(identityError.Message, "ANTHROPIC_WORKSPACE_ID") ||
		strings.Contains(identityError.Message, "secret") {
		t.Fatalf("message = %q", identityError.Message)
	}
	// A missing access_token fails.
	missing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"token_type":"Bearer","expires_in":1}`))
	}))
	defer missing.Close()
	config.BaseURL = missing.URL
	if _, err := ExchangeFederationToken(context.Background(), config); err == nil {
		t.Fatal("a missing access_token must fail")
	}
	// An over-large assertion fails client-side.
	config = FederationConfig{IdentityTokenFile: writeIdentityToken(t, strings.Repeat("x", 17*1024)),
		FederationRuleID: "r", OrganizationID: "o", BaseURL: missing.URL}
	if _, err := ExchangeFederationToken(context.Background(), config); err == nil ||
		!strings.Contains(err.Error(), "assertion limit") {
		t.Fatalf("err = %v", err)
	}
	// A missing identity token file fails.
	config = FederationConfig{IdentityTokenFile: filepath.Join(t.TempDir(), "absent"),
		FederationRuleID: "r", OrganizationID: "o", BaseURL: missing.URL}
	if _, err := ExchangeFederationToken(context.Background(), config); err == nil {
		t.Fatal("a missing identity token file must fail")
	}
}

// v1.5.2 delegates the exchange to @anthropic-ai/sdk
// lib/credentials/oidc-federation.ts, which reads the response through
// parseTokenResponse and then applies `Number(data.expires_in)`
// (lib/credentials/types.ts). A numeric string, a bool, a one-element array
// and null therefore coerce to a finite expiry, while an absent key or a
// non-numeric value becomes the missing-fields error.
func TestExchangeFederationTokenCoercesExpiresIn(t *testing.T) {
	const nowUnix = int64(1_000_000)
	cases := []struct {
		label  string
		body   string
		expiry int64
		fails  bool
	}{
		{"number", `{"access_token":"t","expires_in":3600}`, nowUnix + 3600, false},
		{"numeric string", `{"access_token":"t","expires_in":"3600"}`, nowUnix + 3600, false},
		{"bool", `{"access_token":"t","expires_in":true}`, nowUnix + 1, false},
		{"single-element array", `{"access_token":"t","expires_in":[7]}`, nowUnix + 7, false},
		{"null", `{"access_token":"t","expires_in":null}`, nowUnix, false},
		{"absent", `{"access_token":"t"}`, 0, true},
		{"non-numeric string", `{"access_token":"t","expires_in":"soon"}`, 0, true},
		{"object", `{"access_token":"t","expires_in":{}}`, 0, true},
	}
	for _, testCase := range cases {
		t.Run(testCase.label, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(testCase.body))
			}))
			defer server.Close()
			config := FederationConfig{
				IdentityTokenFile: writeIdentityToken(t, "jwt"),
				FederationRuleID:  "r", OrganizationID: "o", BaseURL: server.URL,
				Now: func() time.Time { return time.Unix(nowUnix, 0) },
			}
			token, err := ExchangeFederationToken(context.Background(), config)
			if testCase.fails {
				if err == nil || !strings.Contains(err.Error(), "missing required fields") {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if token.ExpiresAtUnix != testCase.expiry {
				t.Fatalf("expiry = %d, want %d", token.ExpiresAtUnix, testCase.expiry)
			}
		})
	}
}

func TestResolveFederationConfig(t *testing.T) {
	env := ProviderEnv{
		AnthropicFederationRuleIDEnv: "fdr", AnthropicOrganizationIDEnv: "org",
		AnthropicIdentityTokenFileEnv: "/tmp/token", AnthropicServiceAccountIDEnv: "svc",
		AnthropicWorkspaceIDEnv: "wrkspc",
	}
	config, ok := ResolveFederationConfig(env)
	if !ok || config.FederationRuleID != "fdr" || config.OrganizationID != "org" ||
		config.IdentityTokenFile != "/tmp/token" || config.ServiceAccountID != "svc" || config.WorkspaceID != "wrkspc" {
		t.Fatalf("config = %+v, %v", config, ok)
	}
	if _, ok := ResolveFederationConfig(ProviderEnv{AnthropicFederationRuleIDEnv: "fdr"}); ok {
		t.Fatal("the three required variables are needed")
	}
}

// The pinned SDK's oidc-federation.ts adds finite expires_in as a JS Number;
// token-cache.ts therefore reuses this far-future token rather than re-exchanging.
func TestFederationTokenCacheLargeExpiryStaysCached(t *testing.T) {
	var exchanges atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		exchanges.Add(1)
		_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":9223372036854775807}`))
	}))
	defer server.Close()
	cache := NewFederationTokenCache(FederationConfig{
		IdentityTokenFile: writeIdentityToken(t, "jwt"), FederationRuleID: "r", OrganizationID: "o",
		BaseURL: server.URL, Now: func() time.Time { return time.Unix(1_000_000, 0) },
	})

	for call := range 2 {
		if token, err := cache.Token(context.Background()); err != nil || token != "tok" {
			t.Fatalf("call %d: token=%q err=%v", call+1, token, err)
		}
	}
	if got := exchanges.Load(); got != 1 {
		t.Fatalf("exchanges = %d, want the far-future token to be reused", got)
	}
}

// The SDK's token-cache.ts compares remaining lifetime to its refresh threshold;
// an extreme positive threshold must not make an almost expired token reusable.
func TestFederationTokenCacheLargeRefreshBackoffDoesNotReuseExpiredToken(t *testing.T) {
	var exchanges atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		exchanges.Add(1)
		_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":1}`))
	}))
	defer server.Close()
	cache := NewFederationTokenCache(FederationConfig{
		IdentityTokenFile: writeIdentityToken(t, "jwt"), FederationRuleID: "r", OrganizationID: "o",
		BaseURL: server.URL, Now: func() time.Time { return time.Unix(1_000_000, 0) },
	})
	cache.RefreshBackoff = math.MaxInt64

	for call := range 2 {
		if token, err := cache.Token(context.Background()); err != nil || token != "tok" {
			t.Fatalf("call %d: token=%q err=%v", call+1, token, err)
		}
	}
	if got := exchanges.Load(); got != 2 {
		t.Fatalf("exchanges = %d, want expired token to refresh despite large backoff", got)
	}
}

func TestFederationTokenCache(t *testing.T) {
	exchanges := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		exchanges++
		_, _ = w.Write([]byte(`{"access_token":"tok` + strconv.Itoa(exchanges) + `","expires_in":3600}`))
	}))
	defer server.Close()
	now := time.Unix(1_000_000, 0)
	cache := NewFederationTokenCache(FederationConfig{
		IdentityTokenFile: writeIdentityToken(t, "jwt"), FederationRuleID: "r", OrganizationID: "o",
		BaseURL: server.URL, Now: func() time.Time { return now },
	})
	first, err := cache.Token(context.Background())
	if err != nil || first != "tok1" {
		t.Fatalf("token = %q, %v", first, err)
	}
	second, err := cache.Token(context.Background())
	if err != nil || second != "tok1" || exchanges != 1 {
		t.Fatalf("token = %q, exchanges = %d, %v", second, exchanges, err)
	}
	// Past expiry the cache re-exchanges.
	now = now.Add(4000 * time.Second)
	third, err := cache.Token(context.Background())
	if err != nil || third != "tok2" || exchanges != 2 {
		t.Fatalf("token = %q, exchanges = %d, %v", third, exchanges, err)
	}
}

func TestBuildAnthropicRequestFederationBearer(t *testing.T) {
	model := &Model{Provider: "anthropic", ID: "m", BaseURL: "https://api.anthropic.com", API: APIAnthropicMessages}
	request, err := BuildAnthropicRequest(context.Background(), model, &AnthropicMessageCreateParams{},
		anthropicClientOptions{FederationBearer: "fed-token"})
	if err != nil {
		t.Fatal(err)
	}
	if got := request.Header.Get("Authorization"); got != "Bearer fed-token" {
		t.Fatalf("authorization = %q", got)
	}
	if got := request.Header.Get("X-Api-Key"); got != "" {
		t.Fatalf("x-api-key = %q", got)
	}
}

func TestAnthropicFederationBearer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == FederationTokenEndpoint {
			_, _ = w.Write([]byte(`{"access_token":"fed","expires_in":3600}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	env := ProviderEnv{
		AnthropicFederationRuleIDEnv: "rule-" + t.Name(), AnthropicOrganizationIDEnv: "org",
		AnthropicIdentityTokenFileEnv: writeIdentityToken(t, "jwt"),
	}
	model := &Model{Provider: "anthropic", ID: "m", BaseURL: server.URL, API: APIAnthropicMessages}
	token, present, err := anthropicFederationBearer(context.Background(), model, env)
	if err != nil || !present || token != "fed" {
		t.Fatalf("token = %q, %v, %v", token, present, err)
	}
	// Another provider never uses Anthropic federation.
	if _, present, _ := anthropicFederationBearer(context.Background(), &Model{Provider: "openai"}, env); present {
		t.Fatal("a non-anthropic provider must not federate")
	}
	// No federation env means no token.
	if _, present, _ := anthropicFederationBearer(context.Background(), model, nil); present {
		t.Fatal("no env means no federation")
	}
}

// Reference: the Anthropic SDK that pi v1.10.0 (23b38e60d) delegates to,
// src/lib/credentials/identity-token.ts identityTokenFromFile: a file that reads
// empty after trim is a local error ("Identity token file at <path> is empty"),
// and the read failure says "at <path>". A rotated projected token file is
// briefly empty, so sending the empty assertion would turn a clear local
// failure into a token-endpoint 400.
func TestExchangeFederationTokenRejectsAnEmptyIdentityToken(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()

	path := writeIdentityToken(t, " \n\t ")
	_, err := ExchangeFederationToken(context.Background(), FederationConfig{
		IdentityTokenFile: path, FederationRuleID: "fdr-1", OrganizationID: "org-1", BaseURL: server.URL,
	})
	if err == nil {
		t.Fatal("empty identity token accepted")
	}
	if want := "Identity token file at " + path + " is empty"; err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("token endpoint requests = %d, want 0", got)
	}

	_, err = ExchangeFederationToken(context.Background(), FederationConfig{
		IdentityTokenFile: filepath.Join(t.TempDir(), "missing"), FederationRuleID: "fdr-1", OrganizationID: "org-1",
	})
	if err == nil || !strings.Contains(err.Error(), "Failed to read identity token file at ") {
		t.Fatalf("missing file error = %v, want the SDK's wording", err)
	}
}

// Reference: pi v1.10.0 23b38e60d delegates Anthropic bearer minting to the
// pinned Anthropic SDK's TokenCache (lib/credentials/token-cache.ts), which
// proactively refreshes at 120 seconds (returning the cached token immediately
// and refreshing in the background) and mandatorily blocks at 30 seconds. The
// port reused a cached token until only five seconds remained and never
// refreshed in the advisory window.
func TestFederationTokenCacheUsesSDKRefreshWindows(t *testing.T) {
	var exchanges atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := exchanges.Add(1)
		_, _ = w.Write([]byte(`{"access_token":"tok` + strconv.FormatInt(n, 10) + `","expires_in":3600}`))
	}))
	defer server.Close()
	now := time.Unix(1_000_000, 0)
	cache := NewFederationTokenCache(FederationConfig{
		IdentityTokenFile: writeIdentityToken(t, "jwt"), FederationRuleID: "r", OrganizationID: "o",
		BaseURL: server.URL, Now: func() time.Time { return now },
	})
	ctx := context.Background()
	if token, err := cache.Token(ctx); err != nil || token != "tok1" {
		t.Fatalf("initial token = %q, %v", token, err)
	}

	// 100 seconds remain: the cached token is returned immediately while a
	// background exchange starts.
	now = now.Add(3500 * time.Second)
	if token, err := cache.Token(ctx); err != nil || token != "tok1" {
		t.Fatalf("advisory token = %q, %v", token, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		token, err := cache.Token(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if token == "tok2" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("advisory background refresh did not replace %q (exchanges %d)", token, exchanges.Load())
		}
		time.Sleep(time.Millisecond)
	}
	if got := exchanges.Load(); got != 2 {
		t.Fatalf("advisory exchanges = %d, want 2", got)
	}

	// 20 seconds remain: the caller must wait for a mandatory exchange.
	now = time.Unix(1_007_080, 0)
	if token, err := cache.Token(ctx); err != nil || token != "tok3" {
		t.Fatalf("mandatory token = %q, %v", token, err)
	}
	if got := exchanges.Load(); got != 3 {
		t.Fatalf("mandatory exchanges = %d, want 3", got)
	}
}

// Reference: the same SDK TokenCache coalesces concurrent refreshes into one
// provider call (pendingRefresh), so two simultaneous first requests perform a
// single token exchange.
func TestFederationTokenCacheCoalescesConcurrentRefresh(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var exchanges atomic.Int64
	var released atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := exchanges.Add(1)
		if n == 1 {
			close(started)
		}
		if released.CompareAndSwap(false, true) {
			select {
			case <-release:
			case <-time.After(5 * time.Second):
			}
		}
		time.Sleep(100 * time.Millisecond)
		_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
	}))
	defer server.Close()
	cache := NewFederationTokenCache(FederationConfig{
		IdentityTokenFile: writeIdentityToken(t, "jwt"), FederationRuleID: "r", OrganizationID: "o",
		BaseURL: server.URL, Now: func() time.Time { return time.Unix(1_000_000, 0) },
	})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			token, err := cache.Token(context.Background())
			if err == nil && token != "tok" {
				err = errors.New("token = " + token)
			}
			results <- err
		}()
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first exchange did not start")
	}
	close(release)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if got := exchanges.Load(); got != 1 {
		t.Fatalf("exchanges = %d, want 1 coalesced exchange", got)
	}
}

// Reference: the pinned SDK's identity-token.ts calls `content.trim()` (JS
// whitespace includes U+FEFF) and oidc-federation.ts checks `jwt.length` and
// `Math.ceil(jwt.length / 1024)`, which count UTF-16 code units. The port used
// strings.TrimSpace and counted bytes, so a BOM survived and a 6000-character
// CJK token under the 16 KiB JS limit failed as 18 KiB.
func TestExchangeFederationTokenUsesJSWhitespaceAndUTF16Length(t *testing.T) {
	assertions := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		assertions <- body["assertion"]
		_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":3600}`))
	}))
	defer server.Close()
	config := func(path string) FederationConfig {
		return FederationConfig{IdentityTokenFile: path, FederationRuleID: "r", OrganizationID: "o", BaseURL: server.URL}
	}
	if _, err := ExchangeFederationToken(context.Background(), config(writeIdentityToken(t, "\uFEFFjwt\uFEFF"))); err != nil {
		t.Fatal(err)
	}
	if got := <-assertions; got != "jwt" {
		t.Fatalf("trimmed assertion = %q, want %q", got, "jwt")
	}

	cjk := strings.Repeat("\u4e2d", 6000)
	if _, err := ExchangeFederationToken(context.Background(), config(writeIdentityToken(t, cjk))); err != nil {
		t.Fatalf("6000-character CJK assertion rejected: %v", err)
	}
	if got := <-assertions; got != cjk {
		t.Fatalf("CJK assertion altered (length %d)", JSLength(got))
	}

	_, err := ExchangeFederationToken(context.Background(), config(writeIdentityToken(t, strings.Repeat("\u4e2d", 20000))))
	if err == nil || err.Error() != "Identity token is 20 KiB, exceeds the 16 KiB assertion limit" {
		t.Fatalf("oversize CJK error = %v", err)
	}
}

// Reference: pi/node_modules/@anthropic-ai/sdk/src/lib/credentials/types.ts
// redactSensitive parses a JSON body string and runs the value through the
// same function: non-string, non-object values become null, and a parsed
// string is parsed again (or truncated) before being stringified at each level.
func TestRedactSensitiveMatchesSDKForPrimitivesAndLongJSONStrings(t *testing.T) {
	if got := RedactSensitive(`123`); got != `null` {
		t.Fatalf("RedactSensitive(number) = %q, want null", got)
	}
	if got := RedactSensitive(`true`); got != `null` {
		t.Fatalf("RedactSensitive(bool) = %q, want null", got)
	}
	inner := strings.Repeat("x", maxErrorBodyChars+500)
	encodedString, err := MarshalJSON(inner)
	if err != nil {
		t.Fatal(err)
	}
	wantTruncated, err := MarshalJSON(inner[:maxErrorBodyChars] + "... <500 more chars>")
	if err != nil {
		t.Fatal(err)
	}
	if got := RedactSensitive(string(encodedString)); got != string(wantTruncated) {
		t.Fatalf("RedactSensitive(long JSON string) = %q, want %q", got, string(wantTruncated))
	}
	innerObject := `{"error":"x","secret":"y"}`
	encodedString, err = MarshalJSON(innerObject)
	if err != nil {
		t.Fatal(err)
	}
	// JSON.stringify(redactSensitive(inner string)); the map survives with only
	// the safe key, then the outer JSON.stringify quotes that JSON text.
	wantNested := `"{\"error\":\"x\"}"`
	if got := RedactSensitive(string(encodedString)); got != wantNested {
		t.Fatalf("RedactSensitive(JSON string holding an object) = %q, want %q", got, wantNested)
	}
}
