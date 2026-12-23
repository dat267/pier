package coding

import (
	"context"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/dat267/pier/ai"
)

// Port of utils/version-check.ts, including the semver `valid`/`compare`
// subset the release check needs (the Go port has no semver dependency).

// PortRepositoryURL is this module's repository: releases live under it, and
// `pier update` builds its asset URLs from it.
const PortRepositoryURL = "https://github.com/dat267/pier"

// PortReleaseURL is where the newest release is announced: GitHub's
// /releases/latest redirect, whose Location is .../releases/tag/<tag>. It is
// deliberately not the REST API: an unauthenticated API client gets 60 requests an
// hour per IP and then a 403, and a mobile IP shares that budget with everyone
// behind it, which is enough for `pier update` to fail on a device that has not
// used the API at all. The redirect is not rate-limited and needs no credentials.
//
// Upstream asks pi's release feed (utils/version-check.ts), whose versions are
// pi's, not this port's; the Go module proxy is not consulted either, so nothing
// here depends on the port being published to proxy.golang.org.
const PortReleaseURL = PortRepositoryURL + "/releases/latest"

// PortReleasesPage is the human-facing release list, used when a release payload
// carries no page URL of its own.
const PortReleasesPage = PortRepositoryURL + "/releases"

// DefaultVersionCheckTimeoutMS bounds the version request.
const DefaultVersionCheckTimeoutMS int64 = 10_000

// DefaultUpdateReleaseLookupTimeoutMS bounds an explicit update's release lookup.
// D868: upstream's explicit update uses the 10-second version-check default; pier
// gives it a longer budget so a slow GitHub connection does not fail after one
// timeout, while the automatic check keeps the 10-second limit.
const DefaultUpdateReleaseLookupTimeoutMS int64 = 30_000

// LatestRelease is the published release info. Upstream's feed carries notes as
// well; a GitHub release carries the page URL of those notes instead.
type LatestRelease struct {
	Version string
	URL     string
}

// ComparePackageVersions compares two semver strings; ok is false when either
// side is not valid semver.
func ComparePackageVersions(leftVersion, rightVersion string) (int, bool) {
	left, ok := parseSemver(ai.JSTrim(leftVersion))
	if !ok {
		return 0, false
	}
	right, ok := parseSemver(ai.JSTrim(rightVersion))
	if !ok {
		return 0, false
	}
	return left.compare(right), true
}

// IsNewerPackageVersion reports whether candidate is newer than current. When
// either side is not valid semver the raw strings are compared instead. A
// running version stamped by `git describe` (base-tag-distance-ghash) names
// commits after that tag; semver would read the distance as a prerelease and
// rank the base release ahead of it, so compare against the named tag instead.
func IsNewerPackageVersion(candidateVersion, currentVersion string) bool {
	// At an exact tag, git describe omits the distance/hash and emits just
	// <tag>-dirty. Local changes do not make that build older than its tag.
	currentVersion = strings.TrimSuffix(ai.JSTrim(currentVersion), "-dirty")
	if base, ok := gitDescribeBaseVersion(currentVersion); ok {
		if comparison, isComparable := ComparePackageVersions(candidateVersion, base); isComparable {
			return comparison > 0
		}
	}
	if comparison, ok := ComparePackageVersions(candidateVersion, currentVersion); ok {
		return comparison > 0
	}
	return ai.JSTrim(candidateVersion) != ai.JSTrim(currentVersion)
}

// gitDescribeBaseVersion extracts base from Git's
// `<base>-<distance>-g<hash>[-dirty]` describe format. The distance is commits
// after base, so a candidate equal to base is not newer. Unrelated semver
// prereleases and the no-tag short-hash fallback do not match and stay on the
// ordinary comparison path.
func gitDescribeBaseVersion(version string) (string, bool) {
	value := ai.JSTrim(version)
	value = strings.TrimSuffix(value, "-dirty")
	last := strings.LastIndexByte(value, '-')
	if last < 0 {
		return "", false
	}
	hash := value[last+1:]
	if len(hash) < 2 || hash[0] != 'g' {
		return "", false
	}
	for _, character := range hash[1:] {
		if (character < '0' || character > '9') &&
			(character < 'a' || character > 'f') &&
			(character < 'A' || character > 'F') {
			return "", false
		}
	}
	rest := value[:last]
	before, after, ok := strings.CutLast(rest, "-")
	if !ok {
		return "", false
	}
	distance := after
	if distance == "" {
		return "", false
	}
	for _, character := range distance {
		if character < '0' || character > '9' {
			return "", false
		}
	}
	base := before
	if base == "" {
		return "", false
	}
	return base, true
}

