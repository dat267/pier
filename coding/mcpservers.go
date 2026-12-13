package coding

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dat267/pier/internal/whatwgurl"

	"github.com/dat267/pier/ai"
)

// Port of core/mcp-servers.ts: the `mcpServers` config shape, its validation
// and the per-tool exposure resolution. Upstream's registry of
// extension-registered servers has no port counterpart (extension mechanics
// are out of scope), so only the config side lives here; the MCP runtime
// consumes it.

// McpExposure is how a server's tools reach the model.
//
//   - codemode: callable from codemode scripts, not declared to the model.
//   - deferred: declared after tool_search loads them (needs codemode).
//   - direct: declared to the model like any built-in tool.
//   - hidden: registered but unreachable.
type McpExposure string

// The exposures (upstream MCP_EXPOSURES).
const (
	McpExposureCodemode McpExposure = "codemode"
	McpExposureDeferred McpExposure = "deferred"
	McpExposureDirect   McpExposure = "direct"
	McpExposureHidden   McpExposure = "hidden"
)

var mcpExposures = []McpExposure{
	McpExposureCodemode, McpExposureDeferred, McpExposureDirect, McpExposureHidden,
}

// mcpExposureAliases maps retired exposure names onto their current name.
var mcpExposureAliases = map[string]McpExposure{"codemode-deferred": McpExposureCodemode}

// McpServerConfigBase carries the fields every server config shares.
type McpServerConfigBase struct {
	// Exposure defaults to codemode at tool-exposure time.
	Exposure *McpExposure `json:"exposure,omitempty"`
	// ToolExposure overrides Exposure per tool name or `*` pattern.
	ToolExposure map[string]McpExposure `json:"toolExposure,omitempty"`
	// toolExposureOrder lists ToolExposure's keys in match order. Go maps have
	// no order and upstream's resolver takes the first matching pattern in
	// object order; the loader fills this from the file.
	toolExposureOrder []string
	// Description names what the server offers, for the system prompt section.
	Description *string `json:"description,omitempty"`
	// Enabled false keeps the entry without connecting.
	Enabled *bool `json:"enabled,omitempty"`
	// TimeoutSeconds is the per-request timeout (default 60).
	TimeoutSeconds *float64 `json:"timeout,omitempty"`
}

// McpOAuthConfig is the OAuth client configuration for a server without
// dynamic client registration.
type McpOAuthConfig struct {
	ClientID              *string `json:"clientId,omitempty"`
	ClientSecret          *string `json:"clientSecret,omitempty"`
	CallbackPort          *int    `json:"callbackPort,omitempty"`
	CallbackURL           *string `json:"callbackUrl,omitempty"`
	Scope                 *string `json:"scope,omitempty"`
	ClientName            *string `json:"clientName,omitempty"`
	AuthServerMetadataURL *string `json:"authServerMetadataUrl,omitempty"`
}

// McpProviderAuth sends the token of a `/login` provider instead of using
// OAuth. Only allowed in the global mcp.json.
type McpProviderAuth struct {
	Provider string `json:"provider"`
}

// McpServerConfig is one validated `mcpServers` entry. Exactly one transport is
// set: URL (streamable HTTP) or Command (stdio).
type McpServerConfig struct {
	McpServerConfigBase

	// HTTP transport.
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	OAuth   *McpOAuthConfig   `json:"oauth,omitempty"`
	Auth    *McpProviderAuth  `json:"auth,omitempty"`

	// Stdio transport.
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
}

// IsHTTP reports the streamable-HTTP transport.
func (c *McpServerConfig) IsHTTP() bool { return c.URL != "" }

// mcpServerNamePattern is upstream SERVER_NAME.
var mcpServerNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// mcpStatelessProtocolVersion is the MCP revision the reference can select with
// `"protocol"` (packages/mcp/src/protocol/types.ts STATELESS_PROTOCOL_VERSION).
const mcpStatelessProtocolVersion = "2026-07-28"

// mcpLoopbackHosts are the hosts on which http is acceptable. Go's
// url.Hostname strips the brackets from an IPv6 literal and preserves host
// case, unlike the WHATWG hostname upstream compares, so the lookup lowercases
// and trims the brackets itself.
var mcpLoopbackHosts = []string{"localhost", "127.0.0.1", "[::1]", "::1"}

// McpNamespace is a server's tool namespace: `mcp__<server>` with `-` replaced
// by `_` (upstream mcpNamespace).
func McpNamespace(server string) string {
	return "mcp__" + strings.ReplaceAll(server, "-", "_")
}

