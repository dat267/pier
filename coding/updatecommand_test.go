package coding

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// withVersion sets the running version for a test (the update compares against
// it) and restores it afterwards.
func withVersion(t *testing.T, version string) {
	t.Helper()
	previous := Version
	Version = version
	t.Cleanup(func() { Version = previous })
}

// updateServer serves a release: the latest-release document, the asset and its
// checksum, under the names release.yml attaches. Deleting an entry from
// assets removes it from the document too, which is how the missing-checksum case
// is built.
type updateServer struct {
	*httptest.Server

	mu         sync.Mutex
	assets     map[string][]byte
	hits       map[string]int
	userAgents map[string]string
}

func newUpdateServer(t *testing.T, tag string, payload []byte) *updateServer {
	t.Helper()
	return newUpdateServerFor(t, tag, payload, "pier-linux-amd64")
}

// newUpdateServerFor serves the release for a named asset, so a platform whose
// asset name differs (Windows appends .exe) can be exercised.
func newUpdateServerFor(t *testing.T, tag string, payload []byte, asset string) *updateServer {
	t.Helper()
	server := &updateServer{assets: map[string][]byte{}, hits: map[string]int{}, userAgents: map[string]string{}}
	sum := sha256.Sum256(payload)
	server.assets[asset] = payload
	server.assets[asset+".sha256"] = []byte(hex.EncodeToString(sum[:]) + "  " + asset + "\n")

	server.Server = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		server.mu.Lock()
		server.userAgents[request.URL.Path] = request.Header.Get("User-Agent")
		server.mu.Unlock()
		if request.URL.Path == "/releases/latest" {
			// GitHub answers with a redirect and the updater reads its Location, so the
			// release is found without an API call and without an asset listing.
			writer.Header().Set("Location", server.URL+"/releases/tag/"+tag)
			writer.WriteHeader(http.StatusFound)
			return
		}
		name := strings.TrimPrefix(request.URL.Path, "/releases/download/"+tag+"/")
		server.mu.Lock()
		body, ok := server.assets[name]
		if ok {
			server.hits[name]++
		}
		server.mu.Unlock()
		if !ok {
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = writer.Write(body)
	}))
	t.Cleanup(server.Close)
	return server
}

func (s *updateServer) assetHits(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[name]
}

func (s *updateServer) userAgent(path string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.userAgents[path]
}

func (s *updateServer) setAsset(name string, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.assets[name] = body
}

func (s *updateServer) deleteAsset(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.assets, name)
}

// Reference: pi v1.11.0 aaf8155f3 utils/tools-manager.ts. Release lookups
// and asset downloads from GitHub omit the pi.dev-only client token.
func TestUpdateRequestsUseGitHubUserAgent(t *testing.T) {
	withVersion(t, "1.0.0")
	server := newUpdateServer(t, "v1.1.0", []byte("new binary"))
	target := tempTarget(t)
	version, err := RunUpdate(context.Background(), UpdateOptions{
		RepoURL: server.URL, Client: server.Client(), Target: target, GOOS: "linux", GOARCH: "amd64",
	})
	if err != nil || version != "v1.1.0" {
		t.Fatalf("update = %q, %v", version, err)
	}
	want := piGitHubUserAgent("1.0.0")
	if got := server.userAgent("/releases/latest"); got != want {
		t.Fatalf("release lookup user agent = %q, want %q", got, want)
	}
	for _, path := range []string{"/releases/download/v1.1.0/pier-linux-amd64.sha256", "/releases/download/v1.1.0/pier-linux-amd64"} {
		if got := server.userAgent(path); got != want {
			t.Fatalf("%s user agent = %q, want %q", path, got, want)
		}
	}
}