// semver is a parsed semantic version.
type semver struct {
	major, minor, patch int
	prerelease          []string
}

// parseSemver parses a semver string (the npm `semver.valid` subset: strict
// x.y.z with optional -prerelease and +build).
func parseSemver(value string) (semver, bool) {
	if value == "" || len(value) > 256 {
		return semver{}, false
	}
	main := value
	// npm's semver accepts one leading "v" and strips it (`valid("v1.2.3")` is
	// "1.2.3"), which matters because Go module versions keep the tag's prefix.
	main = strings.TrimPrefix(main, "v")
	if index := strings.Index(main, "+"); index >= 0 {
		build := main[index+1:]
		if build == "" || !validBuildIdentifiers(build) {
			return semver{}, false
		}
		main = main[:index]
	}
	var prerelease []string
	if index := strings.Index(main, "-"); index >= 0 {
		pre := main[index+1:]
		if pre == "" || !validPrereleaseIdentifiers(pre) {
			return semver{}, false
		}
		prerelease = strings.Split(pre, ".")
		main = main[:index]
	}
	parts := strings.Split(main, ".")
	if len(parts) != 3 {
		return semver{}, false
	}
	numbers := make([]int, 3)
	for index, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return semver{}, false
		}
		number, err := strconv.Atoi(part)
		if err != nil || number < 0 || uint64(number) > 1<<53-1 {
			return semver{}, false
		}
		numbers[index] = number
	}
	return semver{major: numbers[0], minor: numbers[1], patch: numbers[2], prerelease: prerelease}, true
}

func validPrereleaseIdentifiers(value string) bool {
	for identifier := range strings.SplitSeq(value, ".") {
		if identifier == "" {
			return false
		}
		if isSemverNumeric(identifier) {
			// Numeric identifiers must not have leading zeroes.
			if len(identifier) > 1 && identifier[0] == '0' {
				return false
			}
			continue
		}
		for _, character := range identifier {
			if !isSemverIdentifierCharacter(character) {
				return false
			}
		}
	}
	return true
}

func validBuildIdentifiers(value string) bool {
	for identifier := range strings.SplitSeq(value, ".") {
		if identifier == "" {
			return false
		}
		for _, character := range identifier {
			if !isSemverIdentifierCharacter(character) {
				return false
			}
		}
	}
	return true
}

func isSemverIdentifierCharacter(character rune) bool {
	switch {
	case character >= '0' && character <= '9':
		return true
	case character >= 'a' && character <= 'z':
		return true
	case character >= 'A' && character <= 'Z':
		return true
	case character == '-':
		return true
	}
	return false
}

