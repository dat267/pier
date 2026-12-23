package coding

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Round 104 tests: management HTTP retry, the HTTP dispatcher helpers, the user
// agent, and the version check with its semver comparison.

// pi v1.4.0 utils/version-check.ts uses npm semver: core components cannot
// exceed MAX_SAFE_INTEGER, versions are bounded to 256 characters, and large
// numeric prereleases retain JavaScript numeric comparison semantics.
func TestComparePackageVersionsMatchesSemverNumericBounds(t *testing.T) {
	for _, tt := range []struct {
		left, right string
		want        int
		valid       bool
	}{
		{"9007199254740992.0.0", "1.0.0", 0, false},
		{"1.0.0-a" + strings.Repeat("x", 250), "1.0.0", 0, false},
		{"1.0.0-9999999999999999999", "1.0.0-1000000000000000000001", -1, true},
		{"1.0.0-99999999999999999999", "1.0.0-100000000000000000000", 0, true},
	} {
		got, ok := ComparePackageVersions(tt.left, tt.right)
		if got != tt.want || ok != tt.valid {
			t.Errorf("compare(%q,%q)=%d,%v; want %d,%v", tt.left, tt.right, got, ok, tt.want, tt.valid)
		}
	}
}

func TestFetchWithRetryStatus(t *testing.T) {
	var attempts atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		count := attempts.Add(1)
		if count < 3 {
			writer.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte("ok"))
	}))
	defer server.Close()

	request, _ := http.NewRequest(http.MethodGet, server.URL, nil)
	retries := 2
	response, err := FetchWithRetry(context.Background(), request, server.Client(), FetchRetryOptions{MaxRetries: &retries})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || attempts.Load() != 3 {
		t.Fatalf("status = %d attempts = %d", response.StatusCode, attempts.Load())
	}
	_ = response.Body.Close()

	// Without retries the transient status is returned as-is.
	attempts.Store(0)
	noRetries := 0
	response, err = FetchWithRetry(context.Background(), request, server.Client(), FetchRetryOptions{MaxRetries: &noRetries})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusServiceUnavailable || attempts.Load() != 1 {
		t.Fatalf("status = %d attempts = %d", response.StatusCode, attempts.Load())
	}
	_ = response.Body.Close()

	// A non-retryable status is returned immediately.
	attempts.Store(0)
	notFound := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		attempts.Add(1)
		writer.WriteHeader(http.StatusNotFound)
	}))
	defer notFound.Close()
	request, _ = http.NewRequest(http.MethodGet, notFound.URL, nil)
	response, err = FetchWithRetry(context.Background(), request, notFound.Client(), FetchRetryOptions{MaxRetries: &retries})
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusNotFound || attempts.Load() != 1 {
		t.Fatalf("status = %d attempts = %d", response.StatusCode, attempts.Load())
	}
	_ = response.Body.Close()

	// retryOnStatus=false returns the transient status once.
	attempts.Store(0)
	request, _ = http.NewRequest(http.MethodGet, server.URL, nil)
	noStatus := false
	response, err = FetchWithRetry(context.Background(), request, server.Client(), FetchRetryOptions{
		MaxRetries: &retries, RetryOnStatus: &noStatus,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable || attempts.Load() != 1 {
		t.Fatalf("retryOnStatus=false status = %d attempts = %d, want 503 once", response.StatusCode, attempts.Load())
	}
}

func TestFetchWithRetryTransport(t *testing.T) {
	// A transport failure retries, then succeeds.
	var attempts atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if attempts.Add(1) == 1 {
			// Close the connection without a response.
			hijacker, ok := writer.(http.Hijacker)
			if ok {
				connection, _, err := hijacker.Hijack()
				if err == nil {
					_ = connection.Close()
					return
				}
			}
		}
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	request, _ := http.NewRequest(http.MethodGet, server.URL, nil)
	retries := 2
	response, err := FetchWithRetry(context.Background(), request, server.Client(), FetchRetryOptions{MaxRetries: &retries})
	if err != nil || response.StatusCode != http.StatusOK || attempts.Load() != 2 {
		t.Fatalf("response = %+v err = %v attempts = %d", response, err, attempts.Load())
	}
	_ = response.Body.Close()

	// An unreachable server fails after the retries.
	request, _ = http.NewRequest(http.MethodGet, "http://127.0.0.1:1/", nil)
	noRetries := 0
	if _, err := FetchWithRetry(context.Background(), request, http.DefaultClient, FetchRetryOptions{MaxRetries: &noRetries}); err == nil {
		t.Fatal("connection failure must error")
	}
}

func TestFetchWithRetryCancellationAndTimeouts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		// Slower than every budget below; ends early once the client gives up.
		select {
		case <-request.Context().Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	// A cancelled context is terminal and never retried.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request, _ := http.NewRequest(http.MethodGet, server.URL, nil)
	retries := 3
	start := time.Now()
	if _, err := FetchWithRetry(ctx, request, server.Client(), FetchRetryOptions{MaxRetries: &retries}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	// The regression here is a cancellation that never lands, not one that lands
	// after a scheduling hiccup: 100ms flaked under -race on CI.
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("cancel was not immediate: %v", elapsed)
	}

	// The overall timeout is terminal.
	timeout := int64(50)
	if _, err := FetchWithRetry(context.Background(), request, server.Client(), FetchRetryOptions{
		MaxRetries: &retries, TimeoutMS: &timeout,
	}); err == nil {
		t.Fatal("overall timeout must error")
	}

	// A per-attempt timeout is retried with a fresh budget, then surfaces.
	attempt := int64(20)
	var attempts atomic.Int64
	attemptServer := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		attempts.Add(1)
		// Slower than every budget below; ends early once the client gives up.
		select {
		case <-request.Context().Done():
			return
		case <-time.After(150 * time.Millisecond):
		}
		writer.WriteHeader(http.StatusOK)
	}))
	defer attemptServer.Close()
	attemptRequest, _ := http.NewRequest(http.MethodGet, attemptServer.URL, nil)
	start = time.Now()
	if _, err := FetchWithRetry(context.Background(), attemptRequest, attemptServer.Client(), FetchRetryOptions{
		MaxRetries: &retries, AttemptTimeoutMS: &attempt,
	}); err == nil {
		t.Fatal("attempt timeout must surface after retries")
	}
	if attempts.Load() < 2 {
		t.Fatalf("attempt timeout must retry: %d attempts", attempts.Load())
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("attempt retries took %v", elapsed)
	}
}