// tempTarget is a binary to replace: it exists, and it is not this test binary.
func tempTarget(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pier")
	if err := os.WriteFile(path, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	return string(readFileBytes(t, path))
}

// readFileBytes reads a fixture a test needs as raw bytes, such as a persisted
// JSON payload it compares byte for byte.
func readFileBytes(t *testing.T, path string) []byte {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// onlyFileIn reports the single file in a directory, so a leftover download shows
// up as a failure instead of passing unnoticed.
func onlyFileIn(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("directory holds %v, want only the target", names)
	}
	return entries[0].Name()
}

func TestRunUpdateInstallsTheReleaseAsset(t *testing.T) {
	withVersion(t, "v0.0.1")
	payload := []byte("new binary\n")
	server := newUpdateServer(t, "v9.9.9", payload)
	target := tempTarget(t)

	version, err := RunUpdate(context.Background(), UpdateOptions{
		RepoURL: server.URL,
		Client:  server.Client(),
		Target:  target,
		GOOS:    "linux",
		GOARCH:  "amd64",
	})
	if err != nil {
		t.Fatal(err)
	}
	if version != "v9.9.9" {
		t.Fatalf("version = %q", version)
	}
	if got := readFile(t, target); got != string(payload) {
		t.Fatalf("target = %q", got)
	}
	// A release asset arrives without its executable bit, so the update sets it.
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v", info.Mode().Perm())
	}
	if name := onlyFileIn(t, filepath.Dir(target)); name != "pier" {
		t.Fatalf("leftover file %q", name)
	}
	if server.assetHits("pier-linux-amd64.sha256") != 1 {
		t.Fatalf("the checksum was not fetched: %d", server.assetHits("pier-linux-amd64.sha256"))
	}
}

// pi v1.10.0 23b38e60d packages/coding-agent/src/package-manager-cli.ts
// getSelfUpdatePlan calls getLatestPiRelease(VERSION, { retry: true }), so an
// explicit update retries transient release-lookup failures.
func TestRunUpdateRetriesTheReleaseLookup(t *testing.T) {
	withVersion(t, "v0.0.1")
	release := newUpdateServer(t, "v9.9.9", []byte("new binary\n"))
	var attempts atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/releases/latest" && attempts.Add(1) <= 2 {
			writer.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		release.Config.Handler.ServeHTTP(writer, request)
	}))
	defer server.Close()
	target := tempTarget(t)

	version, err := RunUpdate(context.Background(), UpdateOptions{
		RepoURL: server.URL,
		Client:  server.Client(),
		Target:  target,
		GOOS:    "linux",
		GOARCH:  "amd64",
	})
	if err != nil {
		t.Fatal(err)
	}
	if version != "v9.9.9" {
		t.Fatalf("version = %q", version)
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("release lookups = %d, want 3", got)
	}
}

// deadlineTransport records the request deadline and returns a redirect to a
// release without touching the network.
type deadlineTransport struct{ deadlines chan<- time.Time }

func (t deadlineTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if deadline, ok := request.Context().Deadline(); ok {
		t.deadlines <- deadline
	}
	return &http.Response{
		StatusCode: http.StatusFound,
		Header:     http.Header{"Location": []string{"https://github.com/dat267/pier/releases/tag/v9.9.9"}},
		Body:       io.NopCloser(strings.NewReader("")),
		Request:    request,
	}, nil
}

// D868: the explicit update uses a 30-second release lookup budget instead of
// the upstream 10-second version-check default, so a slow GitHub connection can
// recover within one command instead of failing after ten seconds.
func TestRunUpdateReleaseLookupUsesLongerTimeout(t *testing.T) {
	withVersion(t, "v9.9.9")
	deadlines := make(chan time.Time, 1)
	started := time.Now()

	version, err := RunUpdate(context.Background(), UpdateOptions{
		RepoURL: "https://example.invalid",
		Client:  &http.Client{Transport: deadlineTransport{deadlines: deadlines}},
		Target:  tempTarget(t),
		GOOS:    "linux",
		GOARCH:  "amd64",
	})
	if err != nil {
		t.Fatal(err)
	}
	if version != "" {
		t.Fatalf("version = %q, want no update", version)
	}
	deadline := <-deadlines
	remaining := deadline.Sub(started)
	if remaining < 25*time.Second || remaining > 31*time.Second {
		t.Fatalf("release lookup deadline after %v, want about 30s", remaining)
	}
}

func TestRunUpdateVerifiesTheChecksum(t *testing.T) {
	withVersion(t, "v0.0.1")
	server := newUpdateServer(t, "v9.9.9", []byte("new binary\n"))
	// The asset no longer matches the checksum published beside it.
	server.setAsset("pier-linux-amd64", []byte("tampered\n"))
	target := tempTarget(t)

	_, err := RunUpdate(context.Background(), UpdateOptions{
		RepoURL: server.URL,
		Client:  server.Client(),
		Target:  target,
		GOOS:    "linux",
		GOARCH:  "amd64",
	})
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v", err)
	}
	if got := readFile(t, target); got != "old binary" {
		t.Fatalf("a mismatched download replaced the target: %q", got)
	}
	if name := onlyFileIn(t, filepath.Dir(target)); name != "pier" {
		t.Fatalf("leftover file %q", name)
	}
}