// D245: Go's net/url does not resolve WHATWG special-scheme forms, so the port
// stores their canonical effective URL instead of retaining the raw config value.
// parseMcpHTTPURL returns the request URL that WHATWG consumers would use.
func parseMcpHTTPURL(value string) (*url.URL, string, error) {
	value = whatwgurl.StripWhitespace(value)
	// WHATWG decodes a percent-escaped host before validating it, so
	// `loc%61lhost` is `localhost`. Go's url.Parse refuses any escape in the
	// authority, which made a legal loopback host unparsable (D707).
	decoded, ok := whatwgurl.DecodeHostEscapes(value)
	if !ok {
		return nil, "", errors.New("not an HTTP URL")
	}
	value = decoded
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, "", errors.New("not an HTTP URL")
	}
	if parsed.Host != "" {
		if !mcpHTTPURLHasValidPort(parsed) {
			return nil, "", errors.New("HTTP URL has an invalid port")
		}
		return parsed, value, nil
	}
	// WHATWG URL treats backslashes and missing slashes after the special
	// http(s) scheme as separators. Normalize those forms so net/http receives
	// an absolute URL with a host, and reject forms such as "https:".
	colon := strings.IndexByte(value, ':')
	if colon < 0 {
		return nil, "", errors.New("not an absolute HTTP URL")
	}
	remainder := strings.ReplaceAll(value[colon+1:], string('\\'), "/")
	remainder = strings.TrimLeft(remainder, "/")
	if remainder == "" {
		return nil, "", errors.New("HTTP URL has no host")
	}
	normalized, err := url.Parse(parsed.Scheme + "://" + remainder)
	if err != nil || normalized.Host == "" {
		return nil, "", errors.New("HTTP URL has no host")
	}
	if !mcpHTTPURLHasValidPort(normalized) {
		return nil, "", errors.New("HTTP URL has an invalid port")
	}
	return normalized, normalized.String(), nil
}

func mcpHTTPURLHasValidPort(parsed *url.URL) bool {
	port := parsed.Port()
	if port == "" {
		return true
	}
	number, err := strconv.Atoi(port)
	return err == nil && number >= 0 && number <= 65535
}

// IsLoopbackRedirectURI reports whether a redirect URI can be served by the
// loopback callback server (upstream isLoopbackRedirectUri).
func IsLoopbackRedirectURI(value string) bool {
	parsed, _, err := parseMcpHTTPURL(value)
	if err != nil || parsed.Scheme != "http" || !isMcpLoopbackHost(parsed.Hostname()) {
		return false
	}
	return parsed.RawQuery == "" && parsed.Fragment == ""
}

func isMcpLoopbackHost(host string) bool {
	// The reference compares `new URL(value).hostname` against the loopback
	// list, and WHATWG parsing canonicalizes the host first: `127.1`,
	// `2130706433`, `0x7f.0.0.1`, `0177.0.0.1` and `127.0.0.01` all become
	// `127.0.0.1`, and an uncompressed IPv6 literal becomes `[::1]`. Comparing
	// the raw spelling refused a loopback callback the reference serves (D707).
	canonical := strings.ToLower(strings.Trim(whatwgurl.CanonicalizeHost(strings.Trim(host, "[]")), "[]"))
	return slices.Contains(mcpLoopbackHosts, canonical)
}

// mcpToolPatternRegexp compiles a `*`-pattern into an anchored regexp (upstream
// toolPatternRegExp). Only `*` is special.
//
// Upstream joins the parts with `.*`, and a JavaScript `.` excludes the four
// line terminators (LF, CR, U+2028, U+2029), so a star cannot span a line break.
// Go's `.` matches them, so the wildcard is spelled as a negated class instead
// (D594).
func mcpToolPatternRegexp(pattern string) *regexp.Regexp {
	var builder strings.Builder
	for index, part := range strings.Split(pattern, "*") {
		if index > 0 {
			builder.WriteString(jsDotPattern)
		}
		builder.WriteString(regexp.QuoteMeta(part))
	}
	return regexp.MustCompile("^" + builder.String() + "$")
}

// jsDotPattern is a JavaScript regular-expression `.`: every character except a
// line terminator.
const jsDotPattern = `[^\n\r\x{2028}\x{2029}]*`