func TestHTTPDispatcherHelpers(t *testing.T) {
	cases := []struct {
		input    any
		expected int64
		ok       bool
	}{
		{"disabled", 0, true},
		{"  DISABLED ", 0, true},
		// String.trim removes U+FEFF but not U+0085.
		{"\uFEFFdisabled", 0, true},
		{"\u0085disabled", 0, false},
		{"", 0, false},
		{"30000", 30000, true},
		{"1500.9", 1500, true},
		{"nope", 0, false},
		{float64(-1), 0, false},
		{float64(0), 0, true},
		{int64(60000), 60000, true},
		{true, 0, false},
	}
	for _, testCase := range cases {
		value, ok := ParseHTTPIdleTimeoutMS(testCase.input)
		if ok != testCase.ok || (ok && value != testCase.expected) {
			t.Errorf("ParseHTTPIdleTimeoutMS(%v) = %d, %v", testCase.input, value, ok)
		}
	}
	if got := FormatHTTPIdleTimeoutMS(30_000); got != "30 sec" {
		t.Fatalf("label = %q", got)
	}
	if got := FormatHTTPIdleTimeoutMS(0); got != "disabled" {
		t.Fatalf("label = %q", got)
	}
	if got := FormatHTTPIdleTimeoutMS(45_000); got != "45 sec" {
		t.Fatalf("label = %q", got)
	}
	// pi v1.5.2 core/http-dispatcher.ts formatHttpIdleTimeoutMs formats a value
	// outside the choices as `${timeoutMs / 1000} sec`, so a fractional value
	// keeps its fraction.
	if got := FormatHTTPIdleTimeoutMS(1_500); got != "1.5 sec" {
		t.Fatalf("fractional label = %q", got)
	}
	wantChoices := []HTTPIdleTimeoutChoice{
		{Label: "30 sec", TimeoutMS: 30_000},
		{Label: "1 min", TimeoutMS: 60_000},
		{Label: "2 min", TimeoutMS: 120_000},
		{Label: "5 min", TimeoutMS: 300_000},
		{Label: "disabled", TimeoutMS: 0},
	}
	if !slices.Equal(HTTPIdleTimeoutChoices, wantChoices) {
		t.Fatalf("choices = %+v, want %+v", HTTPIdleTimeoutChoices, wantChoices)
	}

	// Proxy settings only fill unset variables.
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
	if err := os.Unsetenv("HTTP_PROXY"); err != nil {
		t.Fatal(err)
	}
	if err := os.Unsetenv("HTTPS_PROXY"); err != nil {
		t.Fatal(err)
	}
	ApplyHTTPProxySettings("http://proxy.example.com:8080")
	if os.Getenv("HTTP_PROXY") != "http://proxy.example.com:8080" || os.Getenv("HTTPS_PROXY") != "http://proxy.example.com:8080" {
		t.Fatalf("proxy env = %q %q", os.Getenv("HTTP_PROXY"), os.Getenv("HTTPS_PROXY"))
	}
	ApplyHTTPProxySettings("http://other.example.com")
	if os.Getenv("HTTP_PROXY") != "http://proxy.example.com:8080" {
		t.Fatalf("proxy must not be overwritten: %q", os.Getenv("HTTP_PROXY"))
	}
	if err := os.Unsetenv("HTTP_PROXY"); err != nil {
		t.Fatal(err)
	}
	if err := os.Unsetenv("HTTPS_PROXY"); err != nil {
		t.Fatal(err)
	}
	ApplyHTTPProxySettings("   ")
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY"} {
		if value, present := os.LookupEnv(name); present {
			t.Fatalf("%s = %q after blank proxy setting, want unset", name, value)
		}
	}
}

