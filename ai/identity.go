package ai

import (
	"maps"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// AIVersion is the pi-ai package version in the detailed user agent. Upstream
// keeps it in sync with package.json (utils/version.ts); the port pins the
// reference release here.
const AIVersion = "1.11.0"

// ClientAttribution is who requests are attributed to. Name and URL are
// required upstream.
type ClientAttribution struct {
	Name       string
	URL        string
	Categories []string
	jsonFields []identityJSONField
}

// PIAttribution is pi's own provider attribution.
var PIAttribution = &ClientAttribution{Name: "pi", URL: "https://pi.dev", Categories: []string{"cli-agent"}}

// ClientIdentity identifies the calling app to providers (upstream
// utils/identity.ts ClientIdentity). The zero value sends the detailed
// user agent with AIVersion and no attribution headers.
type ClientIdentity struct {
	// UserAgent is "detailed" (default), "short", or a custom literal value.
	UserAgent string
	// CustomUserAgent is a literal value, including "", "short", or
	// "detailed". When set it wins over UserAgent (upstream { custom }).
	CustomUserAgent *string
	// Version overrides the detailed user-agent version. Empty is absent
	// unless VersionSet is true.
	Version string
	// VersionSet makes an empty Version explicit rather than absent.
	VersionSet bool
	// Client is the trailing product token appended to detailed and short
	// user agents for first-party pi.dev requests and FormatUserAgent. Empty
	// is absent unless ClientSet is true, which appends no token.
	Client string
	// ClientSet makes an empty Client explicit rather than the pi-ai default.
	ClientSet bool
	// Attribution adds provider attribution headers; nil adds none.
	Attribution *ClientAttribution
	// AttributionSet makes nil Attribution explicit, clearing inherited attribution.
	AttributionSet  bool
	jsonFields      []identityJSONField
	userAgentSet    bool
	userAgentFields []identityJSONField
	// userAgentObject records that the stored mode is a JSON object, so it
	// round-trips as one even when it carries no custom member.
	userAgentObject bool
}

// MergeClientIdentity merges defined fields left to right without changing
// any source. A non-nil empty identity remains distinct from no identity.
// Nested attribution/custom values are shared, matching upstream's shallow merge.
func MergeClientIdentity(sources ...*ClientIdentity) *ClientIdentity {
	var merged *ClientIdentity
	for _, source := range sources {
		if source == nil {
			continue
		}
		if merged == nil {
			merged = &ClientIdentity{}
		}
		if source.UserAgent != "" || source.CustomUserAgent != nil || source.userAgentSet {
			merged.UserAgent, merged.CustomUserAgent = source.UserAgent, source.CustomUserAgent
			merged.userAgentSet = true
			merged.userAgentFields = source.userAgentFields
			merged.userAgentObject = source.userAgentObject
			merged.rememberJSONKey("userAgent")
		}
		if source.Attribution != nil || source.AttributionSet {
			merged.Attribution = source.Attribution
			merged.AttributionSet = true
			merged.rememberJSONKey("attribution")
		}
		if source.Version != "" || source.VersionSet {
			merged.Version = source.Version
			merged.VersionSet = true
			merged.rememberJSONKey("version")
		}
		if source.Client != "" || source.ClientSet {
			merged.Client = source.Client
			merged.ClientSet = true
			merged.rememberJSONKey("client")
		}
	}
	return merged
}

const defaultClientToken = "pi-ai"

// clientToken returns the identity's client product token, defaulting to
// pi-ai when the identity does not set one (upstream getClientName).
func clientToken(identity *ClientIdentity) string {
	if identity != nil && identity.ClientSet {
		return identity.Client
	}
	return defaultClientToken
}

// formatUserAgentWithClient renders the Identity's User-Agent with an explicit
// client token, where an empty token appends nothing (upstream
// formatUserAgentWithClient).
func formatUserAgentWithClient(identity *ClientIdentity, client string) string {
	mode := ""
	version := AIVersion
	if identity != nil {
		if identity.CustomUserAgent != nil {
			return *identity.CustomUserAgent
		}
		mode = identity.UserAgent
		if identity.Version != "" || identity.VersionSet {
			version = identity.Version
		}
	}
	suffix := ""
	if client != "" {
		suffix = " " + client
	}
	switch mode {
	case "", "detailed":
		return "pi/" + version + " (" + runtime.GOOS + "; go/" +
			strings.TrimPrefix(runtime.Version(), "go") + "; " + runtime.GOARCH + ")" + suffix
	case "short":
		return "pi" + suffix
	default:
		return mode
	}
}

// FormatUserAgent renders the User-Agent of an identity. The detailed form is
// pi/<version> (<platform>; <runtime>/<version>; <arch>) <client>.
// D-row D265: Linux/amd64 reports go/<version> and amd64, not node/v<version>
// and x64. This identifies the actual runtime and Go platform names.
func FormatUserAgent(identity *ClientIdentity) string {
	return formatUserAgentWithClient(identity, clientToken(identity))
}

func matchesBaseURLHost(baseURL, host string) bool {
	parsed, err := url.Parse(baseURL)
	if err != nil || !parsed.IsAbs() {
		return false
	}
	return strings.EqualFold(parsed.Hostname(), host)
}

// isFirstPartyTarget reports whether the request goes to pi's own services:
// pi.dev and its subdomains, such as Radius (upstream isFirstParty).
func isFirstPartyTarget(baseURL string) bool {
	parsed, err := url.Parse(baseURL)
	if err != nil || !parsed.IsAbs() {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return host == "pi.dev" || strings.HasSuffix(host, ".pi.dev")
}

func isOpenRouterTarget(provider ProviderId, baseURL string) bool {
	return provider == "openrouter" || strings.Contains(baseURL, "openrouter.ai")
}

func isNvidiaNIMTarget(provider ProviderId, baseURL string) bool {
	return provider == "nvidia" || matchesBaseURLHost(baseURL, "integrate.api.nvidia.com")
}

func isOpenCodeTarget(provider ProviderId, baseURL string) bool {
	return provider == "opencode" || provider == "opencode-go" ||
		matchesBaseURLHost(baseURL, "opencode.ai")
}

// AttributionHeaders maps an identity's attribution to the provider's headers
// (upstream getAttributionHeaders). Attribution off returns an empty map.
func AttributionHeaders(model *Model, identity *ClientIdentity) map[string]string {
	if model == nil {
		return nil
	}
	return attributionHeaders(model.Provider, model.BaseURL, identity)
}

func attributionHeaders(provider ProviderId, baseURL string, identity *ClientIdentity) map[string]string {
	if identity == nil || identity.Attribution == nil {
		return nil
	}
	attribution := identity.Attribution
	switch {
	case isOpenRouterTarget(provider, baseURL):
		headers := map[string]string{
			"HTTP-Referer":       attribution.URL,
			"X-OpenRouter-Title": attribution.Name,
		}
		if len(attribution.Categories) > 0 {
			headers["X-OpenRouter-Categories"] = strings.Join(attribution.Categories, ",")
		}
		return headers
	case isNvidiaNIMTarget(provider, baseURL):
		name := attribution.Name
		// charAt(0) selects one UTF-16 unit, so a supplementary letter's
		// leading surrogate is not capitalized. BMP casing can expand.
		if first, size := utf8.DecodeRuneInString(name); size > 0 && first <= 0xffff {
			name = cases.Upper(language.Und).String(name[:size]) + name[size:]
		}
		return map[string]string{"X-BILLING-INVOKE-ORIGIN": name}
	case isOpenCodeTarget(provider, baseURL):
		return map[string]string{"x-opencode-client": attribution.Name}
	default:
		return nil
	}
}

// OpenCodeSessionHeaders returns the per-conversation routing header for
// OpenCode, including custom providers pointing at it. Unlike attribution it
// does not depend on telemetry.
func OpenCodeSessionHeaders(model *Model, sessionID string) map[string]string {
	if model == nil || sessionID == "" || !isOpenCodeTarget(model.Provider, model.BaseURL) {
		return nil
	}
	return map[string]string{"x-opencode-session": sessionID}
}

// IdentityHeaders are the default headers an identity adds to a request:
// User-Agent plus provider attribution. Provider, model and request headers
// are applied after these, so they can override or remove them.
func IdentityHeaders(model *Model, identity *ClientIdentity) map[string]string {
	if model == nil {
		return map[string]string{"User-Agent": formatUserAgentWithClient(identity, "")}
	}
	return identityHeaders(model.Provider, model.BaseURL, identity)
}

func identityHeaders(provider ProviderId, baseURL string, identity *ClientIdentity) map[string]string {
	// Only pi's own services learn which app built on pi-ai sent a request;
	// second and third parties get pi's version and platform alone.
	client := ""
	if isFirstPartyTarget(baseURL) {
		client = clientToken(identity)
	}
	headers := map[string]string{"User-Agent": formatUserAgentWithClient(identity, client)}
	maps.Copy(headers, attributionHeaders(provider, baseURL, identity))
	return headers
}

// applyProviderHeaders applies caller overrides after defaults. An empty
// User-Agent suppresses Go's transport default; deleting it would send
// Go-http-client/1.1 instead of honoring the caller's null override.
func applyProviderHeaders(header http.Header, overrides ProviderHeaders) {
	for name, value := range overrides {
		if value == nil {
			if strings.EqualFold(name, "User-Agent") {
				header.Set(name, "")
			} else {
				header.Del(name)
			}
			continue
		}
		header.Set(name, *value)
	}
}

// ApplyIdentityHeaders installs the identity defaults on an HTTP request.
func ApplyIdentityHeaders(header http.Header, model *Model, identity *ClientIdentity) {
	for key, value := range IdentityHeaders(model, identity) {
		header.Set(key, value)
	}
}