// McpToolExposure resolves one tool's exposure: an exact `toolExposure` entry,
// else the first matching pattern in object order, else the server's exposure,
// else codemode (upstream getMcpToolExposure).
func McpToolExposure(config *McpServerConfig, toolName string) McpExposure {
	if config == nil {
		return McpExposureCodemode
	}
	if exact, ok := config.ToolExposure[toolName]; ok {
		return exact
	}
	// Go maps have no insertion order, so the patterns are matched in the
	// order the config file listed them (preserved in toolExposureOrder).
	for _, pattern := range config.toolExposureOrder {
		exposure, ok := config.ToolExposure[pattern]
		if !ok || !strings.Contains(pattern, "*") {
			continue
		}
		if mcpToolPatternRegexp(pattern).MatchString(toolName) {
			return exposure
		}
	}
	if config.Exposure != nil {
		return *config.Exposure
	}
	return McpExposureCodemode
}

// McpUnreachableToolsWarning names the enabled servers whose tools pier cannot
// expose, or returns "" when there are none.
//
// Reference: pi v1.5.0 extensions/mcp/index.ts `ensureDiscoveryActive` reads
// each enabled server's configured exposures (`configuredExposures`: the
// server's exposure, default codemode, plus its toolExposure values) and warns
// once when `codemode` or `deferred` tools have no codemode or tool_search
// tool to reach them. Pier ports neither tool (D185), so such tools are always
// unreachable. The message names the servers and the fix instead of upstream's
// generic text, because in pier no setting can activate the missing tools.
func McpUnreachableToolsWarning(config LoadedMcpConfig) string {
	var names []string
	for _, server := range config.Servers {
		if server.Config == nil || (server.Config.Enabled != nil && !*server.Config.Enabled) {
			continue
		}
		exposures := []McpExposure{McpExposureCodemode}
		if server.Config.Exposure != nil {
			exposures[0] = *server.Config.Exposure
		}
		for _, exposure := range server.Config.ToolExposure {
			exposures = append(exposures, exposure)
		}
		if slices.Contains(exposures, McpExposureCodemode) || slices.Contains(exposures, McpExposureDeferred) {
			names = append(names, strconv.Quote(server.Name))
		}
	}
	if len(names) == 0 {
		return ""
	}
	subject := "MCP server " + names[0] + " has"
	if len(names) > 1 {
		subject = "MCP servers " + strings.Join(names, ", ") + " have"
	}
	return subject + ` tools with codemode or deferred exposure, which pier does not support; ` +
		`those tools cannot be called. Set "exposure": "direct" in mcp.json to declare them to the model.`
}

// ValidateMcpServerConfig validates one `mcpServers` entry (upstream
// validateMcpServerConfig). It returns the config with exposure aliases
// resolved, or an error whose message matches upstream's.
func ValidateMcpServerConfig(name string, raw any) (*McpServerConfig, error) {
	return validateMcpServerConfig(name, raw, nil)
}

// ValidateMcpServerConfigOrdered validates one entry while walking
// toolExposure keys in the given order (the config file's, upstream
// Object.entries); keys missing from the order fall back to sorted order.
// Callers that hold the raw config file use this so the first invalid key in
// file order is reported.
func ValidateMcpServerConfigOrdered(name string, raw any, toolExposureOrder []string) (*McpServerConfig, error) {
	return validateMcpServerConfig(name, raw, toolExposureOrder)
}