// Pi v1.4.0 at 4a080252 utils/pi-user-agent.ts delegates to
// ai/utils/identity.ts. Keep management requests on the same detailed Go
// runtime format as provider calls. pi v1.11.0 aaf8155f3 appends the
// pi-coding-agent client token used for pi.dev requests.
func TestPiUserAgent(t *testing.T) {
	agent := PiUserAgent("1.2.3")
	goVersion := strings.TrimPrefix(runtime.Version(), "go")
	want := fmt.Sprintf("pi/1.2.3 (%s; go/%s; %s) pi-coding-agent", runtime.GOOS, goVersion, runtime.GOARCH)
	if agent != want {
		t.Fatalf("agent = %q, want %q", agent, want)
	}
}

// Upstream getPiUserAgent always passes a defined version property, so empty
// remains distinct from an omitted identity version.
func TestPiUserAgentPreservesExplicitEmptyVersion(t *testing.T) {
	goVersion := strings.TrimPrefix(runtime.Version(), "go")
	want := fmt.Sprintf("pi/ (%s; go/%s; %s) pi-coding-agent", runtime.GOOS, goVersion, runtime.GOARCH)
	if got := PiUserAgent(""); got != want {
		t.Fatalf("agent = %q, want %q", got, want)
	}
}

// Reference: pi v1.11.0 aaf8155f3 utils/tools-manager.ts. GitHub release
// requests get pi's version and platform without the pi.dev-only client token.
func TestGitHubReleaseUserAgentOmitsClientToken(t *testing.T) {
	goVersion := strings.TrimPrefix(runtime.Version(), "go")
	want := fmt.Sprintf("pi/1.0.0 (%s; go/%s; %s)", runtime.GOOS, goVersion, runtime.GOARCH)
	if got := piGitHubUserAgent("1.0.0"); got != want {
		t.Fatalf("GitHub user agent = %q, want %q", got, want)
	}
}

