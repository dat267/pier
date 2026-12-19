package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Port of the AWS resolution and error handling in
// api/bedrock-converse-stream.ts (region/credential/bearer resolution, the
// endpoint decision, error formatting, reserved headers, and stop reasons).

// BedrockOptions are the Bedrock Converse stream options (upstream
// BedrockOptions).
type BedrockOptions struct {
	StreamOptions
	// Region overrides the resolved AWS region.
	Region string
	// Profile selects an AWS profile for credentials.
	Profile string
	// ToolChoice is "auto" | "any" | "none" or a named tool.
	ToolChoice string
	// ToolChoiceName names the tool for a forced tool choice.
	ToolChoiceName string
	// Reasoning is the thinking level.
	Reasoning ThinkingLevel
	// ThinkingBudgets are custom token budgets per thinking level.
	ThinkingBudgets *ThinkingBudgets
	// InterleavedThinking enables Claude 4.x interleaved thinking.
	InterleavedThinking *bool
	// ThinkingDisplay is "summarized" (default) or "omitted".
	ThinkingDisplay string
	// RequestMetadata attaches cost-allocation tags to the request.
	RequestMetadata map[string]string
	// RequestMetadataOrder retains the input JSON key order when known.
	RequestMetadataOrder []string `json:"-"`
	// BearerToken uses Bedrock API-key authentication instead of SigV4.
	BearerToken string
}

func (o *BedrockOptions) UnmarshalJSON(data []byte) error {
	type optionsAlias BedrockOptions
	var decoded optionsAlias
	if err := json.Unmarshal(data, &decoded); err != nil {
		// A member of the wrong type (a numeric requestMetadata value, say) took
		// the whole option set with it, so the region and bearer token were lost
		// and the request went out unpinned and unauthenticated. The reference
		// passes requestMetadata through unvalidated and lets the service reject
		// it, so one bad member must not cost the others: decode what fits and
		// skip the rest.
		decoded = optionsAlias{}
		if tolerant, ok := decodeBedrockOptionsMemberWise(data); ok {
			decoded = optionsAlias(tolerant)
		} else {
			return err
		}
	}
	*o = BedrockOptions(decoded)
	o.RequestMetadataOrder = jsonObjectPropertyKeys(data, "requestMetadata")
	return nil
}

// decodeBedrockOptionsMemberWise decodes each top-level member on its own,
// skipping the ones the typed struct cannot hold.
func decodeBedrockOptionsMemberWise(data []byte) (BedrockOptions, bool) {
	type optionsAlias BedrockOptions
	var out optionsAlias
	var members map[string]json.RawMessage
	if json.Unmarshal(data, &members) != nil || members == nil {
		return BedrockOptions{}, false
	}
	for name, raw := range members {
		wrapped, err := MarshalJSON(map[string]json.RawMessage{name: raw})
		if err != nil {
			continue
		}
		// Decode into the alias, which has no UnmarshalJSON, so this cannot
		// re-enter the method.
		_ = json.Unmarshal(wrapped, &out)
	}
	return BedrockOptions(out), true
}

// BEDROCK_ERROR_PREFIXES maps AWS SDK exception names to their human-readable
// prefixes (upstream keeps the legacy prefix format for downstream matching).
var bedrockErrorPrefixes = map[string]string{
	"InternalServerException":     "Internal server error",
	"ModelStreamErrorException":   "Model stream error",
	"ValidationException":         "Validation error",
	"ThrottlingException":         "Throttling error",
	"ServiceUnavailableException": "Service unavailable",
}

// BedrockDataRetentionDocsURL is the data-retention troubleshooting link.
const BedrockDataRetentionDocsURL = "https://docs.aws.amazon.com/bedrock/latest/userguide/data-retention.html"