func TestRunUpdateRefusesAnUnverifiableDownload(t *testing.T) {
	withVersion(t, "v0.0.1")
	server := newUpdateServer(t, "v9.9.9", []byte("new binary\n"))
	server.deleteAsset("pier-linux-amd64.sha256")
	target := tempTarget(t)

	_, err := RunUpdate(context.Background(), UpdateOptions{
		RepoURL: server.URL,
		Client:  server.Client(),
		Target:  target,
		GOOS:    "linux",
		GOARCH:  "amd64",
	})
	if err == nil || !strings.Contains(err.Error(), "has no pier-linux-amd64 asset") {
		t.Fatalf("err = %v", err)
	}
	if got := readFile(t, target); got != "old binary" {
		t.Fatalf("an unverifiable download replaced the target: %q", got)
	}
	if server.assetHits("pier-linux-amd64") != 0 {
		t.Fatal("the asset was downloaded before the checksum was checked")
	}
}

func TestRunUpdateNamesTheMissingPlatformAsset(t *testing.T) {
	withVersion(t, "v0.0.1")
	server := newUpdateServer(t, "v9.9.9", []byte("new binary\n"))
	target := tempTarget(t)

	_, err := RunUpdate(context.Background(), UpdateOptions{
		RepoURL: server.URL,
		Client:  server.Client(),
		Target:  target,
		GOOS:    "plan9",
		GOARCH:  "amd64",
	})
	if err == nil || !strings.Contains(err.Error(), "pier-plan9-amd64") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "v9.9.9") {
		t.Fatalf("the error does not name the release: %v", err)
	}
}

func TestRunUpdateReportsAReleaseWithNoReleases(t *testing.T) {
	withVersion(t, "v0.0.1")
	missing := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusNotFound)
	}))
	defer missing.Close()
	target := tempTarget(t)

	_, err := RunUpdate(context.Background(), UpdateOptions{
		RepoURL: missing.URL,
		Client:  missing.Client(),
		Target:  target,
		GOOS:    "linux",
		GOARCH:  "amd64",
	})
	if err == nil || !strings.Contains(err.Error(), "no releases") {
		t.Fatalf("err = %v", err)
	}
}

// A Windows self-update cannot overwrite the running image, so the fallback moves
// it aside first. The failing rename is injected, which is how this is exercised
// on a platform where the direct rename succeeds.
func TestRunUpdateFallsBackToQuarantine(t *testing.T) {
	withVersion(t, "v0.0.1")
	payload := []byte("new binary\n")
	server := newUpdateServer(t, "v9.9.9", payload)
	target := tempTarget(t)

	direct := true
	rename := func(oldpath, newpath string) error {
		if direct {
			direct = false
			return fmt.Errorf("simulated running image")
		}
		return os.Rename(oldpath, newpath)
	}
	version, err := RunUpdate(context.Background(), UpdateOptions{
		RepoURL: server.URL,
		Client:  server.Client(),
		Target:  target,
		GOOS:    "linux",
		GOARCH:  "amd64",
		rename:  rename,
	})
	if err != nil {
		t.Fatal(err)
	}
	if version != "v9.9.9" {
		t.Fatalf("version = %q", version)
	}
	if got := readFile(t, target); got != string(payload) {
		t.Fatalf("target = %q", got)
	}
	if _, err := os.Stat(target + updateQuarantineSuffix); !os.IsNotExist(err) {
		t.Fatalf("the sidelined binary was not cleared: %v", err)
	}
}