func TestSemverComparison(t *testing.T) {
	cases := []struct {
		left, right string
		expected    int
		ok          bool
	}{
		{"1.2.3", "1.2.3", 0, true},
		{"1.2.4", "1.2.3", 1, true},
		{"1.3.0", "1.2.9", 1, true},
		{"2.0.0", "1.9.9", 1, true},
		{"1.2.3", "1.2.4", -1, true},
		{"1.0.0-alpha", "1.0.0", -1, true},
		{"1.0.0", "1.0.0-alpha", 1, true},
		{"1.0.0-alpha", "1.0.0-alpha.1", -1, true},
		{"1.0.0-alpha.1", "1.0.0-alpha.beta", -1, true},
		{"1.0.0-beta.2", "1.0.0-beta.11", -1, true},
		{"1.0.0-rc.1", "1.0.0-beta.11", 1, true},
		{"1.0.0+build.1", "1.0.0+build.2", 0, true},
		{"v1.2.3", "1.2.3", 0, true},
		{"1.2", "1.2.0", 0, false},
		{"1.2.3.4", "1.2.3", 0, false},
		{"01.2.3", "1.2.3", 0, false},
		{"1.0.0-01", "1.0.0-1", 0, false},
		{"1.0.0-", "1.0.0", 0, false},
		{"1.0.0+", "1.0.0", 0, false},
		{"not-a-version", "1.0.0", 0, false},
	}
	for _, testCase := range cases {
		comparison, ok := ComparePackageVersions(testCase.left, testCase.right)
		if ok != testCase.ok || (ok && comparison != testCase.expected) {
			t.Errorf("ComparePackageVersions(%q, %q) = %d, %v; want %d, %v",
				testCase.left, testCase.right, comparison, ok, testCase.expected, testCase.ok)
		}
	}

	if !IsNewerPackageVersion("1.2.4", "1.2.3") {
		t.Fatal("1.2.4 must be newer")
	}
	if IsNewerPackageVersion("1.2.3", "1.2.3") {
		t.Fatal("equal is not newer")
	}
	// Invalid versions fall back to a raw string comparison.
	if !IsNewerPackageVersion("nightly-2", "nightly-1") {
		t.Fatal("raw comparison")
	}
}

func TestPortReleaseCheck(t *testing.T) {
	var location atomic.Value
	location.Store("https://github.com/dat267/pier/releases/tag/v1.2.4")
	var mu sync.Mutex
	seenAgent := ""
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		mu.Lock()
		seenAgent = request.Header.Get("User-Agent")
		mu.Unlock()
		writer.Header().Set("Location", location.Load().(string))
		writer.WriteHeader(http.StatusFound)
	}))
	defer server.Close()

	// The newest release comes from the /releases/latest redirect, not the REST API:
	// an unauthenticated API client gets 60 requests an hour per IP and then a 403,
	// and a mobile IP shares that budget with everyone behind it.
	release, err := getLatestPortReleaseFrom(context.Background(), server.URL, "1.0.0", server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if release == nil || release.Version != "v1.2.4" {
		t.Fatalf("release = %+v", release)
	}
	if release.URL != "https://github.com/dat267/pier/releases/tag/v1.2.4" {
		t.Fatalf("release URL = %q", release.URL)
	}
	mu.Lock()
	agent := seenAgent
	mu.Unlock()
	if agent != piGitHubUserAgent("1.0.0") || strings.HasSuffix(agent, "pi-coding-agent") {
		t.Fatalf("user agent = %q", agent)
	}

	// Only a strictly newer version is a newer release.
	if !IsNewerPackageVersion("v1.2.4", "1.0.0") {
		t.Fatal("v1.2.4 must be newer than 1.0.0")
	}
	if IsNewerPackageVersion("v0.0.0-20260924070254-653430a6a54c", "0.0.0") {
		t.Fatal("a pseudo-version of 0.0.0 must not look newer than 0.0.0")
	}
	if release := checkForLatestPortReleaseFrom(context.Background(), server.URL, "1.2.4", server.Client()); release != nil {
		t.Fatalf("equal versions must not notify: %+v", release)
	}
	if release := checkForLatestPortReleaseFrom(context.Background(), server.URL, "1.0.0", server.Client()); release == nil {
		t.Fatal("1.0.0 < v1.2.4 must notify")
	}
	if release := checkForLatestPortReleaseFrom(context.Background(), server.URL, "v1.2.3", server.Client()); release == nil {
		t.Fatal("a release build behind the tag must notify")
	}
	// A build that cannot be ordered stays silent: the commit hash `just install`
	// stamps and the unstamped 0.0.0 default.
	for _, current := range []string{"87bc513", "87bc513-dirty", "0.0.0", "", "not-a-version"} {
		if release := checkForLatestPortReleaseFrom(context.Background(), server.URL, current, server.Client()); release != nil {
			t.Fatalf("current %q must not notify: %+v", current, release)
		}
	}

	// A Location that names no tag, an empty one, and a response that redirects
	// nowhere all yield nothing.
	for _, value := range []string{"https://github.com/dat267/pier/releases", "https://github.com/dat267/pier/releases/tag/", "", "not-a-tag"} {
		location.Store(value)
		release, err := getLatestPortReleaseFrom(context.Background(), server.URL, "1.0.0", server.Client())
		if err != nil || release != nil {
			t.Fatalf("location %q: release = %+v err = %v", value, release, err)
		}
	}
	location.Store("https://github.com/dat267/pier/releases/tag/v1.2.4")

	// A plain answer (no redirect) and a repository with no releases both yield
	// nothing, and neither is an error.
	for _, status := range []int{http.StatusOK, http.StatusNotFound} {
		plain := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			writer.WriteHeader(status)
			_, _ = writer.Write([]byte("no release here"))
		}))
		release, err := getLatestPortReleaseFrom(context.Background(), plain.URL, "1.0.0", plain.Client())
		plain.Close()
		if err != nil || release != nil {
			t.Fatalf("status %d: release = %+v err = %v", status, release, err)
		}
	}
}