func isSemverNumeric(identifier string) bool {
	if identifier == "" {
		return false
	}
	for _, character := range identifier {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

// compare returns -1, 0, or 1 per semver precedence.
func (v semver) compare(other semver) int {
	if v.major != other.major {
		return compareInts(v.major, other.major)
	}
	if v.minor != other.minor {
		return compareInts(v.minor, other.minor)
	}
	if v.patch != other.patch {
		return compareInts(v.patch, other.patch)
	}
	// A version without a prerelease outranks one with a prerelease.
	if len(v.prerelease) == 0 && len(other.prerelease) == 0 {
		return 0
	}
	if len(v.prerelease) == 0 {
		return 1
	}
	if len(other.prerelease) == 0 {
		return -1
	}
	length := min(len(other.prerelease), len(v.prerelease))
	for index := range length {
		left, right := v.prerelease[index], other.prerelease[index]
		leftNumeric, rightNumeric := isSemverNumeric(left), isSemverNumeric(right)
		switch {
		case leftNumeric && rightNumeric:
			leftNumber, _ := strconv.ParseFloat(left, 64)
			rightNumber, _ := strconv.ParseFloat(right, 64)
			if leftNumber != rightNumber {
				if leftNumber < rightNumber {
					return -1
				}
				return 1
			}
		case leftNumeric:
			return -1 // numeric identifiers rank lower than alphanumeric
		case rightNumeric:
			return 1
		default:
			if left != right {
				if left < right {
					return -1
				}
				return 1
			}
		}
	}
	return compareInts(len(v.prerelease), len(other.prerelease))
}

func compareInts(left, right int) int {
	switch {
	case left < right:
		return -1
	case left > right:
		return 1
	default:
		return 0
	}
}

// getLatestPortReleaseFrom resolves the newest release from a /releases/latest
// redirect, whose Location names the tag. A server that answers without redirecting,
// or whose Location names no tag, yields nothing rather than an error.
func getLatestPortReleaseFrom(ctx context.Context, url, currentVersion string, client *http.Client) (*LatestRelease, error) {
	return getLatestPortReleaseWithOptions(ctx, url, currentVersion, client, DefaultVersionCheckTimeoutMS, 0)
}

// getLatestPortReleaseWithOptions resolves the newest release with an explicit
// lookup budget and retry count. The explicit updater retries twice like upstream
// getLatestPiRelease(VERSION, { retry: true }) and uses D868's longer budget.
func getLatestPortReleaseWithOptions(ctx context.Context, url, currentVersion string, client *http.Client, timeoutMS int64, maxRetries int) (*LatestRelease, error) {
	if client == nil {
		client = http.DefaultClient
	}
	// The redirect *is* the answer, so it is not followed: its target is the release
	// page, whose HTML names nothing the tag does not.
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", piGitHubUserAgent(currentVersion))
	response, err := FetchWithRetry(ctx, request, &noRedirect, FetchRetryOptions{
		TimeoutMS: &timeoutMS, MaxRetries: &maxRetries,
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 300 || response.StatusCode >= 400 {
		return nil, nil
	}
	location, err := response.Location()
	if err != nil {
		return nil, nil
	}
	tag := releaseTagFromLocation(location.Path)
	if tag == "" {
		return nil, nil
	}
	return &LatestRelease{Version: tag, URL: location.String()}, nil
}

// releaseTagFromLocation reads the tag out of a .../releases/tag/<tag> path. This
// repository's releases are v-prefixed, so anything else (the release list, a path
// with no tag) is not a release.
func releaseTagFromLocation(path string) string {
	tag := path[strings.LastIndex(path, "/")+1:]
	if len(tag) < 2 || tag[0] != 'v' {
		return ""
	}
	for _, r := range tag[1:] {
		isDigit := r >= '0' && r <= '9'
		isLetter := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		if !isDigit && !isLetter && r != '.' && r != '-' {
			return ""
		}
	}
	return tag
}

// checkForLatestPortReleaseFrom is the check over an explicit endpoint, so a
// test can point it at a local server.
func checkForLatestPortReleaseFrom(ctx context.Context, url, currentVersion string, client *http.Client) *LatestRelease {
	release, err := getLatestPortReleaseFrom(ctx, url, currentVersion, client)
	if err != nil || release == nil {
		return nil
	}
	if !isComparableVersion(currentVersion) {
		return nil
	}
	if IsNewerPackageVersion(release.Version, currentVersion) {
		return release
	}
	return nil
}

// isComparableVersion reports whether a running version can be ordered against a
// release tag. Two cases cannot, and both must stay silent rather than notify:
// a version that is not semver at all (a commit hash, which `just install`
// stamps and which IsNewerPackageVersion would then compare as a string — the
// inequality would read as "newer" forever), and the unstamped default, which
// means "no version stamped" and sorts below every real release.
func isComparableVersion(version string) bool {
	trimmed := ai.JSTrim(version)
	if trimmed == "" || trimmed == "0.0.0" {
		return false
	}
	_, ok := ComparePackageVersions(trimmed, trimmed)
	return ok
}

// CheckForLatestPortRelease returns a newer release of this module, or nil
// (errors are swallowed like upstream).
func CheckForLatestPortRelease(ctx context.Context, currentVersion string) *LatestRelease {
	if os.Getenv("PI_SKIP_VERSION_CHECK") != "" {
		return nil
	}
	return checkForLatestPortReleaseFrom(ctx, PortReleaseURL, currentVersion, http.DefaultClient)
}