func TestRunUpdateSkipsWhenAlreadyCurrent(t *testing.T) {
	withVersion(t, "v9.9.9")
	server := newUpdateServer(t, "v9.9.9", []byte("new binary\n"))
	target := tempTarget(t)

	version, err := RunUpdate(context.Background(), UpdateOptions{
		RepoURL: server.URL,
		Client:  server.Client(),
		Target:  target,
		GOOS:    "linux",
		GOARCH:  "amd64",
	})
	if err != nil || version != "" {
		t.Fatalf("version = %q err = %v", version, err)
	}
	if got := readFile(t, target); got != "old binary" {
		t.Fatalf("target = %q", got)
	}
	if server.assetHits("pier-linux-amd64") != 0 {
		t.Fatal("the asset was downloaded although the version was current")
	}
}

// A build whose version cannot be ordered (a commit hash) is still updatable:
// `pier update` is explicit, unlike the startup check.
func TestRunUpdateInstallsOverAnUnorderedVersion(t *testing.T) {
	withVersion(t, "87bc513")
	payload := []byte("new binary\n")
	server := newUpdateServer(t, "v9.9.9", payload)
	target := tempTarget(t)

	version, err := RunUpdate(context.Background(), UpdateOptions{
		RepoURL: server.URL,
		Client:  server.Client(),
		Target:  target,
		GOOS:    "linux",
		GOARCH:  "amd64",
	})
	if err != nil || version != "v9.9.9" {
		t.Fatalf("version = %q err = %v", version, err)
	}
	if got := readFile(t, target); got != string(payload) {
		t.Fatalf("target = %q", got)
	}
}