// Pinned utils/version-check.ts calls getLatestPiRelease without retry by
// default; its version-check test asserts automatic checks make one request.
func TestAutomaticPortReleaseCheckDoesNotRetry(t *testing.T) {
	var attempts atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		attempts.Add(1)
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()

	if release := checkForLatestPortReleaseFrom(context.Background(), server.URL, "1.0.0", server.Client()); release != nil {
		t.Fatalf("release = %+v", release)
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("automatic version check made %d requests, want 1", got)
	}
}

// Reference: pi v1.4.0 core/http-dispatcher.ts parses strings with Number(),
// rejects nonfinite numbers and floors the resulting nonnegative value.
func TestHTTPIdleTimeoutUsesJavaScriptNumberParsing(t *testing.T) {
	for _, tc := range []struct {
		input any
		want  int64
		valid bool
	}{
		{"30000ms", 0, false}, {"1 2", 0, false}, {"0x10", 16, true}, {"0b10", 2, true}, {"0o10", 8, true},
		{"1e308", int64(^uint64(0) >> 1), true},
		{"+30000", 30000, true}, {".5", 0, true}, {"NaN", 0, false}, {"Infinity", 0, false},
		{math.NaN(), 0, false}, {math.Inf(1), 0, false}, {math.Inf(-1), 0, false},
	} {
		got, valid := ParseHTTPIdleTimeoutMS(tc.input)
		if valid != tc.valid || valid && got != tc.want {
			t.Errorf("ParseHTTPIdleTimeoutMS(%v)=(%d,%v), want (%d,%v)", tc.input, got, valid, tc.want, tc.valid)
		}
	}
}

// M200: a git-describe build carries commits after its base tag. Semver reads
// the distance suffix as a prerelease, so comparing the raw strings makes the
// base release look newer and lets `pier update` downgrade an ahead build.
func TestGitDescribeBuildIsNotOlderThanItsBaseTag(t *testing.T) {
	current := "v0.0.44-34-g6f42eea9"
	if IsNewerPackageVersion("v0.0.44", current) {
		t.Fatal("the base tag must not look newer than a build ahead of it")
	}
	if !IsNewerPackageVersion("v0.0.45", current) {
		t.Fatal("a later tag must still be newer")
	}
	if IsNewerPackageVersion("v0.0.43", current) {
		t.Fatal("an earlier tag must not be newer")
	}
	if IsNewerPackageVersion("v0.0.44", "v0.0.44-0-g6f42eea9") {
		t.Fatal("a zero-distance describe at the tag must not notify")
	}
	if !IsNewerPackageVersion("v0.0.44", "v0.0.43-10-g6f42eea9") {
		t.Fatal("a build based on an older tag must notify")
	}
	if !IsNewerPackageVersion("v1.2.4", "v1.2.3") {
		t.Fatal("ordinary semver comparison changed")
	}
}

