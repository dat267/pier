package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests for auth/oauth/github-copilot.ts.

func TestNormalizeGitHubDomain(t *testing.T) {
	cases := []struct {
		input string
		want  string
		ok    bool
	}{
		{"github.com", "github.com", true},
		{"https://github.com", "github.com", true},
		{"company.ghe.com/", "company.ghe.com", true},
		{"https://company.ghe.com/path", "company.ghe.com", true},
		{"https:///company.ghe.com", "company.ghe.com", true},
		{"https://Company.GHE.com/path", "company.ghe.com", true},
		{"\uFEFFcompany.ghe.com\uFEFF", "company.ghe.com", true},
		{"  ", "", false},
		{"not a domain", "", false},
		// A URL with a scheme but no host (file:, ws:, wss:) leaves Go with an
		// empty hostname, and the reference's new URL("file:///etc").hostname is ""
		// rather than null. Both callers test falsiness (`if trimmed && !domain
		// throw`, `domain || "github.com"`), so an empty host and a parse failure
		// take the same branch; reporting not-valid is the port's equivalent.
		{"file:///etc", "", false},
		// WHATWG's hostname keeps the brackets around an IPv6 literal
		// (new URL("https://[::1]/").hostname is "[::1]"), and getUrls builds
		// "https://" + domain, so dropping them would make an unusable URL.
		{"https://[::1]:80", "[::1]", true},
		{"https://[2001:db8::1]/x", "[2001:db8::1]", true},
		// The reference accepts ANY parseable URL and takes its hostname, so a
		// non-http scheme still names a domain.
		{"ftp://github.com", "github.com", true},
		{"javascript:alert(1)", "", false},
		// `new URL` throws on a port above 65535, so normalizeDomain returns null
		// and the caller reports an invalid enterprise URL. Go's url.Parse keeps
		// the port, pier dropped it with Hostname() and accepted the domain
		// (D706).
		{"https://github.com:99999/", "", false},
		{"github.com:99999", "", false},
		// D820: WHATWG's parser treats "\" as "/" for a special scheme, so
		// new URL("https://github.com\\").hostname is "github.com" and
		// "https://github.com\\@evil.com" is the host github.com with a path.
		// Go's url.Parse refuses the character outright and pier reported the
		// domain as invalid, which turned a pasted shell-escaped or
		// Windows-separator URL into "Invalid GitHub Enterprise URL/domain".
		{"https://github.com\\", "github.com", true},
		// "https:\\github.com" has no "://", so the reference prefixes it and
		// parses https://https:\github.com, whose hostname is "https". Parity
		// means reproducing that rather than inventing a rejection.
		{"https:\\github.com", "https", true},
		{"https://\\github.com", "github.com", true},
		{"https://evil.com\\@github.com", "evil.com", true},
		{"https://github.com\\@evil.com", "github.com", true},
		{"\u00e9.example", "xn--9ca.example", true},
		{"https://\u00c9.example/path", "xn--9ca.example", true},
		{"https://\uff25\uff38\uff21\uff2d\uff30\uff2c\uff25.com", "example.com", true},
		{"https://\u00e9\u3002example", "xn--9ca.example", true},
	}
	for _, testCase := range cases {
		got, ok := NormalizeGitHubDomain(testCase.input)
		if got != testCase.want || ok != testCase.ok {
			t.Errorf("NormalizeGitHubDomain(%q) = %q/%v, want %q/%v", testCase.input, got, ok, testCase.want, testCase.ok)
		}
	}
}