// FormatBedrockError renders a Bedrock failure with its stable prefix
// (upstream formatBedrockError).
func FormatBedrockError(err error) string {
	if err == nil {
		return ""
	}
	norm := NormalizeProviderError(err)
	core := norm.Message
	if !norm.MessageCarriesBody && norm.Status != 0 && norm.Body != "" {
		core = fmt.Sprintf("%d: %s", norm.Status, norm.Body)
	}
	hint := ""
	if strings.Contains(strings.ToLower(core), "data retention mode") {
		hint = " See " + BedrockDataRetentionDocsURL + " for supported data retention modes."
	}
	if providerErr, ok := errors.AsType[*ProviderError](err); ok {
		// Only modeled Bedrock service exceptions get the prefix treatment; a
		// transport name such as TimeoutError falls through to the plain
		// message (upstream checks the SDK exception base class). The SDK's
		// base exception for an unmodeled REST error is named Unknown.
		if strings.HasSuffix(providerErr.Code, "Exception") || providerErr.Code == "Unknown" {
			prefix := providerErr.Code
			if mapped, ok := bedrockErrorPrefixes[providerErr.Code]; ok {
				prefix = mapped
			}
			return prefix + ": " + core + hint
		}
	}
	return core + hint
}

// maxBedrockDiagnosticValueChars bounds diagnostic values; over-long values are
// dropped rather than truncated.
const maxBedrockDiagnosticValueChars = 200

// NormalizeBedrockDiagnosticValue trims a diagnostic string, dropping empty and
// over-long values.
func NormalizeBedrockDiagnosticValue(value string) (string, bool) {
	trimmed := JSTrim(value)
	if trimmed == "" || JSLength(trimmed) > maxBedrockDiagnosticValueChars {
		return "", false
	}
	return trimmed, true
}

// BedrockErrorCode extracts the modeled exception name from an error (upstream
// extractBedrockErrorCode: only names ending in "Exception" qualify).
func BedrockErrorCode(err error) (string, bool) {
	if err == nil {
		return "", false
	}
	if providerErr, ok := errors.AsType[*ProviderError](err); ok && providerErr.Code != "" {
		if strings.HasSuffix(providerErr.Code, "Exception") {
			return NormalizeBedrockDiagnosticValue(providerErr.Code)
		}
		return "", false
	}
	return "", false
}

// BedrockFailureDetails is the structured diagnostic payload for a failure.
type BedrockFailureDetails struct {
	Status    *int   `json:"status,omitempty"`
	ErrorCode string `json:"errorCode,omitempty"`
	RequestID string `json:"requestId,omitempty"`
}

// AppendBedrockFailureDiagnostic records a bedrock_response_failure diagnostic
// when any detail is known (upstream appendBedrockFailureDiagnostic).
func AppendBedrockFailureDiagnostic(output *AssistantMessage, err error, fallbackRequestID string) {
	details := BedrockFailureDetails{}
	// A modeled stream exception carries the SDK's `$metadata`, httpStatusCode
	// 200 included, so the status is recorded as observed
	// (ai/testdata/bedrock-errors pins the reference's own output).
	if providerErr, ok := errors.AsType[*ProviderError](err); ok && providerErr.Status != 0 {
		status := providerErr.Status
		details.Status = &status
	}
	if code, ok := BedrockErrorCode(err); ok {
		details.ErrorCode = code
	}
	requestID := fallbackRequestID
	if normalized, ok := NormalizeBedrockDiagnosticValue(requestID); ok {
		details.RequestID = normalized
	}
	if details.Status == nil && details.ErrorCode == "" && details.RequestID == "" {
		return
	}
	encoded, marshalErr := MarshalJSON(details)
	if marshalErr != nil {
		return
	}
	AppendAssistantMessageDiagnostic(output, CreateAssistantMessageDiagnostic(
		"bedrock_response_failure", nil, encoded))
}

// BedrockReservedHeadersExact are the header names SigV4/auth own.
var bedrockReservedHeadersExact = map[string]bool{"authorization": true, "host": true}

// IsReservedBedrockHeader reports whether caller headers may not override a
// header (upstream isReservedHeader).
func IsReservedBedrockHeader(key string) bool {
	lower := strings.ToLower(key)
	return strings.HasPrefix(lower, "x-amz-") || bedrockReservedHeadersExact[lower]
}

// GetConfiguredBedrockRegion resolves the region from options and env
// (upstream getConfiguredBedrockRegion).
func GetConfiguredBedrockRegion(options *BedrockOptions) string {
	if options != nil && options.Region != "" {
		return options.Region
	}
	var env ProviderEnv
	if options != nil {
		env = options.Env
	}
	if value, ok := GetProviderEnvValue("AWS_REGION", env); ok {
		return value
	}
	if value, ok := GetProviderEnvValue("AWS_DEFAULT_REGION", env); ok {
		return value
	}
	return ""
}