// pi v1.5.2 (b4afdddf), core/http-dispatcher.ts applyHttpProxySettings fills
// with `process.env.HTTP_PROXY ??= proxy`, so a variable that is present but
// empty keeps its empty value. Go's os.Getenv cannot tell that from an absent
// variable, which made the port overwrite an explicit empty HTTP_PROXY.
func TestApplyHTTPProxySettingsKeepsPresentEmptyVariables(t *testing.T) {
	t.Setenv("HTTP_PROXY", "")
	previous, had := os.LookupEnv("HTTPS_PROXY")
	defer func() {
		if had {
			_ = os.Setenv("HTTPS_PROXY", previous)
			return
		}
		_ = os.Unsetenv("HTTPS_PROXY")
	}()
	_ = os.Unsetenv("HTTPS_PROXY")

	ApplyHTTPProxySettings("http://proxy.example.com:8080")
	if value, present := os.LookupEnv("HTTP_PROXY"); !present || value != "" {
		t.Fatalf("HTTP_PROXY = %q (present %v), want the present empty value kept", value, present)
	}
	if got := os.Getenv("HTTPS_PROXY"); got != "http://proxy.example.com:8080" {
		t.Fatalf("HTTPS_PROXY = %q, want the configured proxy", got)
	}
}

// ai/utils/node-http-proxy.ts getProxyEnv reads the lowercase variable before
// the uppercase one, so a user's http_proxy beats the configured setting that
// applyHttpProxySettings writes into HTTP_PROXY. Go's resolver prefers the
// uppercase name, so the port must not write HTTP_PROXY over a lowercase value.
func TestApplyHTTPProxySettingsKeepsLowercaseEnvironment(t *testing.T) {
	t.Setenv("http_proxy", "http://env.example.com:3128")
	t.Setenv("https_proxy", "http://env.example.com:3128")
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY"} {
		previous, had := os.LookupEnv(name)
		_ = os.Unsetenv(name)
		defer func() {
			if had {
				_ = os.Setenv(name, previous)
			}
		}()
	}

	ApplyHTTPProxySettings("http://settings.example.com:8080")
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY"} {
		if value, present := os.LookupEnv(name); present {
			t.Fatalf("%s = %q, want the lowercase environment left in charge", name, value)
		}
	}
}

// D374: upstream f9a26365 packages/coding-agent/src/utils/version-check.ts
// compares package versions. Our justfile instead stamps git describe --dirty:
// at an exact tag Git emits <tag>-dirty, without a distance/hash suffix.
func TestDirtyTaggedBuildDoesNotOfferItsOwnRelease(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", PortRepositoryURL+"/releases/tag/v0.0.44")
		w.WriteHeader(http.StatusFound)
	}))
	defer server.Close()

	for _, current := range []string{"v0.0.44-dirty", "v0.0.44-35-g0c355b20-dirty", "v0.0.44"} {
		if got := checkForLatestPortReleaseFrom(context.Background(), server.URL, current, server.Client()); got != nil {
			t.Errorf("build %q offered its own release: %+v", current, got)
		}
		if IsNewerPackageVersion("v0.0.44", current) {
			t.Errorf("explicit updater would downgrade build %q", current)
		}
	}
	for _, current := range []string{"v0.0.43-dirty", "v0.0.44-rc.1-dirty", "v0.0.43"} {
		if got := checkForLatestPortReleaseFrom(context.Background(), server.URL, current, server.Client()); got == nil {
			t.Errorf("build %q must still offer the newer release", current)
		}
	}
}

// Reference: pi v1.10.0 (23b38e60d) core/http-dispatcher.ts
// applyHttpProxySettings uses String.prototype.trim. Go's strings.TrimSpace
// trims U+0085 and leaves U+FEFF, so it dropped a NEL-only proxy and kept a BOM
// on a valid URL, which then failed as an invalid proxy.
func TestApplyHTTPProxySettingsTrimsLikeJavaScript(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"bom", "\uFEFFhttp://proxy.example.com:8080", "http://proxy.example.com:8080"},
		{"nel", "\u0085", "\u0085"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
				t.Setenv(name, "")
				_ = os.Unsetenv(name)
			}
			ApplyHTTPProxySettings(tc.input)
			for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY"} {
				value, present := os.LookupEnv(name)
				if !present || value != tc.want {
					t.Fatalf("%s = %q (present %v), want %q", name, value, present, tc.want)
				}
			}
		})
	}
}
