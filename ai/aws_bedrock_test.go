package ai

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// Tests for the AWS plumbing behind the Bedrock adapter (SigV4, credentials,
// region/endpoint resolution, and the event-stream decoder).

func TestSigV4SigningKeyAndCanonicalRequest(t *testing.T) {
	// The AWS documentation's canonical "get-vanilla" vector.
	request, err := http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)
	if err != nil {
		t.Fatal(err)
	}
	credentials := AWSCredentials{
		AccessKeyID:     "AKIDEXAMPLE",
		SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
	}
	now := time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)
	result, err := SignAWSRequest(request, nil, credentials, "service", "us-east-1", now)
	if err != nil {
		t.Fatal(err)
	}
	const wantSignature = "5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if result.Signature != wantSignature {
		t.Fatalf("signature = %s, want %s\ncanonical:\n%s\nstringToSign:\n%s",
			result.Signature, wantSignature, result.Canonical, result.StringToSign)
	}
	if result.SignedHeaders != "host;x-amz-date" {
		t.Fatalf("signed headers = %s", result.SignedHeaders)
	}
	wantAuthorization := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, " +
		"SignedHeaders=host;x-amz-date, Signature=" + wantSignature
	if result.Authorization != wantAuthorization {
		t.Fatalf("authorization = %s", result.Authorization)
	}
	if request.Header.Get("x-amz-date") != "20150830T123600Z" {
		t.Fatalf("x-amz-date = %s", request.Header.Get("x-amz-date"))
	}
}

func TestSigV4IncludesBodyHashSessionTokenAndContentType(t *testing.T) {
	body := []byte(`{"modelId":"m"}`)
	request, err := http.NewRequest(http.MethodPost, "https://bedrock-runtime.us-west-2.amazonaws.com/model/m/converse-stream", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	credentials := AWSCredentials{AccessKeyID: "AKID", SecretAccessKey: "SECRET", SessionToken: "TOKEN"}
	now := time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC)
	result, err := SignAWSRequest(request, body, credentials, "bedrock", "us-west-2", now)
	if err != nil {
		t.Fatal(err)
	}
	// content-type, host, x-amz-date and the session token are all signed.
	for _, header := range []string{"content-type", "host", "x-amz-date", "x-amz-security-token"} {
		if !strings.Contains(result.SignedHeaders, header) {
			t.Fatalf("signed headers %q missing %q", result.SignedHeaders, header)
		}
	}
	if !strings.Contains(result.Canonical, sha256Hex(body)) {
		t.Fatalf("canonical request does not carry the body hash:\n%s", result.Canonical)
	}
	if request.Header.Get("x-amz-security-token") != "TOKEN" {
		t.Fatalf("session token header = %q", request.Header.Get("x-amz-security-token"))
	}
	if !strings.Contains(result.StringToSign, "20240501/us-west-2/bedrock/aws4_request") {
		t.Fatalf("string to sign = %s", result.StringToSign)
	}
	// Signing without credentials is an error.
	if _, err := SignAWSRequest(request, body, AWSCredentials{}, "bedrock", "us-west-2", now); err == nil {
		t.Fatal("missing credentials must be rejected")
	}
}

// The AWS SDK (which upstream uses for Bedrock) canonicalizes a header value as
// `value.trim().replace(/\s+/g, " ")` (@smithy/signature-v4) before signing, so
// a signed header with repeated whitespace must collapse the same way.
func TestSigV4CollapsesHeaderWhitespace(t *testing.T) {
	request, err := http.NewRequest(http.MethodPost, "https://example.amazonaws.com/", bytes.NewReader([]byte("x")))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json;  charset=utf-8")
	credentials := AWSCredentials{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "secret"}
	result, err := SignAWSRequest(request, []byte("x"), credentials, "service", "us-east-1",
		time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Canonical, "content-type:application/json; charset=utf-8\n") {
		t.Fatalf("canonical request kept repeated whitespace:\n%s", result.Canonical)
	}
}