func validateMcpServerConfig(name string, raw any, toolExposureOrder []string) (*McpServerConfig, error) {
	if !mcpServerNamePattern.MatchString(name) {
		// Upstream interpolates the raw name inside literal quotes, so an
		// invalid name keeps its own quotes and backslashes (no Go escaping).
		return nil, fmt.Errorf("invalid server name \"%s\" (use letters, digits, \"_\" and \"-\")", name)
	}
	value, ok := mcpRecord(raw)
	if !ok {
		return nil, fmt.Errorf("server \"%s\" must be an object", name)
	}
	value = resolveMcpExposureAliases(value)

	// Upstream compares `type` against undefined and the two transport names
	// strictly: any other present value (including null or a number) selects
	// neither transport instead of counting as absent.
	typeValue, hasType := value["type"]
	serverType, typeIsString := typeValue.(string)
	urlTransport := !hasType || (typeIsString && (serverType == "http" || serverType == "streamable-http"))
	commandTransport := !hasType || (typeIsString && serverType == "stdio")
	exposureNames := make([]string, 0, len(mcpExposures))
	for _, exposure := range mcpExposures {
		exposureNames = append(exposureNames, fmt.Sprintf("\"%s\"", exposure))
	}
	exposures := strings.Join(exposureNames, ", ")

	// Upstream runs checkExposures after validateMcpServerConfig returned, so
	// the base and transport field errors below come first and `auth` comes last.
	checkExposures := func() error {
		if exposure, ok := value["exposure"]; ok && !isMcpExposure(exposure) {
			return fmt.Errorf("server \"%s\": exposure must be one of %s", name, exposures)
		}
		if toolExposure, ok := value["toolExposure"]; ok {
			record, isRecord := mcpRecord(toolExposure)
			if !isRecord {
				return fmt.Errorf("server \"%s\": toolExposure must map tool names to exposures", name)
			}
			for _, tool := range orderedKeys(record, toolExposureOrder) {
				if !isMcpExposure(record[tool]) {
					return fmt.Errorf("server \"%s\": toolExposure \"%s\" must be one of %s", name, tool, exposures)
				}
			}
		}
		return nil
	}
	if enabled, ok := value["enabled"]; ok && !isBool(enabled) {
		return nil, fmt.Errorf("server \"%s\": enabled must be a boolean", name)
	}
	// The stateless revision is accepted because the reference accepts it, but
	// this port always speaks the stateful protocol (the stateless revision and
	// its tool-change polling are unported), so the value only passes validation.
	if protocol, ok := value["protocol"]; ok && protocol != "auto" && protocol != mcpStatelessProtocolVersion {
		return nil, fmt.Errorf("server \"%s\": protocol must be \"auto\" or \"%s\"", name, mcpStatelessProtocolVersion)
	}
	if _, ok := value["description"]; ok && !isString(value["description"]) {
		return nil, fmt.Errorf("server \"%s\": description must be a string", name)
	}
	if timeout, ok := value["timeout"]; ok {
		number, isNumber := mcpNumber(timeout)
		if !isNumber || number <= 0 {
			return nil, fmt.Errorf("server \"%s\": timeout must be a positive number of seconds", name)
		}
	}
	if typeIsString && serverType == "sse" {
		return nil, fmt.Errorf("server \"%s\": legacy SSE transport is not supported; use the streamable HTTP URL", name)
	}

	config := &McpServerConfig{}
	applyMcpServerConfigBase(config, value)

	if serverURL, ok := value["url"].(string); ok && urlTransport {
		parsed, effectiveURL, err := parseMcpHTTPURL(serverURL)
		if err != nil {
			return nil, fmt.Errorf("server \"%s\": url must be an http or https URL", name)
		}
		if headers, ok := value["headers"]; ok {
			record, isRecord := mcpStringRecord(headers)
			if !isRecord {
				return nil, fmt.Errorf("server \"%s\": headers must map names to strings", name)
			}
			config.Headers = record
		}
		oauthValue, hasOAuth := value["oauth"]
		oauth, oauthError := validateMcpOAuth(oauthValue, hasOAuth)
		if oauthError != "" {
			return nil, fmt.Errorf("server \"%s\": %s", name, oauthError)
		}
		config.OAuth = oauth
		if err := checkExposures(); err != nil {
			return nil, err
		}
		if authValue, ok := value["auth"]; ok {
			record, isRecord := mcpRecord(authValue)
			provider, isString := record["provider"].(string)
			if !isRecord || !isString || provider == "" {
				return nil, fmt.Errorf("server \"%s\": auth.provider must be a provider name", name)
			}
			if parsed.Scheme != "https" && !isMcpLoopbackHost(parsed.Hostname()) {
				return nil, fmt.Errorf("server \"%s\": auth requires an https URL, or http on localhost, 127.0.0.1, or [::1]", name)
			}
			config.Auth = &McpProviderAuth{Provider: provider}
		}
		config.URL = effectiveURL
		return config, nil
	}

	if command, ok := value["command"].(string); ok && commandTransport {
		if argsValue, ok := value["args"]; ok {
			args, isStringArray := mcpStringArray(argsValue)
			if !isStringArray {
				return nil, fmt.Errorf("server \"%s\": args must be an array of strings", name)
			}
			config.Args = args
		}
		if envValue, ok := value["env"]; ok {
			record, isRecord := mcpStringRecord(envValue)
			if !isRecord {
				return nil, fmt.Errorf("server \"%s\": env must map names to strings", name)
			}
			config.Env = record
		}
		if cwd, ok := value["cwd"]; ok && !isString(cwd) {
			return nil, fmt.Errorf("server \"%s\": cwd must be a string", name)
		}
		if cwd, ok := value["cwd"].(string); ok {
			config.Cwd = cwd
		}
		if err := checkExposures(); err != nil {
			return nil, err
		}
		config.Command = command
		return config, nil
	}
	return nil, fmt.Errorf("server \"%s\" needs either \"command\" (stdio) or \"url\" (streamable HTTP)", name)
}

