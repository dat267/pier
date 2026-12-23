package coding

import (
	"bytes"
	ctxpkg "context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dat267/pier/ai"
)

// Round 95 unit tests: config-value resolution, provider attribution, runtime
// credentials, and startup timings.

func TestParseConfigValueTemplate(t *testing.T) {
	type part struct {
		env   bool
		value string
	}
	cases := []struct {
		name  string
		input string
		want  []part
	}{
		{"literal", "sk-abc", []part{{value: "sk-abc"}}},
		{"bare env", "$ANTHROPIC_API_KEY", []part{{env: true, value: "ANTHROPIC_API_KEY"}}},
		{"braced env", "${ANTHROPIC_API_KEY}", []part{{env: true, value: "ANTHROPIC_API_KEY"}}},
		{"prefix", "Bearer $TOKEN", []part{{value: "Bearer "}, {env: true, value: "TOKEN"}}},
		{"suffix", "${TOKEN}-suffix", []part{{env: true, value: "TOKEN"}, {value: "-suffix"}}},
		{"two envs", "$A$B", []part{{env: true, value: "A"}, {env: true, value: "B"}}},
		{"escaped dollar", "$$literal", []part{{value: "$literal"}}},
		{"escaped bang", "$!literal", []part{{value: "!literal"}}},
		{"trailing dollar", "value$", []part{{value: "value$"}}},
		{"invalid brace name", "${1BAD}", []part{{value: "${1BAD}"}}},
		{"unclosed brace", "${OPEN", []part{{value: "${OPEN"}}},
		{"dollar before space", "a $ b", []part{{value: "a $ b"}}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			parts := parseConfigValueTemplate(testCase.input)
			if len(parts) != len(testCase.want) {
				t.Fatalf("parts = %+v want %+v", parts, testCase.want)
			}
			for index, expected := range testCase.want {
				if parts[index].isEnv != expected.env || parts[index].value != expected.value {
					t.Fatalf("part %d = %+v want %+v", index, parts[index], expected)
				}
			}
			// Adjacent literals are merged.
			for index := 1; index < len(parts); index++ {
				if !parts[index].isEnv && !parts[index-1].isEnv {
					t.Fatalf("unmerged literals: %+v", parts)
				}
			}
		})
	}
}

func TestResolveConfigValue(t *testing.T) {
	env := map[string]string{"TOKEN": "secret", "EMPTY": ""}
	t.Setenv("PROCESS_TOKEN", "from-process")

	cases := []struct {
		input string
		want  string
		ok    bool
	}{
		{"literal", "literal", true},
		{"$TOKEN", "secret", true},
		{"${TOKEN}", "secret", true},
		{"Bearer $TOKEN", "Bearer secret", true},
		{"$PROCESS_TOKEN", "from-process", true},
		{"$MISSING", "", false},
		{"prefix-$MISSING", "", false},
		{"$EMPTY", "", false},
		{"$$TOKEN", "$TOKEN", true},
		{"$!TOKEN", "!TOKEN", true},
	}
	for _, testCase := range cases {
		got, ok := ResolveConfigValue(testCase.input, env)
		if got != testCase.want || ok != testCase.ok {
			t.Errorf("ResolveConfigValue(%q) = %q, %v; want %q, %v", testCase.input, got, ok, testCase.want, testCase.ok)
		}
	}

	// An environment map wins over the process environment.
	t.Setenv("TOKEN", "from-process")
	if got, ok := ResolveConfigValue("$TOKEN", env); !ok || got != "secret" {
		t.Fatalf("value = %q, %v; want secret, true", got, ok)
	}

	// Env var name helpers.
	if name := GetConfigValueEnvVarName("$TOKEN"); name != "TOKEN" {
		t.Fatalf("name = %q", name)
	}
	if name := GetConfigValueEnvVarName("Bearer $TOKEN"); name != "" {
		t.Fatalf("name = %q", name)
	}
	if name := GetConfigValueEnvVarName("!command"); name != "" {
		t.Fatalf("name = %q", name)
	}
	names := GetConfigValueEnvVarNames("${A}-$B-$A")
	if want := []string{"A", "B"}; !slices.Equal(names, want) {
		t.Fatalf("names = %v, want %v", names, want)
	}
	missing := GetMissingConfigValueEnvVarNames("$A-$MISSING", map[string]string{"A": "1"})
	if want := []string{"MISSING"}; !slices.Equal(missing, want) {
		t.Fatalf("missing = %v, want %v", missing, want)
	}
	if IsConfigValueConfigured("$A", map[string]string{"A": "1"}) != true {
		t.Fatal("configured")
	}
	if IsCommandConfigValue("$A") || !IsCommandConfigValue("!echo hi") {
		t.Fatal("command detection")
	}
}