// GetConfiguredBedrockCredentials reads explicit env credentials (upstream
// getConfiguredBedrockCredentials).
func GetConfiguredBedrockCredentials(env ProviderEnv) (AWSCredentials, bool) {
	accessKeyID, ok := GetProviderEnvValue("AWS_ACCESS_KEY_ID", env)
	if !ok {
		return AWSCredentials{}, false
	}
	secret, ok := GetProviderEnvValue("AWS_SECRET_ACCESS_KEY", env)
	if !ok {
		return AWSCredentials{}, false
	}
	sessionToken, _ := GetProviderEnvValue("AWS_SESSION_TOKEN", env)
	return AWSCredentials{AccessKeyID: accessKeyID, SecretAccessKey: secret, SessionToken: sessionToken}, true
}

// GetStandardBedrockEndpointRegion extracts the region from a standard Bedrock
// runtime hostname (upstream getStandardBedrockEndpointRegion).
func GetStandardBedrockEndpointRegion(baseURL string) string {
	if baseURL == "" {
		return ""
	}
	parsed, err := parseURLHost(baseURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(parsed)
	prefix := "bedrock-runtime"
	if !strings.HasPrefix(host, prefix) {
		return ""
	}
	rest := strings.TrimPrefix(host, prefix)
	rest = strings.TrimPrefix(rest, "-fips")
	if !strings.HasPrefix(rest, ".") {
		return ""
	}
	rest = strings.TrimPrefix(rest, ".")
	// The host must end with the runtime suffix: upstream's regex is anchored
	// (`\.amazonaws\.com(?:\.cn)?$`), so a proxy host that merely contains
	// ".amazonaws.com" is a custom endpoint, not a standard one.
	var region string
	switch {
	case strings.HasSuffix(rest, ".amazonaws.com.cn"):
		region = strings.TrimSuffix(rest, ".amazonaws.com.cn")
	case strings.HasSuffix(rest, ".amazonaws.com"):
		region = strings.TrimSuffix(rest, ".amazonaws.com")
	}
	if !isLowerAlnumDash(region) {
		return ""
	}
	return region
}

func parseURLHost(baseURL string) (string, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	return parsed.Hostname(), nil
}

func isLowerAlnumDash(value string) bool {
	for _, char := range value {
		switch {
		case char >= 'a' && char <= 'z', char >= '0' && char <= '9', char == '-':
		default:
			return false
		}
	}
	return value != ""
}

// ShouldUseExplicitBedrockEndpoint decides whether the model base URL is a
// custom endpoint that must be pinned (upstream
// shouldUseExplicitBedrockEndpoint).
func ShouldUseExplicitBedrockEndpoint(baseURL, configuredRegion string, hasAmbientConfiguredProfile bool) bool {
	if GetStandardBedrockEndpointRegion(baseURL) == "" {
		return true
	}
	return configuredRegion == "" && !hasAmbientConfiguredProfile
}

// IsGovCloudBedrockTarget reports whether a region or model id targets GovCloud
// (upstream isGovCloudBedrockTarget).
func IsGovCloudBedrockTarget(model *Model, options *BedrockOptions) bool {
	region := GetConfiguredBedrockRegion(options)
	if strings.HasPrefix(strings.ToLower(region), "us-gov-") {
		return true
	}
	if model == nil {
		return false
	}
	modelID := strings.ToLower(model.ID)
	return strings.HasPrefix(modelID, "us-gov.") || strings.HasPrefix(modelID, "arn:aws-us-gov:")
}

// ResolveAWSProfileRegion loads the region for a named profile from the shared
// AWS config file (upstream delegates to the SDK's default region chain).
func ResolveAWSProfileRegion(profile string, env ProviderEnv) string {
	if profile == "" {
		return ""
	}
	configPath := GetProviderEnvValueOr("AWS_CONFIG_FILE", env)
	if configPath == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		configPath = filepath.Join(home, ".aws", "config")
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return ""
	}
	sections := parseAWSINI(string(raw))
	for _, name := range []string{"profile " + profile, profile} {
		if values, ok := sections[name]; ok && values["region"] != "" {
			return values["region"]
		}
	}
	return ""
}