// applyMcpServerConfigBase copies the shared fields.
func applyMcpServerConfigBase(config *McpServerConfig, value map[string]any) {
	if exposure, ok := value["exposure"].(string); ok {
		resolved := McpExposure(exposure)
		config.Exposure = &resolved
	}
	if toolExposure, ok := mcpRecord(value["toolExposure"]); ok {
		config.ToolExposure = map[string]McpExposure{}
		for tool, raw := range toolExposure {
			exposure, _ := raw.(string)
			config.ToolExposure[tool] = McpExposure(exposure)
		}
		// Deterministic fallback: the loader replaces this with the file's own
		// pattern order (upstream walks the object in insertion order).
		config.toolExposureOrder = sortedKeys(toolExposure)
	}
	if description, ok := value["description"].(string); ok {
		config.Description = &description
	}
	if enabled, ok := value["enabled"].(bool); ok {
		config.Enabled = &enabled
	}
	if timeout, ok := mcpNumber(value["timeout"]); ok {
		config.TimeoutSeconds = &timeout
	}
}

// validateMcpOAuth validates the oauth object (upstream validateOAuth). An
// empty string means valid.
func validateMcpOAuth(value any, present bool) (*McpOAuthConfig, string) {
	if !present {
		return nil, ""
	}
	record, ok := mcpRecord(value)
	if !ok {
		return nil, "oauth must be an object"
	}
	config := &McpOAuthConfig{}
	if clientID, ok := record["clientId"]; ok {
		text, isString := clientID.(string)
		if !isString {
			return nil, "oauth.clientId must be a string"
		}
		config.ClientID = &text
	}
	if clientSecret, ok := record["clientSecret"]; ok {
		text, isString := clientSecret.(string)
		if !isString {
			return nil, "oauth.clientSecret must be a string"
		}
		config.ClientSecret = &text
	}
	var port *int
	if portValue, ok := record["callbackPort"]; ok {
		number, isNumber := mcpNumber(portValue)
		if !isNumber || number != float64(int(number)) || number < 1 || number > 65535 {
			return nil, "oauth.callbackPort must be a port number"
		}
		converted := int(number)
		port = &converted
		config.CallbackPort = port
	}
	var callbackURLParsed *url.URL
	if callbackURL, ok := record["callbackUrl"]; ok {
		text, isString := callbackURL.(string)
		var parsed *url.URL
		var effectiveURL string
		if isString {
			parsed, effectiveURL, _ = parseMcpHTTPURL(text)
		}
		if parsed == nil || parsed.Scheme != "http" || !isMcpLoopbackHost(parsed.Hostname()) || parsed.RawQuery != "" || parsed.Fragment != "" {
			return nil, "oauth.callbackUrl must be an http URI on localhost, 127.0.0.1, or [::1] without query or fragment"
		}
		if parsed.Port() != "" && port != nil {
			urlPort, conversionErr := strconv.Atoi(parsed.Port())
			if conversionErr != nil || urlPort != *port {
				return nil, "oauth.callbackUrl and oauth.callbackPort name different ports"
			}
		}
		callbackURLParsed = parsed
		config.CallbackURL = &effectiveURL
	}
	if scope, ok := record["scope"]; ok {
		text, isString := scope.(string)
		if !isString {
			return nil, "oauth.scope must be a string"
		}
		config.Scope = &text
	}
	if clientName, ok := record["clientName"]; ok {
		text, isString := clientName.(string)
		if !isString || ai.JSTrim(text) == "" {
			return nil, "oauth.clientName must be a non-empty string"
		}
		config.ClientName = &text
	}
	// Upstream checks clientRegistration after clientName and before
	// authServerMetadataUrl. Pier implements no Client ID Metadata Documents
	// (D185), but refuses the configurations the reference's check refuses.
	if registration, ok := record["clientRegistration"]; ok {
		text, isString := registration.(string)
		if !isString || (text != "auto" && text != "dcr" && text != "cimd") {
			return nil, `oauth.clientRegistration must be "auto", "dcr", or "cimd"`
		}
		if text == "cimd" {
			_, hasClientID := record["clientId"]
			_, hasClientName := record["clientName"]
			if hasClientID || hasClientName {
				return nil, `oauth.clientRegistration "cimd" cannot be combined with oauth.clientId or oauth.clientName`
			}
			// isClientMetadataDocumentCallback: an absent callbackUrl passes;
			// otherwise the document lists `/callback` on localhost and
			// 127.0.0.1 only, on any port.
			if callbackURLParsed != nil && (strings.Trim(callbackURLParsed.Hostname(), "[]") == "::1" || callbackURLParsed.Path != "/callback") {
				return nil, `oauth.clientRegistration "cimd" requires oauth.callbackUrl on localhost or 127.0.0.1 with path /callback`
			}
		}
	}
	if metadataURL, ok := record["authServerMetadataUrl"]; ok {
		text, isString := metadataURL.(string)
		var parsed *url.URL
		var effectiveURL string
		if isString {
			parsed, effectiveURL, _ = parseMcpHTTPURL(text)
		}
		valid := parsed != nil && (parsed.Scheme == "https" || (parsed.Scheme == "http" && isMcpLoopbackHost(parsed.Hostname())))
		if !valid {
			return nil, "oauth.authServerMetadataUrl must be an https URL, or http on localhost, 127.0.0.1, or [::1]"
		}
		config.AuthServerMetadataURL = &effectiveURL
	}
	return config, ""
}