func TestGitHubCopilotURLsAndBaseURL(t *testing.T) {
	urls := GitHubCopilotURLsFor("company.ghe.com")
	if urls.DeviceCodeURL != "https://company.ghe.com/login/device/code" ||
		urls.AccessTokenURL != "https://company.ghe.com/login/oauth/access_token" ||
		urls.CopilotTokenURL != "https://api.company.ghe.com/copilot_internal/v2/token" {
		t.Fatalf("urls = %+v", urls)
	}

	// The proxy endpoint comes from the token's proxy-ep claim.
	token := "tid=abc;exp=123;proxy-ep=proxy.individual.githubcopilot.com;other=1"
	if base, ok := GetBaseURLFromCopilotToken(token); !ok || base != "https://api.individual.githubcopilot.com" {
		t.Fatalf("base = %q ok = %v", base, ok)
	}
	if _, ok := GetBaseURLFromCopilotToken("tid=abc"); ok {
		t.Fatal("no proxy-ep must not resolve")
	}
	// The reference matches /proxy-ep=([^;]+)/, which skips an empty value and
	// keeps looking: "proxy-ep=;proxy-ep=host;" resolves to host, and a token
	// with only empty values resolves to nothing (D626).
	for _, tc := range []struct{ token, want string }{
		{"proxy-ep=;proxy-ep=real.example.com;x", "https://real.example.com"},
		{"proxy-ep=;", ""},
		{"proxy-ep=", ""},
		{"proxy-ep=;proxy-ep=;proxy.corp;", ""},
		{"xproxy-ep=a;", "https://a"},
		{"proxy-ep=proxy.;", "https://api."},
		{"proxy-ep=a;;", "https://a"},
	} {
		got, ok := GetBaseURLFromCopilotToken(tc.token)
		if tc.want == "" {
			if ok {
				t.Fatalf("%q resolved to %q, want no endpoint", tc.token, got)
			}
			continue
		}
		if !ok || got != tc.want {
			t.Fatalf("%q = %q ok = %v, want %q", tc.token, got, ok, tc.want)
		}
	}
	if got := GetGitHubCopilotBaseURL(token, ""); got != "https://api.individual.githubcopilot.com" {
		t.Fatalf("base = %s", got)
	}
	// Enterprise fallback and the default endpoint.
	if got := GetGitHubCopilotBaseURL("tid=abc", "company.ghe.com"); got != "https://copilot-api.company.ghe.com" {
		t.Fatalf("base = %s", got)
	}
	if got := GetGitHubCopilotBaseURL("", ""); got != "https://api.individual.githubcopilot.com" {
		t.Fatalf("base = %s", got)
	}
}

func TestParseGitHubCopilotModelCatalog(t *testing.T) {
	raw := map[string]any{"data": []any{
		map[string]any{"id": "gpt-5", "model_picker_enabled": true},
		map[string]any{"id": "claude-opus", "model_picker_enabled": true, "policy": map[string]any{"state": "disabled"}},
		map[string]any{"id": "no-tools", "model_picker_enabled": true,
			"capabilities": map[string]any{"supports": map[string]any{"tool_calls": false}}},
		map[string]any{"id": "unconfigured", "model_picker_enabled": true, "policy": map[string]any{"state": "unconfigured"}},
		map[string]any{"id": "unknown-unconfigured", "model_picker_enabled": true, "policy": map[string]any{"state": "unconfigured"}},
	}}
	catalog, err := ParseGitHubCopilotModelCatalog(raw, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.AvailableModelIDs) != 3 || catalog.AvailableModelIDs[0] != "gpt-5" ||
		catalog.AvailableModelIDs[1] != "unconfigured" || catalog.AvailableModelIDs[2] != "unknown-unconfigured" {
		t.Fatalf("available = %#v", catalog.AvailableModelIDs)
	}
	// Only catalog-known ids are eligible for policy enabling, so none of the
	// fixture ids (which are not real catalog models) qualify.
	if len(catalog.PolicyModelIDs) != 0 {
		t.Fatalf("policy = %#v", catalog.PolicyModelIDs)
	}

	// Decision models are never picker-enabled, so the reference collects them
	// separately from capabilities.type (D626).
	classifierRaw := map[string]any{"data": []any{
		map[string]any{"id": "chat", "model_picker_enabled": true},
		map[string]any{"id": "decision-ok", "policy": map[string]any{"state": "enabled"},
			"capabilities": map[string]any{"type": "decisions"}},
		map[string]any{"id": "decision-disabled", "policy": map[string]any{"state": "disabled"},
			"capabilities": map[string]any{"type": "decisions"}},
		// Unconfigured still counts: the reference excludes only "disabled".
		map[string]any{"id": "decision-unconfigured", "policy": map[string]any{"state": "unconfigured"},
			"capabilities": map[string]any{"type": "decisions"}},
	}}
	catalog, err = ParseGitHubCopilotModelCatalog(classifierRaw, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"decision-ok", "decision-unconfigured"}; !slices.Equal(catalog.ClassifierModelIDs, want) {
		t.Fatalf("classifiers = %#v, want %v", catalog.ClassifierModelIDs, want)
	}

	// The Individual-account fallback applies only when allowed and when the
	// picker list is empty. The policy list only considers real catalog ids.
	realID := ""
	if models := GetBuiltinModels("github-copilot"); len(models) > 0 {
		realID = models[0].ID
	}
	fallbackRaw := map[string]any{"data": []any{
		map[string]any{"id": "policy-enabled", "policy": map[string]any{"state": "enabled"}},
		map[string]any{"id": realID, "policy": map[string]any{"state": "unconfigured"}},
	}}
	catalog, err = ParseGitHubCopilotModelCatalog(fallbackRaw, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.AvailableModelIDs) != 1 || catalog.AvailableModelIDs[0] != "policy-enabled" {
		t.Fatalf("available = %#v", catalog.AvailableModelIDs)
	}
	if len(catalog.PolicyModelIDs) != 1 || catalog.PolicyModelIDs[0] != realID {
		t.Fatalf("policy = %#v, want %q", catalog.PolicyModelIDs, realID)
	}
	catalog, err = ParseGitHubCopilotModelCatalog(fallbackRaw, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.AvailableModelIDs) != 0 || len(catalog.PolicyModelIDs) != 0 {
		t.Fatalf("catalog = %+v", catalog)
	}

	// A malformed response is rejected.
	if _, err := ParseGitHubCopilotModelCatalog(map[string]any{}, false); err == nil ||
		err.Error() != "Invalid Copilot models response" {
		t.Fatalf("err = %v", err)
	}
}