func TestResolveConfigValueCommandTrimsJavaScriptWhitespace(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("printf octal escapes are POSIX shell syntax")
	}
	value, ok := ResolveConfigValueUncached(`!printf '\357\273\277secret\357\273\277'`, nil)
	if !ok || value != "secret" {
		t.Fatalf("command value = %q, %v; want JavaScript-trimmed output", value, ok)
	}
}

func TestResolveConfigValueCommand(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no shell available")
	}
	ClearConfigValueCache()
	value, ok := ResolveConfigValue("!printf 'sk-from-command'", nil)
	if !ok || value != "sk-from-command" {
		t.Fatalf("value = %q ok = %v", value, ok)
	}
	if value, ok := ResolveConfigValueUncached(`!printf '\377'`, nil); !ok || value != "\uFFFD" {
		t.Fatalf("invalid UTF-8 command output = %q, %v; want replacement rune", value, ok)
	}
	// The result is cached; a failing command caches its absence too.
	if value, ok := ResolveConfigValue("!printf 'sk-from-command'", nil); !ok || value != "sk-from-command" {
		t.Fatalf("cached value = %q, %v; want sk-from-command, true", value, ok)
	}
	if _, ok := ResolveConfigValue("!exit 3", nil); ok {
		t.Fatal("failing command must not resolve")
	}
	if _, ok := ResolveConfigValue("!exit 3", nil); ok {
		t.Fatal("cached failure must not resolve")
	}
	// The uncached variant re-runs.
	if value, ok := ResolveConfigValueUncached("!printf 'x'", nil); !ok || value != "x" {
		t.Fatalf("uncached value = %q ok = %v", value, ok)
	}
	// Unicode-safe environments still resolve commands.
	if value, ok := ResolveConfigValueUncached("!printf 'ok'", map[string]string{"IGNORED": "1"}); !ok || value != "ok" {
		t.Fatalf("value = %q", value)
	}
	ClearConfigValueCache()
}

// Pinned core/resolve-config-value.ts keeps one synchronous Map entry per
// command; concurrent Go callers must share the same in-flight execution.
func TestResolveConfigValueCommandCacheDeduplicatesConcurrentCalls(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test command uses POSIX shell syntax")
	}
	ClearConfigValueCache()
	defer ClearConfigValueCache()

	marker := filepath.Join(t.TempDir(), "executions")
	quotedMarker := "'" + strings.ReplaceAll(marker, "'", "'\\''") + "'"
	config := "!printf x >> " + quotedMarker + "; sleep 0.1; printf cached"
	const callers = 8
	start := make(chan struct{})
	var wait sync.WaitGroup
	wait.Add(callers)
	failures := make(chan error, callers)
	for range callers {
		go func() {
			defer wait.Done()
			<-start
			value, ok := ResolveConfigValue(config, nil)
			if !ok || value != "cached" {
				failures <- fmt.Errorf("resolved = %q, %v", value, ok)
			}
		}()
	}
	close(start)
	wait.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}

	contents := readFileBytes(t, marker)
	if got := len(contents); got != 1 {
		t.Fatalf("shell command executions = %d; want 1", got)
	}
}

func TestResolveConfigValueOrThrow(t *testing.T) {
	_, err := ResolveConfigValueOrThrow("!exit 4", "API key", nil)
	if err == nil || err.Error() != "Failed to resolve API key from shell command: exit 4" {
		t.Fatalf("err = %v", err)
	}
	_, err = ResolveConfigValueOrThrow("$MISSING_ONE", "API key", nil)
	if err == nil || err.Error() != "Failed to resolve API key from environment variable: MISSING_ONE" {
		t.Fatalf("err = %v", err)
	}
	_, err = ResolveConfigValueOrThrow("$ONE-$TWO", "Token", map[string]string{})
	if err == nil || err.Error() != "Failed to resolve Token from environment variables: ONE, TWO" {
		t.Fatalf("err = %v", err)
	}
	// A literal always resolves.
	if value, err := ResolveConfigValueOrThrow("literal", "API key", nil); err != nil || value != "literal" {
		t.Fatalf("value = %q err = %v", value, err)
	}
}