// resolveAWSSharedConfigSetting reads a shared config setting for a profile,
// with the config file overriding the credentials file (Smithy
// loadSharedConfigFiles and fromSharedConfigFiles). Profile selection and the
// max_attempts/retry_mode fallback chains live at the call site.
func resolveAWSSharedConfigSetting(profile, key string, env ProviderEnv) (string, bool) {
	credentialsPath := GetProviderEnvValueOr("AWS_SHARED_CREDENTIALS_FILE", env)
	configPath := GetProviderEnvValueOr("AWS_CONFIG_FILE", env)
	if home, err := os.UserHomeDir(); err == nil {
		if credentialsPath == "" {
			credentialsPath = filepath.Join(home, ".aws", "credentials")
		}
		if configPath == "" {
			configPath = filepath.Join(home, ".aws", "config")
		}
	}
	if configValue, ok := readAWSINISetting(configPath, profile, key); ok {
		return configValue, true
	}
	return readAWSINISetting(credentialsPath, profile, key)
}

// readAWSINISetting returns one setting from a profile's section, accepting
// both the config file's "profile <name>" and legacy "<name>" section names.
func readAWSINISetting(path, profile, key string) (string, bool) {
	if path == "" {
		return "", false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	sections := parseAWSINI(string(raw))
	for _, name := range []string{"profile " + profile, profile} {
		values, ok := sections[name]
		if !ok {
			continue
		}
		if value, present := values[key]; present {
			return value, true
		}
	}
	return "", false
}

// ResolveAWSProfileCredentials loads credentials for a named profile from
// ~/.aws/credentials and ~/.aws/config (upstream delegates to the SDK's default
// chain; the Go port implements the file-based subset).
func ResolveAWSProfileCredentials(profile string, env ProviderEnv) (AWSCredentials, bool) {
	if profile == "" {
		return AWSCredentials{}, false
	}
	for _, path := range awsConfigPaths(env) {
		credentials, ok := readAWSProfileFile(path, profile)
		if ok {
			return credentials, true
		}
	}
	return AWSCredentials{}, false
}

// awsConfigPaths lists the files to search for a profile's credentials, in
// precedence order. The two path variables are independent, exactly as Smithy's
// getCredentialsFilepath and getConfigFilepath resolve them, and
// loadSharedConfigFiles always reads both files, so setting one variable must
// not drop the other file (D719).
func awsConfigPaths(env ProviderEnv) []string {
	home, err := os.UserHomeDir()
	if err != nil {
		// Without a home directory only an explicit path can name a file.
		var explicit []string
		if shared := GetProviderEnvValueOr("AWS_SHARED_CREDENTIALS_FILE", env); shared != "" {
			explicit = append(explicit, shared)
		}
		if config := GetProviderEnvValueOr("AWS_CONFIG_FILE", env); config != "" {
			explicit = append(explicit, config)
		}
		return explicit
	}
	credentials := GetProviderEnvValueOr("AWS_SHARED_CREDENTIALS_FILE", env)
	if credentials == "" {
		credentials = filepath.Join(home, ".aws", "credentials")
	}
	config := GetProviderEnvValueOr("AWS_CONFIG_FILE", env)
	if config == "" {
		config = filepath.Join(home, ".aws", "config")
	}
	return []string{credentials, config}
}

// readAWSProfileFile reads one INI file for a profile's credentials. The config
// file prefixes profile sections with "profile ".
func readAWSProfileFile(path, profile string) (AWSCredentials, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return AWSCredentials{}, false
	}
	sections := parseAWSINI(string(raw))
	for _, name := range []string{profile, "profile " + profile} {
		values, ok := sections[name]
		if !ok {
			continue
		}
		accessKeyID := firstNonEmpty(values["aws_access_key_id"], values["aws_access_key"])
		secret := firstNonEmpty(values["aws_secret_access_key"], values["aws_secret_key"])
		if accessKeyID == "" || secret == "" {
			return AWSCredentials{}, false
		}
		return AWSCredentials{
			AccessKeyID: accessKeyID, SecretAccessKey: secret,
			SessionToken: values["aws_session_token"],
		}, true
	}
	return AWSCredentials{}, false
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// parseAWSINI parses the simple INI subset AWS config files use.
func parseAWSINI(content string) map[string]map[string]string {
	sections := map[string]map[string]string{}
	current := ""
	for line := range strings.SplitSeq(content, "\n") {
		trimmed := stripAWSINIComment(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			current = JSTrim(trimmed[1 : len(trimmed)-1])
			if sections[current] == nil {
				sections[current] = map[string]string{}
			}
			continue
		}
		if current == "" {
			continue
		}
		index := strings.Index(trimmed, "=")
		if index <= 0 {
			continue
		}
		key := strings.ToLower(JSTrim(trimmed[:index]))
		value := JSTrim(trimmed[index+1:])
		sections[current][key] = value
	}
	return sections
}

// stripAWSINIComment matches Smithy parseIni's
// iniLine.split(/(^|\s)[;#]/)[0].trim(): a comment starts at a line-leading
// or whitespace-preceded # or ; and the rest of the line is ignored.
func stripAWSINIComment(line string) string {
	prev := rune(0)
	hasPrev := false
	for index, char := range line {
		if (char == '#' || char == ';') && (!hasPrev || IsJSSpace(prev)) {
			line = line[:index]
			break
		}
		prev = char
		hasPrev = true
	}
	return JSTrim(line)
}

// ResolveBedrockBearerToken resolves the bearer token for Bedrock API-key auth
// (upstream bearerToken resolution).
func ResolveBedrockBearerToken(options *BedrockOptions) (string, bool, bool) {
	var env ProviderEnv
	if options != nil {
		env = options.Env
	}
	skipAuth, _ := GetProviderEnvValue("AWS_BEDROCK_SKIP_AUTH", env)
	if options != nil && (options.BearerToken != "" || options.APIKey != "") {
		token := options.BearerToken
		if token == "" {
			token = options.APIKey
		}
		return token, token != "" && skipAuth != "1", skipAuth == "1"
	}
	envToken, _ := GetProviderEnvValue("AWS_BEARER_TOKEN_BEDROCK", env)
	return envToken, envToken != "" && skipAuth != "1", skipAuth == "1"
}

// MapBedrockStopReason maps a Bedrock stop reason (upstream mapStopReason).
func MapBedrockStopReason(reason string) (StopReason, string) {
	switch reason {
	case "end_turn", "stop_sequence":
		return StopStop, ""
	case "max_tokens", "model_context_window_exceeded":
		return StopLength, ""
	case "tool_use":
		return StopToolUse, ""
	default:
		if reason != "" {
			return StopError, "Provider stopped with: " + reason
		}
		return StopError, ""
	}
}

// ResolveBedrockRegion implements the reference's region resolution order
// (bedrock-converse-stream.ts): an ARN-embedded region wins, then the
// configured option/env region, then the endpoint region when the endpoint is
// explicit. Only then does the profile decide, standing in for the SDK's
// default chain, and finally us-east-1. The profile must not outrank the
// endpoint region: the reference sets the client region before the SDK ever
// consults the profile, so a standard endpoint with a profile whose region
// differs signs the request for the endpoint's region.
func ResolveBedrockRegion(model *Model, options *BedrockOptions, configuredRegion, endpointRegion string, useExplicitEndpoint, hasAmbientConfiguredProfile bool) string {
	if model != nil {
		if arnRegion := bedrockARNRegion(model.ID); arnRegion != "" {
			return arnRegion
		}
	}
	if configuredRegion != "" {
		return configuredRegion
	}
	if endpointRegion != "" && useExplicitEndpoint {
		return endpointRegion
	}
	if !hasAmbientConfiguredProfile {
		return "us-east-1"
	}
	profile := ""
	var env ProviderEnv
	if options != nil {
		env = options.Env
		profile = options.Profile
		if profile == "" {
			profile = GetProviderEnvValueOr("AWS_PROFILE", options.Env)
		}
	}
	if profileRegion := ResolveAWSProfileRegion(profile, env); profileRegion != "" {
		return profileRegion
	}
	return ""
}

// bedrockARNRegion extracts the region from an inference-profile ARN.
// bedrockARNRegionPattern is the reference's inference-profile ARN match
// (bedrock-converse-stream.ts:213): the partition suffix is [a-z0-9-]+, and the
// region is a whole [a-z0-9-]+ run that the next ":" must follow.
var bedrockARNRegionPattern = regexp.MustCompile(`^arn:aws(?:-[a-z0-9-]+)?:bedrock:([a-z0-9-]+):`)

// bedrockARNRegion extracts the region from an inference-profile ARN, or "" when
// the id is not one.
func bedrockARNRegion(modelID string) string {
	match := bedrockARNRegionPattern.FindStringSubmatch(modelID)
	if match == nil {
		return ""
	}
	return match[1]
}