// resolveMcpExposureAliases replaces retired exposure names (upstream
// resolveExposureAliases).
func resolveMcpExposureAliases(value map[string]any) map[string]any {
	resolved := make(map[string]any, len(value))
	maps.Copy(resolved, value)
	if exposure, ok := value["exposure"]; ok {
		resolved["exposure"] = resolveMcpExposureAlias(exposure)
	}
	if toolExposure, ok := mcpRecord(value["toolExposure"]); ok {
		converted := make(map[string]any, len(toolExposure))
		for tool, entry := range toolExposure {
			converted[tool] = resolveMcpExposureAlias(entry)
		}
		resolved["toolExposure"] = converted
	}
	return resolved
}

// resolveMcpExposureAlias maps an alias to its current name; other values are
// returned unchanged.
func resolveMcpExposureAlias(value any) any {
	text, ok := value.(string)
	if !ok {
		return value
	}
	if resolved, ok := mcpExposureAliases[text]; ok {
		return string(resolved)
	}
	return value
}

func isMcpExposure(value any) bool {
	text, ok := value.(string)
	return ok && slices.Contains(mcpExposures, McpExposure(text))
}

// --- raw-value helpers (upstream isRecord / isStringRecord / type checks) ---

func mcpRecord(value any) (map[string]any, bool) {
	record, ok := value.(map[string]any)
	if !ok || record == nil {
		return nil, false
	}
	return record, true
}

func mcpStringRecord(value any) (map[string]string, bool) {
	record, ok := mcpRecord(value)
	if !ok {
		return nil, false
	}
	out := make(map[string]string, len(record))
	for key, entry := range record {
		text, isString := entry.(string)
		if !isString {
			return nil, false
		}
		out[key] = text
	}
	return out, true
}

func mcpStringArray(value any) ([]string, bool) {
	entries, ok := value.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		text, isString := entry.(string)
		if !isString {
			return nil, false
		}
		out = append(out, text)
	}
	return out, true
}

func mcpNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	}
	return 0, false
}

// isString reports whether a decoded JSON value is a string (upstream
// typeof value === "string").
func isString(value any) bool {
	_, ok := value.(string)
	return ok
}

func isBool(value any) bool {
	_, ok := value.(bool)
	return ok
}

// orderedKeys returns the record's keys in the given file order first, then any
// remaining keys sorted. Go maps have no insertion order, so callers that hold
// the config file pass the document order (upstream walks Object.entries).
func orderedKeys[V any](record map[string]V, order []string) []string {
	if len(order) == 0 {
		return sortedKeys(record)
	}
	seen := make(map[string]bool, len(record))
	keys := make([]string, 0, len(record))
	for _, key := range order {
		if _, ok := record[key]; !ok || seen[key] {
			continue
		}
		seen[key] = true
		keys = append(keys, key)
	}
	for _, key := range sortedKeys(record) {
		if !seen[key] {
			keys = append(keys, key)
		}
	}
	return keys
}

func sortedKeys[V any](record map[string]V) []string {
	keys := make([]string, 0, len(record))
	for key := range record {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