func TestResolveHeaders(t *testing.T) {
	env := map[string]string{"TOKEN": "secret"}
	headers := map[string]string{"authorization": "Bearer $TOKEN", "x-static": "v", "x-missing": "$MISSING"}
	resolved := ResolveHeaders(headers, env)
	if len(resolved) != 2 || resolved["authorization"] != "Bearer secret" || resolved["x-static"] != "v" {
		t.Fatalf("resolved = %v", resolved)
	}
	if ResolveHeaders(nil, env) != nil {
		t.Fatal("nil headers")
	}
	if ResolveHeaders(map[string]string{"x": "$MISSING"}, env) != nil {
		t.Fatal("all-missing headers must be nil")
	}

	_, err := ResolveHeadersOrThrow(headers, "Provider", env)
	if err == nil || err.Error() != `Failed to resolve Provider header "x-missing" from environment variable: MISSING` {
		t.Fatalf("err = %v", err)
	}
	resolved, err = ResolveHeadersOrThrow(map[string]string{"a": "1"}, "Provider", env)
	if err != nil || resolved["a"] != "1" {
		t.Fatalf("resolved = %v err = %v", resolved, err)
	}
	if resolved, err := ResolveHeadersOrThrow(nil, "Provider", env); err != nil || resolved != nil {
		t.Fatalf("resolved = %v err = %v", resolved, err)
	}

	// D559: with several unresolvable headers the error always names the first
	// in key order, not whichever Go's map iteration yields.
	for range 50 {
		_, err := ResolveHeadersOrThrow(map[string]string{"b": "$MISSING_B", "a": "$MISSING_A", "c": "$MISSING_C"}, "Provider", env)
		if err == nil || err.Error() != `Failed to resolve Provider header "a" from environment variable: MISSING_A` {
			t.Fatalf("err = %v", err)
		}
	}
}

// Reference: pi v1.4.0 utils/identity.ts. WHATWG hostnames are
// lowercased; a mixed-case provider host must still qualify for attribution.
func TestProviderAttributionHostIgnoresCase(t *testing.T) {
	model := &ai.Model{Provider: "custom", BaseURL: "https://INTEGRATE.API.NVIDIA.COM/v1"}
	if headers := ai.AttributionHeaders(model, &ai.ClientIdentity{Attribution: ai.PIAttribution}); headers["X-BILLING-INVOKE-ORIGIN"] != "Pi" {
		t.Fatalf("mixed-case provider host headers = %v", headers)
	}
	model.BaseURL = "https://example.com/v1"
	if headers := ai.AttributionHeaders(model, &ai.ClientIdentity{Attribution: ai.PIAttribution}); len(headers) != 0 {
		t.Fatalf("unrelated host headers = %v", headers)
	}
}

// Reference: pi v1.7.0 (fb0fe823) core/client-identity.ts returns explicit
// detailed mode, the build version, the pi-coding-agent client token and
// PI_ATTRIBUTION in that insertion order, whatever PI_TELEMETRY holds (the
// telemetry switch was removed). pi v1.11.0 aaf8155f3 adds the client token.
func TestClientIdentityJSON(t *testing.T) {
	version, err := ai.MarshalJSON(Version)
	if err != nil {
		t.Fatal(err)
	}
	for _, telemetry := range []string{"1", "0", ""} {
		t.Setenv("PI_TELEMETRY", telemetry)
		encoded, err := ai.MarshalJSON(ClientIdentity())
		if err != nil {
			t.Fatal(err)
		}
		want := `{"userAgent":"detailed","version":` + string(version) +
			`,"client":"pi-coding-agent","attribution":{"name":"pi","url":"https://pi.dev","categories":["cli-agent"]}}`
		if string(encoded) != want {
			t.Fatalf("PI_TELEMETRY=%q: identity = %s; want %s", telemetry, encoded, want)
		}
	}
}