func TestGitHubCopilotDeviceFlow(t *testing.T) {
	fastDeviceCodeFlows(t)
	polls := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/login/device/code":
			body := readForm(t, request)
			if body.Get("client_id") != GitHubCopilotClientID || body.Get("scope") != "read:user" {
				t.Errorf("body = %v", body)
			}
			_, _ = writer.Write([]byte(`{"device_code":"dev","user_code":"CODE-1","verification_uri":"https://github.com/login/device","interval":1,"expires_in":900}`))
		case "/login/oauth/access_token":
			polls++
			if polls == 1 {
				_, _ = writer.Write([]byte(`{"error":"authorization_pending"}`))
				return
			}
			_, _ = writer.Write([]byte(`{"access_token":"gho_token"}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	withGitHubDomain(t, server.URL, func(domain string) {
		device, err := StartGitHubDeviceFlow(context.Background(), domain)
		if err != nil {
			t.Fatal(err)
		}
		if device.DeviceCode != "dev" || device.UserCode != "CODE-1" || device.ExpiresIn != 900 ||
			device.IntervalSeconds == nil || *device.IntervalSeconds != 1 {
			t.Fatalf("device = %+v", device)
		}
		if device.VerificationURI != "https://github.com/login/device" {
			t.Fatalf("verification = %s", device.VerificationURI)
		}
		token, err := PollForGitHubAccessToken(context.Background(), domain, device)
		if err != nil || token != "gho_token" {
			t.Fatalf("token = %q err = %v", token, err)
		}
	})

	// The reference's field test is typeof, not a non-empty check, so an empty
	// device_code or user_code is accepted and only fails later at the token
	// endpoint (D626). An empty verification_uri still fails the trusted-URL
	// check, as URL.canParse("") is false upstream too.
	emptyServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"device_code":"","user_code":"","verification_uri":"https://github.com/login/device","expires_in":900}`))
	}))
	defer emptyServer.Close()
	withGitHubDomain(t, emptyServer.URL, func(domain string) {
		device, err := StartGitHubDeviceFlow(context.Background(), domain)
		if err != nil {
			t.Fatalf("an empty device_code must pass the typeof field check: %v", err)
		}
		if device.DeviceCode != "" || device.UserCode != "" {
			t.Fatalf("device = %+v", device)
		}
	})

	// An untrusted verification URI is rejected.
	badServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"device_code":"d","user_code":"u","verification_uri":"javascript:alert(1)","expires_in":1}`))
	}))
	defer badServer.Close()
	withGitHubDomain(t, badServer.URL, func(domain string) {
		if _, err := StartGitHubDeviceFlow(context.Background(), domain); err == nil ||
			err.Error() != "Untrusted verification_uri in device code response" {
			t.Fatalf("err = %v", err)
		}
	})

	// An error response from the token endpoint reports the upstream message.
	failServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		if request.URL.Path == "/login/device/code" {
			_, _ = writer.Write([]byte(`{"device_code":"d","user_code":"u","verification_uri":"https://github.com/login/device","expires_in":60,"interval":1}`))
			return
		}
		_, _ = writer.Write([]byte(`{"error":"access_denied","error_description":"user said no"}`))
	}))
	defer failServer.Close()
	withGitHubDomain(t, failServer.URL, func(domain string) {
		device, err := StartGitHubDeviceFlow(context.Background(), domain)
		if err != nil {
			t.Fatal(err)
		}
		_, err = PollForGitHubAccessToken(context.Background(), domain, device)
		if err == nil || err.Error() != "Device flow failed: access_denied: user said no" {
			t.Fatalf("err = %v", err)
		}
	})
}

// Reference: pi v1.11.0 968e93846 auth/oauth/github-copilot.ts fetchJson:
// pollForGitHubAccessToken uses fetchJson, which throws
// `${status} ${statusText}: ${text}` for every non-ok response before parsing
// JSON. A 404 pending-looking body must fail at once, not keep polling.
func TestGitHubCopilotPollRejectsNonOKStatusBeforeParsing(t *testing.T) {
	fastDeviceCodeFlows(t)
	statusServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		if request.URL.Path == "/login/device/code" {
			_, _ = writer.Write([]byte(`{"device_code":"d","user_code":"u","verification_uri":"https://github.com/login/device","expires_in":60,"interval":1}`))
			return
		}
		writer.WriteHeader(http.StatusNotFound)
		_, _ = writer.Write([]byte(`{"error":"authorization_pending"}`))
	}))
	defer statusServer.Close()
	withGitHubDomain(t, statusServer.URL, func(domain string) {
		device, err := StartGitHubDeviceFlow(context.Background(), domain)
		if err != nil {
			t.Fatal(err)
		}
		_, err = PollForGitHubAccessToken(context.Background(), domain, device)
		if err == nil || err.Error() != `404 Not Found: {"error":"authorization_pending"}` {
			t.Fatalf("err = %v", err)
		}
	})
}

// D867 class: fetchJson lets response.json() reject malformed JSON, so the
// decoder message surfaces instead of the wrong-shape message. The same
// applies to the device, poll, refresh and model endpoints.
func TestGitHubCopilotMalformedJSONSurfacesDecoderError(t *testing.T) {
	fastDeviceCodeFlows(t)
	_, _, wantErr := decodeCopilotJSONObject([]byte(`not json`))
	if wantErr == nil {
		t.Fatal("fixture must be malformed JSON")
	}
	badServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`not json`))
	}))
	defer badServer.Close()
	withGitHubDomain(t, badServer.URL, func(domain string) {
		if _, err := StartGitHubDeviceFlow(context.Background(), domain); err == nil || err.Error() != wantErr.Error() {
			t.Errorf("device flow err = %v, want %v", err, wantErr)
		}
		if _, err := RefreshGitHubCopilotAccessToken(context.Background(), "gho_token", domain); err == nil || err.Error() != wantErr.Error() {
			t.Errorf("refresh err = %v, want %v", err, wantErr)
		}
		if _, err := FetchGitHubCopilotModels(context.Background(), "copilot_token", domain, CopilotRetryPolicy{}); err == nil || err.Error() != wantErr.Error() {
			t.Errorf("models err = %v, want %v", err, wantErr)
		}
	})
	pollServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		if request.URL.Path == "/login/device/code" {
			_, _ = writer.Write([]byte(`{"device_code":"d","user_code":"u","verification_uri":"https://github.com/login/device","expires_in":60,"interval":1}`))
			return
		}
		_, _ = writer.Write([]byte(`not json`))
	}))
	defer pollServer.Close()
	withGitHubDomain(t, pollServer.URL, func(domain string) {
		device, err := StartGitHubDeviceFlow(context.Background(), domain)
		if err != nil {
			t.Fatal(err)
		}
		_, err = PollForGitHubAccessToken(context.Background(), domain, device)
		if err == nil || err.Error() != wantErr.Error() {
			t.Errorf("poll err = %v, want %v", err, wantErr)
		}
	})
}

func TestRefreshGitHubCopilotAccessToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer gho_token" {
			t.Errorf("authorization = %q", request.Header.Get("Authorization"))
		}
		if request.Header.Get("Copilot-Integration-Id") != "vscode-chat" {
			t.Errorf("copilot headers missing: %v", request.Header)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"token":"tid=1;proxy-ep=proxy.individual.githubcopilot.com;","expires_at":1000000}`))
	}))
	defer server.Close()

	withGitHubDomain(t, server.URL, func(domain string) {
		credential, err := RefreshGitHubCopilotAccessToken(context.Background(), "gho_token", domain)
		if err != nil {
			t.Fatal(err)
		}
		if credential.Access != "tid=1;proxy-ep=proxy.individual.githubcopilot.com;" || credential.Refresh != "gho_token" {
			t.Fatalf("credential = %+v", credential)
		}
		// The expiry keeps a five-minute margin.
		expected := int64(1000000)*1000 - 5*60*1000
		if credential.Expires != expected {
			t.Fatalf("expires = %d, want %d", credential.Expires, expected)
		}
		// The enterprise domain is stored for later refreshes.
		var stored string
		_ = json.Unmarshal(credential.Extra[CopilotEnterpriseURLKey], &stored)
		if stored != domain {
			t.Fatalf("enterprise = %q", stored)
		}
	})

	// A malformed token response is rejected.
	badServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"token":"x"}`))
	}))
	defer badServer.Close()
	withGitHubDomain(t, badServer.URL, func(domain string) {
		if _, err := RefreshGitHubCopilotAccessToken(context.Background(), "t", domain); err == nil ||
			err.Error() != "Invalid Copilot token response fields" {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestEnableGitHubCopilotModels(t *testing.T) {
	fastDeviceCodeFlows(t)
	delays := fastOAuthRetries(t)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost {
			t.Errorf("method = %s", request.Method)
		}
		if request.Header.Get("openai-intent") != "chat-policy" {
			t.Errorf("intent = %q", request.Header.Get("openai-intent"))
		}
		raw, _ := io.ReadAll(request.Body)
		if string(raw) != `{"state":"enabled"}` {
			t.Errorf("body = %s", raw)
		}
		switch {
		case strings.Contains(request.URL.Path, "/models/gpt-5/policy"):
			writer.WriteHeader(http.StatusOK)
		case strings.Contains(request.URL.Path, "/models/boom/policy"):
			writer.WriteHeader(http.StatusTooManyRequests)
			_, _ = writer.Write([]byte("rate limited"))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	withGitHubDomain(t, server.URL, func(domain string) {
		token := "tid=1;proxy-ep=proxy.individual.githubcopilot.com;"
		ok, err := EnableGitHubCopilotModel(context.Background(), token, "gpt-5", domain)
		if err != nil || !ok {
			t.Fatalf("ok = %v err = %v", ok, err)
		}
		// A model that 404s is simply not enabled.
		ok, err = EnableGitHubCopilotModel(context.Background(), token, "ghost", domain)
		if err != nil || ok {
			t.Fatalf("ok = %v err = %v", ok, err)
		}
		// A rate-limit failure stops the batch; the ids enabled so far are
		// returned without an error (upstream swallows non-abort failures).
		enabled, err := EnableGitHubCopilotModels(context.Background(), token, []string{"gpt-5", "boom", "gpt-5"}, domain)
		if err != nil || len(enabled) != 1 || enabled[0] != "gpt-5" {
			t.Fatalf("enabled = %#v err = %v", enabled, err)
		}
		// The rate-limit retry backed off 500ms then 1000ms before giving up on
		// "boom" (500ms*(1<<0), 500ms*(1<<1)).
		if want := []time.Duration{500 * time.Millisecond, time.Second}; !reflect.DeepEqual(*delays, want) {
			t.Fatalf("backoff schedule = %v, want %v", *delays, want)
		}
	})
}

func TestGitHubCopilotOAuthDefinition(t *testing.T) {
	auth := GitHubCopilotOAuth()
	if auth.Name != "GitHub Copilot" || !auth.IsSubscription {
		t.Fatalf("auth = %+v", auth)
	}
	credential := &OAuthCredential{
		Access: "tid=1;proxy-ep=proxy.business.githubcopilot.com;",
		Extra: map[string]json.RawMessage{
			CopilotEnterpriseURLKey:  jsonRawString("company.ghe.com"),
			CopilotAvailableModelKey: jsonRawStringSlice([]string{"gpt-5"}),
		}}
	modelAuth, err := auth.ToAuth(credential)
	if err != nil {
		t.Fatal(err)
	}
	// ToAuth derives the credential-specific proxy endpoint from the token.
	if modelAuth.APIKey != credential.Access || modelAuth.BaseURL != "https://api.business.githubcopilot.com" {
		t.Fatalf("model auth = %+v", modelAuth)
	}
	if domain := copilotEnterpriseDomain(credential); domain != "company.ghe.com" {
		t.Fatalf("domain = %s", domain)
	}
	// A credential without extras falls back to the public endpoint.
	modelAuth, err = auth.ToAuth(&OAuthCredential{Access: "tid=1"})
	if err != nil || modelAuth.BaseURL != "https://api.individual.githubcopilot.com" {
		t.Fatalf("model auth = %+v err = %v", modelAuth, err)
	}
	if _, err := auth.ToAuth(nil); err == nil {
		t.Fatal("nil credentials must be rejected")
	}
}

// withGitHubDomain points the flow's endpoints at a test server by using the
// server's host and rewiring the URL builder.
func withGitHubDomain(t *testing.T, serverURL string, run func(domain string)) {
	t.Helper()
	parsed, err := url.Parse(serverURL)
	if err != nil {
		t.Fatal(err)
	}
	// Point the three endpoints at the test server while keeping the relative
	// paths the flow expects.
	originalURLs, originalBase := githubCopilotURLsBuilder, githubCopilotBaseURLBuilder
	githubCopilotURLsBuilder = func(domain string) GitHubCopilotURLs {
		return GitHubCopilotURLs{
			DeviceCodeURL:   serverURL + "/login/device/code",
			AccessTokenURL:  serverURL + "/login/oauth/access_token",
			CopilotTokenURL: serverURL + "/copilot_internal/v2/token",
		}
	}
	githubCopilotBaseURLBuilder = func(token, enterpriseDomain string) string { return serverURL }
	defer func() {
		githubCopilotURLsBuilder = originalURLs
		githubCopilotBaseURLBuilder = originalBase
	}()
	run(parsed.Hostname())
}

// Pinned v1.5.0 github-copilot.ts uses trustedHttpUrl (new URL), which rejects
// a hostless http(s) URI; url.Parse alone would accept "https:".
func TestGitHubCopilotRejectsHostlessVerificationURI(t *testing.T) {
	for _, verificationURI := range []string{"https:", "http:", "https://", "http://"} {
		t.Run(verificationURI, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				_, _ = writer.Write([]byte(`{"device_code":"d","user_code":"u","verification_uri":"` + verificationURI + `","expires_in":1}`))
			}))
			defer server.Close()
			withGitHubDomain(t, server.URL, func(domain string) {
				if _, err := StartGitHubDeviceFlow(context.Background(), domain); err == nil ||
					err.Error() != "Untrusted verification_uri in device code response" {
					t.Fatalf("%q: err = %v", verificationURI, err)
				}
			})
		})
	}
}

// pi v1.10.0 23b38e60d auth/oauth/github-copilot.ts fetchJson/response.json
// uses JSON.parse, which turns an out-of-range number into Infinity. An unread
// field must not discard the device, token, refresh, or models response (D840).
func TestGitHubCopilotResponsesTolerateOutOfRangeNumbers(t *testing.T) {
	fastDeviceCodeFlows(t)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/login/device/code":
			_, _ = writer.Write([]byte(`{"device_code":"d","user_code":"u","verification_uri":"https://github.com/login/device","expires_in":60,"interval":1,"future":1e400}`))
		case "/login/oauth/access_token":
			_, _ = writer.Write([]byte(`{"access_token":"gho_token","future":1e400}`))
		case "/copilot_internal/v2/token":
			_, _ = writer.Write([]byte(`{"token":"tid=1;proxy-ep=proxy.individual.githubcopilot.com;","expires_at":1000000,"future":1e400}`))
		case "/models":
			_, _ = writer.Write([]byte(`{"data":[],"future":1e400}`))
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	withGitHubDomain(t, server.URL, func(domain string) {
		device, err := StartGitHubDeviceFlow(context.Background(), domain)
		if err != nil {
			t.Fatalf("device response with an out-of-range unread field: %v", err)
		}
		token, err := PollForGitHubAccessToken(context.Background(), domain, device)
		if err != nil || token != "gho_token" {
			t.Fatalf("token = %q err = %v, want gho_token", token, err)
		}
		credential, err := RefreshGitHubCopilotAccessToken(context.Background(), "gho_token", domain)
		if err != nil || credential.Access != "tid=1;proxy-ep=proxy.individual.githubcopilot.com;" {
			t.Fatalf("credential = %+v err = %v", credential, err)
		}
		catalog, err := FetchGitHubCopilotModels(context.Background(), credential.Access, domain, CopilotRetryPolicy{})
		if err != nil || catalog == nil || len(catalog.AvailableModelIDs) != 0 {
			t.Fatalf("catalog = %+v err = %v", catalog, err)
		}
	})
}

// Reference: pi v1.10.0 23b38e60d github-copilot.ts loginGitHubCopilot
// catches a model-enable failure and rethrows it when the interaction signal
// aborted, instead of returning credentials after cancellation.
func TestLoginGitHubCopilotRethrowsWhenCancelledDuringModelEnable(t *testing.T) {
	fastDeviceCodeFlows(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	models := GetBuiltinModels("github-copilot")
	if len(models) == 0 {
		t.Fatal("no builtin GitHub Copilot models")
	}
	modelID := models[0].ID
	policyStarted := make(chan struct{})
	release := make(chan struct{})
	var startedOnce, releaseOnce sync.Once
	releasePolicy := func() { releaseOnce.Do(func() { close(release) }) }
	defer releasePolicy()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/login/device/code":
			_, _ = writer.Write([]byte(`{"device_code":"dev","user_code":"CODE","verification_uri":"https://github.com/login/device","interval":0,"expires_in":900}`))
		case "/login/oauth/access_token":
			_, _ = writer.Write([]byte(`{"access_token":"gho_token"}`))
		case "/copilot_internal/v2/token":
			_, _ = writer.Write([]byte(`{"token":"tid=1;proxy-ep=proxy.individual.githubcopilot.com;","expires_at":1000000}`))
		case "/models":
			_, _ = writer.Write([]byte(fmt.Sprintf(`{"data":[{"id":%q,"model_picker_enabled":true,"policy":{"state":"unconfigured"}}]}`, modelID)))
		default:
			if strings.HasSuffix(request.URL.Path, "/policy") {
				startedOnce.Do(func() { close(policyStarted) })
				<-release
				return
			}
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	done := make(chan error, 1)
	withGitHubDomain(t, server.URL, func(domain string) {
		go func() {
			_, err := LoginGitHubCopilot(&AuthInteraction{
				Ctx:    ctx,
				Prompt: func(AuthPrompt) (string, error) { return "", nil },
			})
			done <- err
		}()
		select {
		case <-policyStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("the model policy endpoint was never called")
		}
		cancel()
		releasePolicy()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("login returned success after cancellation during model enable")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("login did not return after cancellation")
		}
	})
}