func TestCanonicalizeAWSQuery(t *testing.T) {
	request, err := http.NewRequest(http.MethodGet, "https://example.com/path?b=2&a=1&a=0&c=x%20y", nil)
	if err != nil {
		t.Fatal(err)
	}
	got := canonicalizeAWSQuery(request.URL)
	if got != "a=0&a=1&b=2&c=x%20y" {
		t.Fatalf("canonical query = %q", got)
	}

	// The remaining cases were checked against @smithy/signature-v4's
	// getCanonicalQuery, the SDK upstream signs Bedrock requests with.
	cases := []struct{ raw, want string }{
		{"", ""},
		{"a", "a="},
		{"a=", "a="},
		{"a=%7E", "a=~"},
		{"a=~", "a=~"},
		{"a=*", "a=%2A"},
		// AWS SigV4 URI-encodes each raw name and value, so a literal '+' is a plus
		// and encodes to %2B. The HTML-form reading ('+' as a space) would give
		// %20 and change the signature; TestCanonicalizeAWSQueryTreatsPlusAsALiteral
		// pins that distinction directly.
		{"a=a+b", "a=a%2Bb"},
		{"a=%2B", "a=%2B"},
		{"k=%E6%97%A5", "k=%E6%97%A5"},
		{"A=1&a=2", "A=1&a=2"},
		{"x=1&x=", "x=&x=1"},
		{"path=a/b", "path=a%2Fb"},
		{"é=1", "%C3%A9=1"},
	}
	for _, test := range cases {
		parsed, err := http.NewRequest(http.MethodGet, "https://example.com/path?"+test.raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := canonicalizeAWSQuery(parsed.URL); got != test.want {
			t.Errorf("canonical query of %q = %q, want %q", test.raw, got, test.want)
		}
	}
}

func TestGetStandardBedrockEndpointRegion(t *testing.T) {
	cases := map[string]string{
		"https://bedrock-runtime.us-west-2.amazonaws.com":          "us-west-2",
		"https://bedrock-runtime-fips.us-gov-west-1.amazonaws.com": "us-gov-west-1",
		"https://bedrock-runtime.cn-north-1.amazonaws.com.cn":      "cn-north-1",
		"https://bedrock-runtime.us-east-1.amazonaws.com/model":    "us-east-1",
		"https://bedrock-runtime.us-east-1.amazonaws.com/path?x=1": "us-east-1",
		"https://custom.example.com":                               "",
		"https://bedrock.invalid.example.com":                      "",
		"":                                                         "",
	}
	for input, want := range cases {
		if got := GetStandardBedrockEndpointRegion(input); got != want {
			t.Errorf("GetStandardBedrockEndpointRegion(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestShouldUseExplicitBedrockEndpoint(t *testing.T) {
	// A custom endpoint is always explicit.
	if !ShouldUseExplicitBedrockEndpoint("https://custom.example.com", "", false) {
		t.Fatal("custom endpoints must be used explicitly")
	}
	// A standard endpoint is only pinned with no configured region/profile.
	if !ShouldUseExplicitBedrockEndpoint("https://bedrock-runtime.us-west-2.amazonaws.com", "", false) {
		t.Fatal("standard endpoints are explicit without a region")
	}
	if ShouldUseExplicitBedrockEndpoint("https://bedrock-runtime.us-west-2.amazonaws.com", "us-east-1", false) {
		t.Fatal("a configured region must win over the catalog endpoint")
	}
	if ShouldUseExplicitBedrockEndpoint("https://bedrock-runtime.us-west-2.amazonaws.com", "", true) {
		t.Fatal("an ambient AWS_PROFILE must win over the catalog endpoint")
	}
	// The standard endpoint test is anchored: a proxy host that only contains
	// ".amazonaws.com" is a custom endpoint, so a configured region must not
	// replace it with the AWS one (bedrock-converse-stream.ts
	// getStandardBedrockEndpointRegion's `$`-anchored regex).
	for _, proxy := range []string{
		"https://bedrock-runtime.us-east-1.amazonaws.com.proxy.example",
		"https://bedrock-runtime.us-east-1.amazonaws.com.proxy.example/v1",
	} {
		if region := GetStandardBedrockEndpointRegion(proxy); region != "" {
			t.Errorf("%s resolved region %q", proxy, region)
		}
		if !ShouldUseExplicitBedrockEndpoint(proxy, "us-east-1", false) {
			t.Errorf("%s was treated as the standard endpoint", proxy)
		}
	}
}

func TestResolveBedrockRegion(t *testing.T) {
	model := &Model{ID: "anthropic.claude-sonnet-4-5-v1:0"}
	// The ARN-embedded region wins.
	arnModel := &Model{ID: "arn:aws:bedrock:eu-central-1:123:inference-profile/x"}
	if region := ResolveBedrockRegion(arnModel, nil, "us-east-1", "", true, false); region != "eu-central-1" {
		t.Fatalf("region = %s", region)
	}
	if region := ResolveBedrockRegion(model, nil, "eu-west-1", "", true, false); region != "eu-west-1" {
		t.Fatalf("region = %s", region)
	}
	if region := ResolveBedrockRegion(model, nil, "", "us-west-2", true, false); region != "us-west-2" {
		t.Fatalf("region = %s", region)
	}
	if region := ResolveBedrockRegion(model, nil, "", "us-west-2", false, false); region != "us-east-1" {
		t.Fatalf("region = %s", region)
	}
	// With an ambient profile and no explicit region the SDK chain decides.
	if region := ResolveBedrockRegion(model, nil, "", "", true, true); region != "" {
		t.Fatalf("region = %s", region)
	}
	// The reference's order is ARN > explicit region > endpoint region (when the
	// endpoint is explicit) > the SDK chain, which reads the profile. The
	// client config's region is set before the profile is consulted
	// (bedrock-converse-stream.ts: `endpointRegion && useExplicitEndpoint`).
	configPath := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(configPath, []byte("[profile work]\nregion = eu-west-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profileOptions := &BedrockOptions{Profile: "work", Env: ProviderEnv{"AWS_CONFIG_FILE": configPath}}
	if region := ResolveBedrockRegion(model, profileOptions, "", "us-west-2", true, false); region != "us-west-2" {
		t.Fatalf("region with a profile and an explicit endpoint = %s; want the endpoint region", region)
	}
	// Without an ambient AWS_PROFILE the reference pins us-east-1 even when
	// options.profile names a profile with a region.
	if region := ResolveBedrockRegion(model, profileOptions, "", "", false, false); region != "us-east-1" {
		t.Fatalf("region with an explicit profile but no ambient AWS_PROFILE = %s; want us-east-1", region)
	}
	if region := ResolveBedrockRegion(model, profileOptions, "", "", false, true); region != "eu-west-1" {
		t.Fatalf("region with an ambient AWS_PROFILE = %s; want the profile region", region)
	}
	// GovCloud targets.
	options := &BedrockOptions{Region: "us-gov-west-1"}
	if !IsGovCloudBedrockTarget(model, options) {
		t.Fatal("us-gov regions must be detected")
	}
	if !IsGovCloudBedrockTarget(&Model{ID: "us-gov.anthropic.claude"}, nil) {
		t.Fatal("us-gov model prefixes must be detected")
	}
	if !IsGovCloudBedrockTarget(&Model{ID: "arn:aws-us-gov:bedrock:us-gov-west-1:1:x"}, nil) {
		t.Fatal("gov ARNs must be detected")
	}
	if IsGovCloudBedrockTarget(&Model{ID: "anthropic.claude"}, nil) {
		t.Fatal("ordinary models are not GovCloud")
	}
}

func TestBedrockCredentialsResolution(t *testing.T) {
	env := ProviderEnv{
		"AWS_ACCESS_KEY_ID":     "AKID",
		"AWS_SECRET_ACCESS_KEY": "SECRET",
		"AWS_SESSION_TOKEN":     "TOKEN",
	}
	credentials, ok := GetConfiguredBedrockCredentials(env)
	if !ok || credentials.AccessKeyID != "AKID" || credentials.SessionToken != "TOKEN" {
		t.Fatalf("credentials = %+v ok = %v", credentials, ok)
	}
	// Both halves are required.
	if _, ok := GetConfiguredBedrockCredentials(ProviderEnv{"AWS_ACCESS_KEY_ID": "AKID"}); ok {
		t.Fatal("a partial credential set must not resolve")
	}

	// Profile files: credentials and config sections (the latter with the
	// "profile " prefix).
	dir := t.TempDir()
	credentialsPath := filepath.Join(dir, "credentials")
	if err := os.WriteFile(credentialsPath, []byte(
		"[default]\naws_access_key_id = DEFAULT\naws_secret_access_key = DSECRET\n\n"+
			"[work]\naws_access_key_id=WKEY\naws_secret_access_key=WSECRET\naws_session_token=WTOKEN\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "config")
	if err := os.WriteFile(configPath, []byte("[profile other]\naws_access_key_id = OKEY\naws_secret_access_key = OSECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profileEnv := ProviderEnv{"AWS_SHARED_CREDENTIALS_FILE": credentialsPath}
	credentials, ok = ResolveAWSProfileCredentials("work", profileEnv)
	if !ok || credentials.AccessKeyID != "WKEY" || credentials.SessionToken != "WTOKEN" {
		t.Fatalf("credentials = %+v ok = %v", credentials, ok)
	}
	if _, ok := ResolveAWSProfileCredentials("missing", profileEnv); ok {
		t.Fatal("unknown profiles must not resolve")
	}
	configEnv := ProviderEnv{"AWS_CONFIG_FILE": configPath}
	if credentials, ok := ResolveAWSProfileCredentials("other", configEnv); !ok || credentials.AccessKeyID != "OKEY" {
		t.Fatalf("credentials = %+v ok = %v", credentials, ok)
	}
	// A profile without both keys does not resolve.
	partialPath := filepath.Join(dir, "partial")
	if err := os.WriteFile(partialPath, []byte("[p]\naws_access_key_id = ONLY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := ResolveAWSProfileCredentials("p", ProviderEnv{"AWS_SHARED_CREDENTIALS_FILE": partialPath}); ok {
		t.Fatal("partial profiles must not resolve")
	}
}

func TestBedrockBearerTokenResolution(t *testing.T) {
	// An explicit option wins over the environment.
	token, use, skip := ResolveBedrockBearerToken(&BedrockOptions{
		APIKey: "option-token", Env: ProviderEnv{"AWS_BEARER_TOKEN_BEDROCK": "env-token"},
	})
	if token != "option-token" || !use || skip {
		t.Fatalf("token = %q use = %v skip = %v", token, use, skip)
	}
	// The environment fallback.
	token, use, _ = ResolveBedrockBearerToken(&BedrockOptions{
		Env: ProviderEnv{"AWS_BEARER_TOKEN_BEDROCK": "env-token"},
	})
	if token != "env-token" || !use {
		t.Fatalf("token = %q use = %v", token, use)
	}
	// AWS_BEDROCK_SKIP_AUTH=1 disables bearer auth.
	token, use, skip = ResolveBedrockBearerToken(&BedrockOptions{
		APIKey: "option-token", Env: ProviderEnv{"AWS_BEDROCK_SKIP_AUTH": "1"},
	})
	if token != "option-token" || use || !skip {
		t.Fatalf("token = %q use = %v skip = %v", token, use, skip)
	}
	if token, use, _ := ResolveBedrockBearerToken(nil); token != "" || use {
		t.Fatalf("token = %q use = %v", token, use)
	}
}

func TestBedrockErrorFormatting(t *testing.T) {
	// A modeled exception name maps to the legacy prefix.
	err := &ProviderError{Status: 429, Message: "rate exceeded", Body: "rate exceeded", Code: "ThrottlingException"}
	if got := FormatBedrockError(err); got != "Throttling error: rate exceeded" {
		t.Fatalf("formatted = %q", got)
	}
	// An unmapped exception name is used verbatim.
	err = &ProviderError{Status: 400, Message: "bad", Body: "bad", Code: "SomethingNewException"}
	if got := FormatBedrockError(err); got != "SomethingNewException: bad" {
		t.Fatalf("formatted = %q", got)
	}
	// A non-exception code falls back to the plain message.
	err = &ProviderError{Status: 500, Message: "boom", Body: "boom", Code: "TimeoutError"}
	if got := FormatBedrockError(err); got != "boom" {
		t.Fatalf("formatted = %q", got)
	}
	// A status with a body that the message does not carry is surfaced.
	err = &ProviderError{Status: 403, Message: "Forbidden", Body: `{"message":"nope"}`}
	if got := FormatBedrockError(err); !strings.Contains(got, "403:") || !strings.Contains(got, "nope") {
		t.Fatalf("formatted = %q", got)
	}
	// The data-retention hint is appended when the surfaced text mentions it.
	// (The message must carry the body, otherwise the status/body form is used,
	// exactly as upstream does.)
	retention := "data retention mode 'default' is not available"
	err = &ProviderError{Status: 400, Message: retention, Body: retention}
	if got := FormatBedrockError(err); !strings.Contains(got, BedrockDataRetentionDocsURL) {
		t.Fatalf("formatted = %q", got)
	}
	if got := FormatBedrockError(nil); got != "" {
		t.Fatalf("formatted = %q", got)
	}
}

// bedrock-converse-stream.ts uses JavaScript trim and String.length for header values.
func TestNormalizeBedrockDiagnosticUsesJavaScriptStringSemantics(t *testing.T) {
	value := strings.Repeat("é", 101)
	got, ok := NormalizeBedrockDiagnosticValue(value)
	if !ok || got != value {
		t.Fatalf("normalized value has length %d, accepted = %v; want 101 UTF-16 units accepted", len(got), ok)
	}
	if got, ok := NormalizeBedrockDiagnosticValue("\uFEFFrequest\uFEFF"); !ok || got != "request" {
		t.Fatalf("BOM-trimmed value = %q, accepted = %v", got, ok)
	}
}

func TestBedrockFailureDiagnostic(t *testing.T) {
	message := &AssistantMessage{}
	err := &ProviderError{Status: 503, Body: "x", Code: "ServiceUnavailableException"}
	AppendBedrockFailureDiagnostic(message, err, "request-1")
	if len(message.Diagnostics) != 1 || message.Diagnostics[0].Type != "bedrock_response_failure" {
		t.Fatalf("diagnostics = %+v", message.Diagnostics)
	}
	details := string(message.Diagnostics[0].Details)
	for _, needle := range []string{`"status":503`, `"errorCode":"ServiceUnavailableException"`, `"requestId":"request-1"`} {
		if !strings.Contains(details, needle) {
			t.Fatalf("details missing %s: %s", needle, details)
		}
	}
	// Over-long request ids are dropped, and empty details produce no
	// diagnostic.
	other := &AssistantMessage{}
	AppendBedrockFailureDiagnostic(other, &ProviderError{Status: 1}, strings.Repeat("x", 201))
	details = string(other.Diagnostics[0].Details)
	if strings.Contains(details, "requestId") {
		t.Fatalf("over-long request id must be dropped: %s", details)
	}
	empty := &AssistantMessage{}
	AppendBedrockFailureDiagnostic(empty, nil, "")
	if len(empty.Diagnostics) != 0 {
		t.Fatalf("diagnostics = %+v", empty.Diagnostics)
	}
}

func TestReservedBedrockHeaders(t *testing.T) {
	for _, key := range []string{"authorization", "Host", "X-Amz-Date", "x-amz-security-token"} {
		if !IsReservedBedrockHeader(key) {
			t.Errorf("%s must be reserved", key)
		}
	}
	for _, key := range []string{"x-custom", "user-agent", "content-type"} {
		if IsReservedBedrockHeader(key) {
			t.Errorf("%s must not be reserved", key)
		}
	}
}

func TestMapBedrockStopReason(t *testing.T) {
	cases := []struct {
		reason string
		want   StopReason
		error  string
	}{
		{"end_turn", StopStop, ""},
		{"stop_sequence", StopStop, ""},
		{"max_tokens", StopLength, ""},
		{"model_context_window_exceeded", StopLength, ""},
		{"tool_use", StopToolUse, ""},
		{"", StopError, ""},
		{"mystery", StopError, "Provider stopped with: mystery"},
	}
	for _, testCase := range cases {
		reason, message := MapBedrockStopReason(testCase.reason)
		if reason != testCase.want || message != testCase.error {
			t.Errorf("MapBedrockStopReason(%q) = %s/%q, want %s/%q",
				testCase.reason, reason, message, testCase.want, testCase.error)
		}
	}
}

// buildAWSEventStreamMessage encodes a test frame; t may be nil when the caller
// only passes supported header values.
func buildAWSEventStreamMessage(t *testing.T, headers map[string]any, payload []byte) []byte {
	if t != nil {
		t.Helper()
	}
	var headerBlock []byte
	for name, value := range headers {
		headerBlock = append(headerBlock, byte(len(name)))
		headerBlock = append(headerBlock, name...)
		switch typed := value.(type) {
		case string:
			headerBlock = append(headerBlock, awsHeaderString)
			length := make([]byte, 2)
			binary.BigEndian.PutUint16(length, uint16(len(typed)))
			headerBlock = append(headerBlock, length...)
			headerBlock = append(headerBlock, typed...)
		case int:
			headerBlock = append(headerBlock, awsHeaderInt)
			encoded := make([]byte, 4)
			binary.BigEndian.PutUint32(encoded, uint32(typed))
			headerBlock = append(headerBlock, encoded...)
		case bool:
			if typed {
				headerBlock = append(headerBlock, awsHeaderBoolTrue)
			} else {
				headerBlock = append(headerBlock, awsHeaderBoolFalse)
			}
		default:
			if t != nil {
				t.Fatalf("unsupported header value %T", value)
			}
			panic("unsupported header value")
		}
	}
	totalLength := awsEventStreamPreludeLength + len(headerBlock) + len(payload) + 4
	prelude := make([]byte, awsEventStreamPreludeLength)
	binary.BigEndian.PutUint32(prelude[0:4], uint32(totalLength))
	binary.BigEndian.PutUint32(prelude[4:8], uint32(len(headerBlock)))
	binary.BigEndian.PutUint32(prelude[8:12], crc32.ChecksumIEEE(prelude[:8]))
	message := append([]byte{}, prelude...)
	message = append(message, headerBlock...)
	message = append(message, payload...)
	crc := make([]byte, 4)
	binary.BigEndian.PutUint32(crc, crc32.ChecksumIEEE(message))
	return append(message, crc...)
}

func TestAWSEventStreamDecoding(t *testing.T) {
	first := buildAWSEventStreamMessage(t, map[string]any{
		":message-type": "event",
		":event-type":   "contentBlockDelta",
		":content-type": "application/json",
		"customNumber":  42,
		"customBool":    true,
	}, []byte(`{"delta":{"text":"hi"}}`))
	second := buildAWSEventStreamMessage(t, map[string]any{
		":message-type":   "exception",
		":exception-type": "ThrottlingException",
		":content-type":   "application/json",
	}, []byte(`{"message":"slow down"}`))

	reader := bytes.NewReader(append(first, second...))
	decoded, err := ReadAWSEventStreamMessage(reader)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Headers[":message-type"] != "event" || decoded.Headers[":event-type"] != "contentBlockDelta" ||
		decoded.Headers[":content-type"] != "application/json" {
		t.Fatalf("headers = %#v", decoded.Headers)
	}
	if number, ok := decoded.Headers["customNumber"].(int32); !ok || number != 42 {
		t.Fatalf("customNumber = %#v", decoded.Headers["customNumber"])
	}
	if flag, ok := decoded.Headers["customBool"].(bool); !ok || !flag {
		t.Fatalf("customBool = %#v", decoded.Headers["customBool"])
	}
	if string(decoded.Payload) != `{"delta":{"text":"hi"}}` {
		t.Fatalf("payload = %s", decoded.Payload)
	}

	decoded, err = ReadAWSEventStreamMessage(reader)
	if err != nil || decoded.Headers[":exception-type"] != "ThrottlingException" {
		t.Fatalf("decoded = %+v err = %v", decoded, err)
	}
	// A clean end reports io.EOF.
	if _, err := ReadAWSEventStreamMessage(reader); err != io.EOF {
		t.Fatalf("err = %v", err)
	}

	// A corrupt prelude CRC is detected.
	corrupt := buildAWSEventStreamMessage(t, map[string]any{":message-type": "event"}, []byte("{}"))
	corrupt[9] ^= 0xff
	if _, err := ReadAWSEventStreamMessage(bytes.NewReader(corrupt)); err == nil ||
		!strings.Contains(err.Error(), "prelude checksum mismatch") {
		t.Fatalf("err = %v", err)
	}
	// A corrupt message CRC is detected.
	corrupt = buildAWSEventStreamMessage(t, map[string]any{":message-type": "event"}, []byte("{}"))
	corrupt[len(corrupt)-1] ^= 0xff
	if _, err := ReadAWSEventStreamMessage(bytes.NewReader(corrupt)); err == nil ||
		!strings.Contains(err.Error(), "message checksum mismatch") {
		t.Fatalf("err = %v", err)
	}
	// A short read is an error.
	if _, err := ReadAWSEventStreamMessage(bytes.NewReader([]byte{0, 0, 0})); err == nil {
		t.Fatal("truncated frames must error")
	}
}

// A frame's length comes from the peer, so a twelve-byte prelude that announces the
// 16 MiB maximum must not allocate that size before any body byte arrives: a
// malformed or hostile endpoint could otherwise force 16 MiB per connection attempt
// for twelve bytes sent. The reader now grows the buffer as bytes actually arrive.
func TestAWSEventStreamMessageDoesNotPreallocateTheAnnouncedLength(t *testing.T) {
	prelude := make([]byte, awsEventStreamPreludeLength)
	binary.BigEndian.PutUint32(prelude[0:4], 16<<20)
	binary.BigEndian.PutUint32(prelude[4:8], 0)
	binary.BigEndian.PutUint32(prelude[8:12], crc32.ChecksumIEEE(prelude[0:8]))

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	// A stream that ends right after the prelude is a cut-off message. It must
	// not look like the clean end of stream (bare io.EOF), which the Bedrock
	// reader accepts as a finished response (AWS SDK event-stream decoding
	// treats a short frame as an error).
	if _, err := ReadAWSEventStreamMessage(bytes.NewReader(prelude)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("a truncated frame must fail with ErrUnexpectedEOF, got %v", err)
	}
	runtime.ReadMemStats(&after)
	if grew := after.TotalAlloc - before.TotalAlloc; grew > 1<<20 {
		t.Fatalf("a truncated 16 MiB frame allocated %d bytes, want under 1 MiB", grew)
	}
}

// TestBedrockOptionsKeepTheOtherMembersOnAWrongTypedOne pins the tolerance the
// reference gets by not validating: it spreads options.requestMetadata into the
// request and lets the service reject a non-string value, so one bad member
// never costs the rest. The typed Go decode failed the whole struct, losing the
// region and the bearer token, which sent the request to the default region and
// unauthenticated.
func TestBedrockOptionsKeepTheOtherMembersOnAWrongTypedOne(t *testing.T) {
	var options BedrockOptions
	err := json.Unmarshal([]byte(`{"requestMetadata":{"c":2},"region":"us-west-2","bearerToken":"tok"}`), &options)
	if err != nil {
		t.Fatalf("a numeric requestMetadata value must not fail the decode: %v", err)
	}
	if options.Region != "us-west-2" || options.BearerToken != "tok" {
		t.Fatalf("region = %q, token = %q; the other members must survive", options.Region, options.BearerToken)
	}
	// A well-formed option set decodes exactly, including the metadata order.
	options = BedrockOptions{}
	if err := json.Unmarshal([]byte(`{"region":"eu-west-1","bearerToken":"t","requestMetadata":{"a":"b","c":"d"}}`), &options); err != nil {
		t.Fatal(err)
	}
	if options.Region != "eu-west-1" || options.BearerToken != "t" ||
		len(options.RequestMetadata) != 2 || options.RequestMetadata["c"] != "d" ||
		!reflect.DeepEqual(options.RequestMetadataOrder, []string{"a", "c"}) {
		t.Fatalf("well-formed decode changed: %+v", options)
	}
}

// @smithy/signature-v4 getCanonicalPath (uriEscapePath, the non-S3 default)
// URI-encodes the path as sent a second time and normalizes its segments, so a
// Bedrock model id such as "anthropic.claude-v1:0" (sent as %3A) signs as %253A.
func TestSigV4CanonicalPathIsDoubleEncoded(t *testing.T) {
	for path, want := range map[string]string{
		"":  "/",
		"/": "/",
		"/model/anthropic.claude-v1%3A0/converse-stream":                              "/model/anthropic.claude-v1%253A0/converse-stream",
		"/model/arn%3Aaws%3Abedrock%3Aus-east-1%3A1%3Ainference-profile%2Fx/converse": "/model/arn%253Aaws%253Abedrock%253Aus-east-1%253A1%253Ainference-profile%252Fx/converse",
		"/a//b/./c/../d/": "/a/b/d/",
	} {
		if got := canonicalAWSPath(path); got != want {
			t.Errorf("canonicalAWSPath(%q) = %q, want %q", path, got, want)
		}
	}
}

// pi v1.7.0 (fb0fe823) api/bedrock-converse-stream.ts:213 extracts the region
// with
//
//	const arnRegionMatch = model.id.match(/^arn:aws(?:-[a-z0-9-]+)?:bedrock:([a-z0-9-]+):/);
//
// so the match is anchored, the partition suffix must be [a-z0-9-]+, and the
// region must be a whole [a-z0-9-]+ run followed by a colon. Splitting the ARN
// on ":" and taking part 3 accepted a truncated ARN, an uppercase region and a
// region containing characters AWS never allows, so a model id like
// "arn:aws:bedrock:us.east:1:x" pinned config.region to "us.east".
func TestBedrockARNRegionFollowsTheReferencePattern(t *testing.T) {
	tests := []struct {
		modelID string
		want    string
	}{
		// A whole ARN with a region.
		{"arn:aws:bedrock:us-east-1:123456789012:inference-profile/x", "us-east-1"},
		{"arn:aws-cn:bedrock:cn-north-1:1:x", "cn-north-1"},
		{"arn:aws-us-gov:bedrock:us-gov-west-1:1:x", "us-gov-west-1"},
		{"arn:aws:bedrock:1:1:x", "1"},
		{"arn:aws:bedrock:---:1:x", "---"},
		// The region run must be followed by a colon.
		{"arn:aws:bedrock:us-east-1", ""},
		{"arn:aws:bedrock:us-east-1:", "us-east-1"},
		// Only [a-z0-9-] characters.
		{"arn:aws:bedrock:US-EAST-1:1:x", ""},
		{"arn:aws:bedrock:us_east_1:1:x", ""},
		{"arn:aws:bedrock:us.east:1:x", ""},
		{"arn:aws:bedrock:us-east-1 extra:1:x", ""},
		{"arn:aws:bedrock::1:x", ""},
		// The partition suffix is [a-z0-9-]+, lowercase, and optional.
		{"arn:aws:bedrock:us-east-1:1:x", "us-east-1"},
		{"arn:awsx:bedrock:us-east-1:1:x", ""},
		{"arn:aws-US:bedrock:us-east-1:1:x", ""},
		// Not a bedrock ARN, or not an ARN at all.
		{"arn:aws:s3:us-west-2:1:x", ""},
		{"ARN:AWS:BEDROCK:US-EAST-1:1:x", ""},
		{"arn:aws:bedrock", ""},
		{"anthropic.claude-sonnet-4-5-v1:0", ""},
	}
	for _, test := range tests {
		if got := bedrockARNRegion(test.modelID); got != test.want {
			t.Errorf("bedrockARNRegion(%q) = %q, want %q", test.modelID, got, test.want)
		}
	}
	// The resolved region reaches the config path the same way.
	arnModel := &Model{ID: "arn:aws:bedrock:us.east:1:x"}
	if region := ResolveBedrockRegion(arnModel, nil, "eu-west-1", "", true, false); region != "eu-west-1" {
		t.Errorf("region = %q, want the configured region when the ARN region is invalid", region)
	}
}

// AWS_CONFIG_FILE redirects only the shared config file; the credentials file
// keeps its own default (Smithy getConfigFilepath/getCredentialsFilepath resolve
// the two independently). The port treated AWS_CONFIG_FILE as replacing the whole
// search path, so credentials from ~/.aws/credentials were never read (D719).
func TestAWSConfigFileRedirectKeepsTheCredentialsFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "myconfig")
	credentialsPath := filepath.Join(home, ".aws", "credentials")
	if err := os.MkdirAll(filepath.Dir(credentialsPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("[profile p]\nregion = eu-west-1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentialsPath, []byte("[p]\naws_access_key_id = CREDKEY\naws_secret_access_key = CREDSECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := ProviderEnv{"AWS_CONFIG_FILE": configPath}

	credentials, ok := ResolveAWSProfileCredentials("p", env)
	if !ok || credentials.AccessKeyID != "CREDKEY" || credentials.SecretAccessKey != "CREDSECRET" {
		t.Fatalf("credentials = %+v ok=%v; want the ~/.aws/credentials values", credentials, ok)
	}
	if region := ResolveAWSProfileRegion("p", env); region != "eu-west-1" {
		t.Fatalf("region = %q; want eu-west-1 from AWS_CONFIG_FILE", region)
	}

	// AWS_SHARED_CREDENTIALS_FILE still redirects the credentials file.
	otherDir := t.TempDir()
	otherPath := filepath.Join(otherDir, "creds")
	if err := os.WriteFile(otherPath, []byte("[p]\naws_access_key_id = OTHER\naws_secret_access_key = OTHERSECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env["AWS_SHARED_CREDENTIALS_FILE"] = otherPath
	credentials, ok = ResolveAWSProfileCredentials("p", env)
	if !ok || credentials.AccessKeyID != "OTHER" {
		t.Fatalf("credentials with AWS_SHARED_CREDENTIALS_FILE = %+v ok=%v; want OTHER", credentials, ok)
	}
}

// AWS_SHARED_CREDENTIALS_FILE likewise redirects only the credentials file: the
// shared config file is still read, so a profile whose keys live there resolves
// (Smithy loadSharedConfigFiles loads both files every time) (D719).
func TestAWSCredentialsFileRedirectKeepsTheConfigFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configPath := filepath.Join(home, ".aws", "config")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("[profile p]\naws_access_key_id = FROMCONFIG\naws_secret_access_key = FROMSECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	otherPath := filepath.Join(t.TempDir(), "creds")
	if err := os.WriteFile(otherPath, []byte("[q]\naws_access_key_id = Q\naws_secret_access_key = QS\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := ProviderEnv{"AWS_SHARED_CREDENTIALS_FILE": otherPath}
	credentials, ok := ResolveAWSProfileCredentials("p", env)
	if !ok || credentials.AccessKeyID != "FROMCONFIG" {
		t.Fatalf("credentials = %+v ok=%v; want the ~/.aws/config values", credentials, ok)
	}
}

// pi v1.10.0 23b38e60d Smithy parseIni strips inline comments introduced by
// a line-leading or whitespace-preceded # or ; before trimming values.
func TestAWSSharedConfigINIParsesInlineComments(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config")
	content := "# global comment\n[profile work] # section comment\nregion = eu-west-1 # primary\nretry_mode = adaptive ; retries\nmax_attempts = 5\n"
	if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	env := ProviderEnv{"AWS_CONFIG_FILE": configPath}
	if region := ResolveAWSProfileRegion("work", env); region != "eu-west-1" {
		t.Fatalf("region = %q, want eu-west-1 without the inline comment", region)
	}
	if mode, ok := resolveAWSSharedConfigSetting("work", "retry_mode", env); !ok || mode != "adaptive" {
		t.Fatalf("retry_mode = %q ok=%v, want adaptive", mode, ok)
	}
	if maxAttempts, ok := resolveAWSSharedConfigSetting("work", "max_attempts", env); !ok || maxAttempts != "5" {
		t.Fatalf("max_attempts = %q ok=%v, want 5", maxAttempts, ok)
	}
}

// pi v1.10.0 23b38e60d Smithy shared config loading merges the config and
// credentials profiles per property: credentials win for credentials and
// region, config wins for max_attempts, the config file only names profiles
// through [profile <name>]/[default], and the credentials file uses [name].
func TestAWSSharedConfigProfilesMergeAndNormalize(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config")
	credentialsPath := filepath.Join(dir, "credentials")
	if err := os.WriteFile(configPath, []byte(
		"[profile p]\nregion = eu-west-1\naws_access_key_id = CONFIGKEY\naws_secret_access_key = CONFIGSECRET\nmax_attempts = 5\n"+
			"[bare]\nregion = ap-south-1\naws_access_key_id = BAREKEY\naws_secret_access_key = BARESECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(credentialsPath, []byte(
		"[p]\nregion = us-east-1\naws_access_key_id = CREDKEY\nmax_attempts = 9\n"+
			"[profile q]\naws_access_key_id = QKEY\naws_secret_access_key = QSECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := ProviderEnv{"AWS_CONFIG_FILE": configPath, "AWS_SHARED_CREDENTIALS_FILE": credentialsPath}

	credentials, ok := ResolveAWSProfileCredentials("p", env)
	if !ok || credentials.AccessKeyID != "CREDKEY" || credentials.SecretAccessKey != "CONFIGSECRET" {
		t.Fatalf("merged credentials = %+v ok=%v, want CREDKEY + CONFIGSECRET", credentials, ok)
	}
	if region := ResolveAWSProfileRegion("p", env); region != "us-east-1" {
		t.Fatalf("region = %q, want us-east-1 from the credentials file", region)
	}
	if value, ok := resolveAWSSharedConfigSetting("p", "max_attempts", env); !ok || value != "5" {
		t.Fatalf("max_attempts = %q ok=%v, want 5 from the config file", value, ok)
	}
	if credentials, ok := ResolveAWSProfileCredentials("bare", env); ok {
		t.Fatalf("bare config section resolved credentials %+v", credentials)
	}
	if region := ResolveAWSProfileRegion("bare", env); region != "" {
		t.Fatalf("bare config section resolved region %q", region)
	}
	if credentials, ok := ResolveAWSProfileCredentials("q", env); ok {
		t.Fatalf("profile-prefixed credentials section resolved %+v", credentials)
	}
}