func TestProviderAttributionHeaders(t *testing.T) {
	identity := ClientIdentity()
	openRouter := &ai.Model{Provider: "openrouter", BaseURL: "https://openrouter.ai/api/v1"}
	headers := ai.AttributionHeaders(openRouter, identity)
	if headers["HTTP-Referer"] != "https://pi.dev" || headers["X-OpenRouter-Title"] != "pi" ||
		headers["X-OpenRouter-Categories"] != "cli-agent" {
		t.Fatalf("headers = %v", headers)
	}
	// A model whose base URL is OpenRouter qualifies even with another
	// provider id.
	viaURL := &ai.Model{Provider: "custom", BaseURL: "https://openrouter.ai/api/v1"}
	if ai.AttributionHeaders(viaURL, identity)["X-OpenRouter-Title"] != "pi" {
		t.Fatal("hostname detection")
	}
	nvidia := &ai.Model{Provider: "nvidia", BaseURL: "https://integrate.api.nvidia.com/v1"}
	if ai.AttributionHeaders(nvidia, identity)["X-BILLING-INVOKE-ORIGIN"] != "Pi" {
		t.Fatal("nvidia headers")
	}
	// v1.4.0 moved attribution into pi-ai and dropped the Cloudflare
	// User-Agent override; Cloudflare requests use the plain pi agent.
	cloudflare := &ai.Model{Provider: "cloudflare-workers-ai", BaseURL: "https://api.cloudflare.com/x"}
	if headers := ai.AttributionHeaders(cloudflare, identity); headers != nil {
		t.Fatalf("cloudflare headers = %v", headers)
	}
	if headers := ai.AttributionHeaders(&ai.Model{Provider: "anthropic"}, identity); headers != nil {
		t.Fatalf("headers = %v", headers)
	}

	// Session headers only apply to OpenCode providers/hosts.
	openCode := &ai.Model{Provider: "opencode", BaseURL: "https://opencode.ai/x"}
	session := ai.OpenCodeSessionHeaders(openCode, "sess-1")
	if len(session) != 1 || session["x-opencode-session"] != "sess-1" {
		t.Fatalf("session = %v", session)
	}
	// The client header is attribution, so an identity with attribution turned
	// off drops it while the session header stays.
	if client := ai.AttributionHeaders(openCode, identity); client["x-opencode-client"] != "pi" {
		t.Fatalf("opencode client header = %v", client)
	}
	if ai.OpenCodeSessionHeaders(openCode, "") != nil {
		t.Fatal("no session id")
	}
	if ai.OpenCodeSessionHeaders(&ai.Model{Provider: "anthropic", BaseURL: "https://opencode.ai"}, "s") == nil {
		t.Fatal("host must qualify")
	}
	if ai.OpenCodeSessionHeaders(&ai.Model{Provider: "anthropic", BaseURL: "https://api.anthropic.com"}, "s") != nil {
		t.Fatal("unrelated provider")
	}
	// With attribution off, only the session header remains; requests pass the
	// resolved identity and session id separately.
	off := &ai.ClientIdentity{UserAgent: "detailed", Version: Version, VersionSet: true, AttributionSet: true}
	if headers := ai.AttributionHeaders(openCode, off); headers != nil {
		t.Fatalf("attribution-off headers = %v", headers)
	}
	if session := ai.OpenCodeSessionHeaders(openCode, "sess-3"); session["x-opencode-session"] != "sess-3" {
		t.Fatalf("attribution-off session = %v", session)
	}

	if headers := ai.AttributionHeaders(&ai.Model{Provider: "anthropic"}, ClientIdentity()); headers != nil {
		t.Fatalf("headers = %v", headers)
	}
}

type memoryCredentials struct {
	entries  map[string]*ai.Credential
	listErr  error
	readErr  error
	modified []string
}

func (m *memoryCredentials) Read(ctx ctxpkg.Context, providerID string) (*ai.Credential, error) {
	if m.readErr != nil {
		return nil, m.readErr
	}
	return m.entries[providerID], nil
}

func (m *memoryCredentials) List(ctx ctxpkg.Context) ([]ai.CredentialInfo, error) {
	if m.listErr != nil {
		return nil, m.listErr
	}
	var out []ai.CredentialInfo
	for providerID, credential := range m.entries {
		out = append(out, ai.CredentialInfo{ProviderID: providerID, Type: credential.Type})
	}
	return out, nil
}