func TestRunUpdateCommandParsing(t *testing.T) {
	withVersion(t, "v0.0.1")
	payload := []byte("new binary\n")
	server := newUpdateServer(t, "v9.9.9", payload)
	target := tempTarget(t)
	options := UpdateOptions{RepoURL: server.URL, Client: server.Client(), Target: target, GOOS: "linux", GOARCH: "amd64"}

	// The prompt is not an update.
	var stdout, stderr strings.Builder
	if handled, code := runUpdateCommand("pier", []string{"--help"}, &stdout, &stderr, options); handled || code != 0 {
		t.Fatalf("handled = %v code = %d", handled, code)
	}
	// Its own help names the command and changes nothing.
	stdout.Reset()
	if handled, code := runUpdateCommand("pier", []string{"update", "--help"}, &stdout, &stderr, options); !handled || code != 0 {
		t.Fatalf("handled = %v code = %d", handled, code)
	}
	if !strings.Contains(stdout.String(), "pier update") {
		t.Fatalf("help = %q", stdout.String())
	}
	if got := readFile(t, target); got != "old binary" {
		t.Fatalf("--help replaced the binary: %q", got)
	}
	// An argument the command does not take is a usage error, not an update: a
	// mistaken --check or -n must never replace the running binary (D609).
	for _, extra := range []string{"junk", "--bogus", "-n", "--check"} {
		stdout.Reset()
		stderr.Reset()
		handled, code := runUpdateCommand("pier", []string{"update", extra}, &stdout, &stderr, options)
		if !handled || code != 1 {
			t.Fatalf("%q: handled = %v code = %d", extra, handled, code)
		}
		if want := "Error: pier update takes no arguments\n"; stderr.String() != want {
			t.Fatalf("%q: stderr = %q, want %q", extra, stderr.String(), want)
		}
		if stdout.Len() != 0 {
			t.Fatalf("%q: stdout = %q", extra, stdout.String())
		}
		if got := readFile(t, target); got != "old binary" {
			t.Fatalf("%q replaced the binary: %q", extra, got)
		}
	}
	// A successful update reports the version and names the restart.
	stdout.Reset()
	if handled, code := runUpdateCommand("pier", []string{"update"}, &stdout, &stderr, options); !handled || code != 0 {
		t.Fatalf("handled = %v code = %d stderr = %s", handled, code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "updated to v9.9.9") || !strings.Contains(stdout.String(), "restart pier") {
		t.Fatalf("output = %q", stdout.String())
	}
	// Running it again against the same target is a no-op that says so.
	withVersion(t, "v9.9.9")
	stdout.Reset()
	if handled, code := runUpdateCommand("pier", []string{"update"}, &stdout, &stderr, options); !handled || code != 0 {
		t.Fatalf("handled = %v code = %d", handled, code)
	}
	if !strings.Contains(stdout.String(), "already up to date") {
		t.Fatalf("output = %q", stdout.String())
	}
}

func TestRunUpdateCommandReportsFailures(t *testing.T) {
	withVersion(t, "v0.0.1")
	server := newUpdateServer(t, "v9.9.9", []byte("new binary\n"))
	server.deleteAsset("pier-linux-amd64.sha256")
	target := tempTarget(t)
	var stdout, stderr strings.Builder

	handled, code := runUpdateCommand("pier", []string{"update"}, &stdout, &stderr, UpdateOptions{
		RepoURL: server.URL, Client: server.Client(), Target: target, GOOS: "linux", GOARCH: "amd64",
	})
	if !handled || code != 1 {
		t.Fatalf("handled = %v code = %d", handled, code)
	}
	if want := "Error: release v9.9.9 has no pier-linux-amd64 asset\n"; stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
	if got := readFile(t, target); got != "old binary" {
		t.Fatalf("target = %q", got)
	}
}

// A Windows release names its asset with the .exe suffix, which updateAssetName
// does not produce, so the updater has to try the suffix as well. The release
// workflow builds pier-windows-amd64.exe, so this is the path Windows takes.
func TestRunUpdateFindsTheWindowsExeAsset(t *testing.T) {
	withVersion(t, "v0.0.1")
	payload := []byte("MZ new binary\n")
	server := newUpdateServerFor(t, "v9.9.9", payload, "pier-windows-amd64.exe")
	target := tempTarget(t)

	version, err := RunUpdate(context.Background(), UpdateOptions{
		RepoURL: server.URL,
		Client:  server.Client(),
		Target:  target,
		GOOS:    "windows",
		GOARCH:  "amd64",
	})
	if err != nil || version != "v9.9.9" {
		t.Fatalf("version = %q err = %v", version, err)
	}
	if got := readFile(t, target); got != string(payload) {
		t.Fatalf("target = %q", got)
	}
	if server.assetHits("pier-windows-amd64.exe") != 1 {
		t.Fatal("the .exe asset was not fetched")
	}
}

// The release workflow appends .exe on Windows (release.yml), so that name is
// the expected asset and is tried first; the bare name stays as a fallback.
func TestUpdateAssetCandidatesTryTheExpectedNameFirst(t *testing.T) {
	if got, want := updateAssetCandidates("windows", "amd64"), []string{"pier-windows-amd64.exe", "pier-windows-amd64"}; !slices.Equal(got, want) {
		t.Fatalf("windows candidates = %v, want %v", got, want)
	}
	if got, want := updateAssetCandidates("linux", "arm64"), []string{"pier-linux-arm64"}; !slices.Equal(got, want) {
		t.Fatalf("linux candidates = %v, want %v", got, want)
	}
}

// A platform with no build reports the expected asset name, the .exe one on
// Windows.
func TestRunUpdateNamesTheExpectedWindowsAsset(t *testing.T) {
	withVersion(t, "v0.0.1")
	server := newUpdateServer(t, "v9.9.9", []byte("new binary\n"))
	target := tempTarget(t)
	_, err := RunUpdate(context.Background(), UpdateOptions{
		RepoURL: server.URL,
		Client:  server.Client(),
		Target:  target,
		GOOS:    "windows",
		GOARCH:  "amd64",
	})
	if err == nil || !strings.Contains(err.Error(), "pier-windows-amd64.exe") {
		t.Fatalf("err = %v, want the expected .exe asset name", err)
	}
}

// A release download is bounded: the checksum is verified only after the whole
// asset is written, so a broken or hostile endpoint must not fill the disk.
func TestRunUpdateBoundsTheDownload(t *testing.T) {
	withVersion(t, "v0.0.1")
	previous := maxUpdateAssetBytes
	maxUpdateAssetBytes = 1 << 20
	t.Cleanup(func() { maxUpdateAssetBytes = previous })
	payload := make([]byte, maxUpdateAssetBytes+1)
	server := newUpdateServer(t, "v9.9.9", payload)
	target := tempTarget(t)
	_, err := RunUpdate(context.Background(), UpdateOptions{
		RepoURL: server.URL,
		Client:  server.Client(),
		Target:  target,
		GOOS:    "linux",
		GOARCH:  "amd64",
	})
	if err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("err = %v, want the asset size limit", err)
	}
	if got := readFile(t, target); got != "old binary" {
		t.Fatalf("target = %q; the oversized download must not replace it", got)
	}
}