func (m *memoryCredentials) Modify(ctx ctxpkg.Context, providerID string, fn func(*ai.Credential) (*ai.Credential, error)) (*ai.Credential, error) {
	m.modified = append(m.modified, providerID)
	return fn(m.entries[providerID])
}

func (m *memoryCredentials) Delete(ctx ctxpkg.Context, providerID string) error {
	delete(m.entries, providerID)
	return nil
}

func TestRuntimeCredentials(t *testing.T) {
	ctx := ctxpkg.Background()
	store := &memoryCredentials{entries: map[string]*ai.Credential{
		"anthropic": {Type: ai.CredentialAPIKey, APIKey: &ai.ApiKeyCredential{Key: "stored"}},
	}}
	overlay := NewRuntimeCredentials(store)
	overlay.SetRuntimeAPIKey("openai", "runtime-key")
	if !overlay.HasRuntimeAPIKey("openai") || overlay.HasRuntimeAPIKey("anthropic") {
		t.Fatal("hasRuntimeApiKey")
	}

	// The override wins; otherwise the store answers.
	credential, err := overlay.Read(ctx, "openai")
	if err != nil || credential.APIKey.Key != "runtime-key" {
		t.Fatalf("credential = %+v err = %v", credential, err)
	}
	credential, err = overlay.Read(ctx, "anthropic")
	if err != nil || credential.APIKey.Key != "stored" {
		t.Fatalf("credential = %+v err = %v", credential, err)
	}
	if credential, err := overlay.Read(ctx, "missing"); err != nil || credential != nil {
		t.Fatalf("credential = %+v err = %v", credential, err)
	}

	// core/runtime-credentials.ts read: `override ? {...} : store.read(...)`, so an
	// empty runtime key defers to the stored credential.
	overlay.SetRuntimeAPIKey("anthropic", "")
	credential, err = overlay.Read(ctx, "anthropic")
	if err != nil || credential == nil || credential.APIKey.Key != "stored" {
		t.Fatalf("empty override credential = %+v err = %v, want stored", credential, err)
	}
	overlay.RemoveRuntimeAPIKey("anthropic")

	// List merges stored metadata with the overrides.
	entries, err := overlay.List(ctx)
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries = %+v err = %v", entries, err)
	}
	byProvider := map[string]ai.CredentialType{}
	for _, entry := range entries {
		byProvider[entry.ProviderID] = entry.Type
	}
	if byProvider["openai"] != ai.CredentialAPIKey || byProvider["anthropic"] != ai.CredentialAPIKey {
		t.Fatalf("entries = %+v", entries)
	}

	// Modify delegates; Delete drops the stored credential and the override.
	if _, err := overlay.Modify(ctx, "anthropic", func(current *ai.Credential) (*ai.Credential, error) { return current, nil }); err != nil {
		t.Fatal(err)
	}
	if len(store.modified) != 1 {
		t.Fatalf("modified = %v", store.modified)
	}
	if err := overlay.Delete(ctx, "openai"); err != nil {
		t.Fatal(err)
	}
	if overlay.HasRuntimeAPIKey("openai") {
		t.Fatal("override must be dropped")
	}

	// A cancelled context fails before touching the store.
	cancelled, cancel := ctxpkg.WithCancel(ctx)
	cancel()
	if _, err := overlay.Read(cancelled, "openai"); !errors.Is(err, ctxpkg.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if err := overlay.Delete(cancelled, "openai"); !errors.Is(err, ctxpkg.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if _, err := overlay.List(cancelled); !errors.Is(err, ctxpkg.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestTimings(t *testing.T) {
	// The explicit override works regardless of PI_TIMING at process startup.
	disabled := false
	SetTimingsEnabled(&disabled)
	t.Cleanup(func() { SetTimingsEnabled(nil) })
	ResetTimings(TimingMain)
	Time("startup", TimingMain)
	var buffer bytes.Buffer
	timingsMu.Lock()
	previousOutput := timingOut
	timingsMu.Unlock()
	t.Cleanup(func() { SetTimingsOutput(previousOutput) })
	SetTimingsOutput(&buffer)
	PrintTimings()
	if buffer.Len() != 0 {
		t.Fatalf("output = %q", buffer.String())
	}

	// Enabled: labels accumulate and print grouped.
	enabled := true
	SetTimingsEnabled(&enabled)
	clock := time.Unix(0, 0)
	originalNow := timingNow
	timingNow = func() time.Time { return clock }
	defer func() { timingNow = originalNow }()
	ResetTimings(TimingMain)

	Time("load-config", TimingMain)
	clock = clock.Add(120 * time.Millisecond)
	Time("load-models", TimingMain)
	clock = clock.Add(30 * time.Millisecond)

	buffer.Reset()
	PrintTimings()
	output := buffer.String()
	want := "\n--- Startup Timings: main ---\n" +
		"  load-config: 0ms\n" +
		"  load-models: 120ms\n" +
		"  TOTAL: 120ms\n" +
		strings.Repeat("-", len("Startup Timings: main")+8) + "\n\n"
	if output != want {
		t.Fatalf("output = %q, want %q", output, want)
	}

	// Resetting extensions without timing anything adds no group; main stays.
	ResetTimings(TimingExtensions)
	buffer.Reset()
	PrintTimings()
	if got := buffer.String(); got != want {
		t.Fatalf("output after empty extension namespace = %q, want only main %q", got, want)
	}

	SetTimingsEnabled(nil)
}

func TestAreExperimentalFeaturesEnabled(t *testing.T) {
	t.Setenv("PI_EXPERIMENTAL", "1")
	if !AreExperimentalFeaturesEnabled() {
		t.Fatal("PI_EXPERIMENTAL=1 must enable")
	}
	t.Setenv("PI_EXPERIMENTAL", "true")
	if AreExperimentalFeaturesEnabled() {
		t.Fatal("only 1 enables")
	}
	t.Setenv("PI_EXPERIMENTAL", "")
	if AreExperimentalFeaturesEnabled() {
		t.Fatal("unset is disabled")
	}
}

func TestIsTruthyEnvFlag(t *testing.T) {
	for _, value := range []string{"1", "true", "TRUE", "yes", "Yes"} {
		if !IsTruthyEnvFlag(value) {
			t.Errorf("%q must be truthy", value)
		}
	}
	// pi v1.5.2 (b4afdddf) main.ts isTruthyEnvFlag compares `value.toLowerCase()`.
	// `strings.ToLower` is Go's simple mapping, which differs from JavaScript for
	// U+0130 (İ) and the Greek final sigma, but no string containing either reaches
	// "true" or "yes", so the result agrees. `ai.JSLower` is the full-mapping
	// equivalent and is what a caller comparing identifiers should use.
	for _, value := range []string{"", "0", "false", "no", "on", "TRU\u0130", "YE\u0130", "TRU\u0131"} {
		if IsTruthyEnvFlag(value) {
			t.Errorf("%q must be falsy", value)
		}
	}
}

// pi v1.10.0 23b38e60d core/runtime-credentials.ts list builds one Map from
// the stored entries and then sets the overrides keys in insertion order, so
// new runtime keys appear in the order they were set.
func TestRuntimeCredentialsListPreservesOverrideOrder(t *testing.T) {
	overlay := NewRuntimeCredentials(&memoryCredentials{entries: map[string]*ai.Credential{}})
	const count = 12
	want := make([]string, 0, count)
	for index := range count {
		provider := fmt.Sprintf("runtime-%02d", index)
		overlay.SetRuntimeAPIKey(provider, "key-"+provider)
		want = append(want, provider)
	}
	entries, err := overlay.List(ctxpkg.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		got = append(got, entry.ProviderID)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("List providers = %v, want insertion order %v", got, want)
	}
}

// Runtime overrides are process-wide: ModelRuntime queues writes per provider
// but reads (GetAuth/GetAvailable) run on turn goroutines, so the map itself
// must be safe for concurrent use (M69).
func TestRuntimeCredentialsConcurrentOverrideAccess(t *testing.T) {
	ctx := ctxpkg.Background()
	overlay := NewRuntimeCredentials(&memoryCredentials{entries: map[string]*ai.Credential{}})
	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		for range 500 {
			overlay.SetRuntimeAPIKey("openai", "key")
			overlay.RemoveRuntimeAPIKey("openai")
		}
	}()
	go func() {
		defer wait.Done()
		for range 500 {
			_, _ = overlay.Read(ctx, "openai")
			_ = overlay.HasRuntimeAPIKey("openai")
			_, _ = overlay.List(ctx)
		}
	}()
	wait.Wait()
}
