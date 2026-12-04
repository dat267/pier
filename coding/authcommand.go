package coding

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/dat267/pier/ai"
)

// Port of cli/auth-command.ts, cli/auth-check.ts, cli/credential-print.ts, and
// main.ts's runAuthCommand: `pi auth check|print-api-key|print-bearer-token`.

// AuthCommandKind is one `pi auth` subcommand.
type AuthCommandKind string

const (
	AuthCommandCheck            AuthCommandKind = "check"
	AuthCommandPrintAPIKey      AuthCommandKind = "api_key"
	AuthCommandPrintBearerToken AuthCommandKind = "bearer_token"
	AuthCommandLogout           AuthCommandKind = "logout"
	AuthCommandLogin            AuthCommandKind = "login"
)

// AuthCommand is a parsed `pi auth` invocation. Args are the remaining
// arguments after the subcommand, parsed by ParseArgs.
type AuthCommand struct {
	Kind        AuthCommandKind
	Args        []string
	JSON        bool
	Credentials bool
	NoRefresh   bool
	MinExpiryMS *int64
}

// AuthCommandError is a user-facing auth-command failure.
type AuthCommandError struct{ Message string }

func (e *AuthCommandError) Error() string { return e.Message }

func authCommandName(kind AuthCommandKind) string {
	switch kind {
	case AuthCommandCheck:
		return "auth check"
	case AuthCommandPrintAPIKey:
		return "auth print-api-key"
	default:
		return "auth print-bearer-token"
	}
}

func authCommandUsage(appName string, kind AuthCommandKind) string {
	switch kind {
	case AuthCommandCheck:
		return fmt.Sprintf("%s auth check --provider <provider> [--json] [--credentials] [--no-refresh]", appName)
	case AuthCommandPrintAPIKey:
		return fmt.Sprintf("%s auth print-api-key --provider <provider> [--model <model>]", appName)
	case AuthCommandLogout:
		return fmt.Sprintf("%s auth logout <provider>", appName)
	case AuthCommandLogin:
		return AuthLoginUsage(appName)
	default:
		return fmt.Sprintf("%s auth print-bearer-token --provider <provider> [--model <model>] [--min-expiry <duration>]", appName)
	}
}

// IsAuthCommandHelp reports whether the invocation asks for auth help.
func IsAuthCommandHelp(args []string) bool {
	if len(args) == 0 || args[0] != "auth" {
		return false
	}
	if len(args) == 1 || args[1] == "help" {
		return true
	}
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			return true
		}
	}
	return false
}

// PrintAuthCommandHelp renders the `pi auth` usage text.
func PrintAuthCommandHelp(appName string) string {
	return fmt.Sprintf(`Usage:
  %[1]s auth login <provider> [--api-key] [--no-browser]
  %[1]s auth logout <provider>
  %[1]s auth print-api-key [--provider <provider>] [--model <model>]
  %[1]s auth print-bearer-token [--provider <provider>] [--model <model>] [--min-expiry <duration>]
  %[1]s auth check [--provider <provider>] [--model <model>] [--json] [--credentials] [--no-refresh]

Log in to and out of model providers, print their credentials for external clients, or check that they are ready.
Credentials are stored in ~/.pi/agent/auth.json.

Commands:
  login <provider>        Sign in with an account in the browser, or save an API key, then exit
  logout <provider>       Remove the stored credentials; environment variables and models.json stay
  print-api-key           Print the resolved API key
  print-bearer-token      Print a resolved OAuth bearer token (refreshes if expired)
  check                   Print ready, not_ready, or invalid; exit with 0, 1, or 2

Options for print-api-key, print-bearer-token, and check (at least one is required):
  --provider <provider>   Resolve credentials for a provider
  --model <model>         Resolve credentials from a model

Options for login:
  --api-key               Save an API key instead of signing in with an account
  --no-browser            Do not open a browser; use another sign-in method, e.g. device code

Other options:
  --min-expiry <duration> Minimum remaining token lifetime for print-bearer-token, e.g. 30m or 1h
  --json                  Print the check result as JSON
  --credentials           Emit the credential from check, or include it in JSON output
  --no-refresh            Do not refresh expired OAuth credentials during check`, appName)
}

// Upstream tests the raw arg with /^(\d+)(ms|s|m|h)$/iu: the unit is
// case-insensitive, but surrounding whitespace is rejected.
var authMinExpiryPattern = regexp.MustCompile(`(?i)^(\d+)(ms|s|m|h)$`)

// parseAuthMinExpiry parses a duration such as 30m or 1h into milliseconds.
func parseAuthMinExpiry(value string) (int64, bool) {
	match := authMinExpiryPattern.FindStringSubmatch(value)
	if match == nil {
		return 0, false
	}
	amount, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	multiplier := int64(3_600_000)
	switch match[2] {
	case "ms":
		multiplier = 1
	case "s":
		multiplier = 1000
	case "m":
		multiplier = 60_000
	}
	const maxInt64 = int64(1<<63 - 1)
	if err != nil || amount > maxInt64/multiplier {
		// The reference multiplies JavaScript numbers, so digits past 2^53
		// yield a float (9223372036854775807ms becomes 9223372036854776000, and
		// 999999999999999999999h becomes 3.6e27). Saturating keeps the same
		// outcome: no token's remaining life can reach either value, so the
		// credential is rejected as too short-lived either way.
		return maxInt64, true
	}
	return amount * multiplier, true
}

// parseAuthCommandNamed parses `<appName> auth ...` (upstream
// parseAuthCommand); nil means the invocation is not an auth command.
func parseAuthCommandNamed(appName string, args []string) (*AuthCommand, error) {
	if len(args) == 0 || args[0] != "auth" {
		return nil, nil
	}
	var kind AuthCommandKind
	if len(args) > 1 {
		switch args[1] {
		case "check":
			kind = AuthCommandCheck
		case "print-api-key":
			kind = AuthCommandPrintAPIKey
		case "print-bearer-token":
			kind = AuthCommandPrintBearerToken
		case "logout":
			// main.ts handles `auth logout` (and `auth login`) before it calls
			// parseAuthCommand, and each parses its own flags, so the shared loop
			// below never sees them (D590).
			kind = AuthCommandLogout
		case "login":
			kind = AuthCommandLogin
		}
	}
	if kind == "" {
		name := ""
		if len(args) > 1 {
			name = args[1]
		}
		return nil, &AuthCommandError{Message: fmt.Sprintf(
			`Unknown auth command "%s". Use "%s auth login", "%s auth logout", "%s auth print-api-key", "%s auth print-bearer-token", or "%s auth check".`,
			name, appName, appName, appName, appName, appName)}
	}
	command := &AuthCommand{Kind: kind}
	for index := 2; index < len(args); index++ {
		arg := args[index]
		if arg == "--min-expiry" {
			if kind != AuthCommandPrintBearerToken {
				return nil, &AuthCommandError{Message: "--min-expiry is only supported by print-bearer-token"}
			}
			index++
			var value string
			if index < len(args) {
				value = args[index]
			}
			milliseconds, ok := parseAuthMinExpiry(value)
			if !ok {
				return nil, &AuthCommandError{Message: "--min-expiry must use a duration such as 30m or 1h"}
			}
			command.MinExpiryMS = &milliseconds
			continue
		}
		if arg == "--json" || arg == "--credentials" || arg == "--no-refresh" {
			if kind != AuthCommandCheck {
				return nil, &AuthCommandError{Message: arg + " is only supported by auth check"}
			}
			switch arg {
			case "--json":
				command.JSON = true
			case "--credentials":
				command.Credentials = true
			case "--no-refresh":
				command.NoRefresh = true
			}
			continue
		}
		command.Args = append(command.Args, arg)
	}
	return command, nil
}

// validateAuthCommandArgs extracts --provider/--model and rejects everything
// else (upstream validateAuthCommandArgs).
func validateAuthCommandArgs(args *Args, kind AuthCommandKind) (string, string, error) {
	// String.prototype.trim, not strings.TrimSpace: JS strips U+FEFF and keeps
	// U+0085, and this decides which credential is looked up (D720).
	provider := ai.JSTrim(derefString(args.Provider))
	model := ai.JSTrim(derefString(args.Model))
	if len(args.UnknownFlags) > 0 {
		option := args.firstUnknownFlag()
		return "", "", &AuthCommandError{Message: fmt.Sprintf("Unknown option --%s for \"%s\".", option, authCommandName(kind))}
	}
	if args.APIKey != nil || len(args.Messages) > 0 || len(args.FileArgs) > 0 {
		return "", "", &AuthCommandError{Message: "Auth commands only accept --provider and --model"}
	}
	if kind == AuthCommandCheck {
		if provider == "" && model == "" {
			return "", "", &AuthCommandError{Message: "Auth checks require --provider <provider> or --model <model>"}
		}
		return provider, model, nil
	}
	if provider == "" && model == "" {
		return "", "", &AuthCommandError{Message: "Credential printing requires --provider <provider> or --model <model>"}
	}
	return provider, model, nil
}

// withoutOfflineFlag drops --offline: the flag is applied from the raw argv
// before the auth commands run, as main.ts does.
func withoutOfflineFlag(args []string) []string {
	filtered := make([]string, 0, len(args))
	for _, arg := range args {
		if arg == "--offline" {
			continue
		}
		filtered = append(filtered, arg)
	}
	return filtered
}

// bearerTokenPattern is the reference's /^Bearer\s+(.+)$/iu. ai.JSWhitespaceClass
// replaces the ASCII-only RE2 \s so a credential separated by a Unicode space
// still parses (CR-069).
var bearerTokenPattern = regexp.MustCompile(`(?i)^Bearer[` + ai.JSWhitespaceClass + `]+(.+)$`)

// GetAuthCredential extracts the printable credential from a resolved auth
// result: the API key, else a Bearer Authorization header (upstream
// getAuthCredential).
func GetAuthCredential(auth *ai.AuthResult) string {
	if auth == nil {
		return ""
	}
	if auth.Auth.APIKey != "" {
		return auth.Auth.APIKey
	}
	for name, value := range auth.Auth.Headers {
		if !strings.EqualFold(name, "authorization") || value == nil {
			continue
		}
		if match := bearerTokenPattern.FindStringSubmatch(*value); match != nil {
			return match[1]
		}
	}
	return ""
}

// Auth check statuses and reasons (upstream AuthCheckStatus/AuthCheckReason).
const (
	AuthCheckReady    = "ready"
	AuthCheckNotReady = "not_ready"
	AuthCheckInvalid  = "invalid"

	AuthReasonProviderNotFound         = "provider_not_found"
	AuthReasonCredentialsNotConfigured = "credentials_not_configured"
	AuthReasonCredentialNotAvailable   = "credential_not_available"
	AuthReasonInvalidState             = "invalid_state"
)

// AuthCheckResult is one `auth check` outcome.
type AuthCheckResult struct {
	Status   string `json:"status"`
	Provider string `json:"provider"`
	Reason   string `json:"reason,omitempty"`
	AuthType string `json:"authType,omitempty"`
}

// CheckProviderAuth checks a provider's auth readiness (upstream
// checkProviderAuth).
func CheckProviderAuth(args *Args, runtime *ModelRuntime, refresh bool) (AuthCheckResult, error) {
	cliProvider, cliModel, err := validateAuthCommandArgs(args, AuthCommandCheck)
	if err != nil {
		return AuthCheckResult{}, err
	}
	provider := cliProvider
	if cliModel != "" {
		resolved := ResolveCliModel(ResolveCliModelOptions{CLIProvider: cliProvider, CLIModel: cliModel, ModelRuntime: runtime})
		if resolved.Error != "" || resolved.Model == nil {
			message := resolved.Error
			if message == "" {
				message = fmt.Sprintf("Unable to resolve model \"%s\"", cliModel)
			}
			return AuthCheckResult{}, &AuthCommandError{Message: message}
		}
		provider = resolved.Model.Provider
	}
	if provider == "" {
		return AuthCheckResult{}, &AuthCommandError{Message: "Unable to resolve an auth provider"}
	}
	if runtime.GetError() != "" {
		return AuthCheckResult{Status: AuthCheckInvalid, Provider: provider, Reason: AuthReasonInvalidState}, nil
	}
	if runtime.GetProvider(provider) == nil {
		return AuthCheckResult{Status: AuthCheckNotReady, Provider: provider, Reason: AuthReasonProviderNotFound}, nil
	}
	check, err := runtime.CheckAuth(context.Background(), provider)
	if err != nil {
		return AuthCheckResult{Status: AuthCheckInvalid, Provider: provider, Reason: AuthReasonInvalidState}, nil
	}
	if check == nil {
		return AuthCheckResult{Status: AuthCheckNotReady, Provider: provider, Reason: AuthReasonCredentialsNotConfigured}, nil
	}
	if refresh {
		auth, err := runtime.GetAuth(provider, nil)
		if err != nil {
			return AuthCheckResult{Status: AuthCheckInvalid, Provider: provider, Reason: AuthReasonInvalidState}, nil
		}
		if auth == nil {
			return AuthCheckResult{Status: AuthCheckNotReady, Provider: provider, Reason: AuthReasonCredentialsNotConfigured}, nil
		}
	}
	return AuthCheckResult{Status: AuthCheckReady, Provider: provider, AuthType: check.Type}, nil
}

// GetProviderCredential returns a provider's credential, preferring the stored
// OAuth access token when not refreshing (upstream getProviderCredential).
func GetProviderCredential(providerID string, runtime *ModelRuntime, credentials ai.CredentialStore, refresh bool) (string, error) {
	credential, err := credentials.Read(context.Background(), providerID)
	if err != nil {
		return "", err
	}
	if !refresh && credential != nil && credential.Type == ai.CredentialOAuth && credential.OAuth != nil {
		return credential.OAuth.Access, nil
	}
	auth, err := runtime.GetAuth(providerID, nil)
	if err != nil {
		return "", err
	}
	return GetAuthCredential(auth), nil
}

const defaultBearerTokenMinExpiryMS = int64(30 * 60_000)

// ResolveCredentialForPrint resolves one configured provider credential
// (upstream resolveCredentialForPrint).
func ResolveCredentialForPrint(args *Args, runtime *ModelRuntime, kind AuthCommandKind, minExpiryMS *int64) (string, error) {
	cliProvider, cliModel, err := validateAuthCommandArgs(args, kind)
	if err != nil {
		return "", err
	}
	infos, err := runtime.ListCredentials(context.Background())
	if err != nil {
		return "", err
	}
	credentialTypes := map[string]ai.CredentialType{}
	for _, info := range infos {
		credentialTypes[info.ProviderID] = info.Type
	}
	type printTarget struct {
		id    string
		model *ai.Model
	}
	var providers []printTarget
	if cliProvider != "" {
		provider := runtime.GetProvider(cliProvider)
		if provider == nil {
			return "", &AuthCommandError{Message: fmt.Sprintf(`Unknown provider "%s". Use --list-models to see available providers.`, cliProvider)}
		}
		if cliModel != "" {
			resolved := ResolveCliModel(ResolveCliModelOptions{CLIProvider: provider.ID, CLIModel: cliModel, ModelRuntime: runtime})
			if resolved.Error != "" || resolved.Model == nil {
				message := cmp.Or(resolved.Error, "Unable to resolve the requested provider/model")
				return "", &AuthCommandError{Message: message}
			}
			providers = append(providers, printTarget{id: provider.ID, model: resolved.Model})
		} else {
			providers = append(providers, printTarget{id: provider.ID})
		}
	} else {
		// Upstream v1.4.0 #10913: the shared resolver restricts matches to
		// catalog models of configured providers, so an uncatalogued model id
		// on another configured provider does not count as a match.
		models := runtime.GetModels("")
		for _, provider := range runtime.GetProviders() {
			// A stored credential is one way to own a model; an environment key or an
			// apiKey in models.json is another. Filtering on ListCredentials alone
			// skipped those providers, so `--model` failed with "Model not found"
			// while `--provider` printed the key fine (pi v1.8.0 e1efbcd64,
			// cli/credential-print.ts). credentialTypes still decides the credential
			// *type* for the later OAuth/api-key split.
			if _, ok := credentialTypes[provider.ID]; !ok && !runtime.HasConfiguredAuth(provider.ID) {
				continue
			}
			resolved := ResolveModelReference(
				ModelReferenceRequest{Text: cliModel, Provider: provider.ID, ThinkingSuffix: thinkingSuffixStrict, Fuzzy: true},
				models,
				func(string) bool { return true },
			)
			if resolved.Status == "resolved" {
				providers = append(providers, printTarget{id: provider.ID, model: resolved.Model})
			}
		}
		if len(providers) == 0 {
			return "", &AuthCommandError{Message: fmt.Sprintf(`Model "%s" not found. Use --list-models to see available models.`, cliModel)}
		}
	}

	type resolvedCredential struct {
		providerID string
		value      string
	}
	var credentials []resolvedCredential
	for _, provider := range providers {
		credentialType := credentialTypes[provider.id]
		if kind == AuthCommandPrintAPIKey && credentialType == ai.CredentialOAuth {
			continue
		}
		if kind == AuthCommandPrintBearerToken && credentialType != ai.CredentialOAuth {
			continue
		}
		var overrides *ModelRuntimeAuthOverrides
		if kind == AuthCommandPrintBearerToken {
			validity := defaultBearerTokenMinExpiryMS
			if minExpiryMS != nil {
				validity = *minExpiryMS
			}
			overrides = &ModelRuntimeAuthOverrides{MinOAuthValidityMS: &validity}
		}
		var auth *ai.AuthResult
		var authErr error
		if provider.model != nil {
			auth, authErr = runtime.GetAuthForModel(provider.model, overrides)
		} else {
			auth, authErr = runtime.GetAuth(provider.id, overrides)
		}
		if authErr != nil {
			return "", authErr
		}
		if value := GetAuthCredential(auth); value != "" {
			credentials = append(credentials, resolvedCredential{providerID: provider.id, value: value})
		}
	}

	if len(credentials) == 1 {
		return credentials[0].value, nil
	}
	if len(credentials) == 0 {
		providerID := ""
		if len(providers) > 0 {
			providerID = providers[0].id
		}
		credentialType := credentialTypes[providerID]
		if cliProvider != "" && kind == AuthCommandPrintAPIKey && credentialType == ai.CredentialOAuth {
			return "", &AuthCommandError{Message: fmt.Sprintf(`Provider "%s" is configured with OAuth, not an API key`, providerID)}
		}
		if cliProvider != "" && kind == AuthCommandPrintBearerToken && credentialType != ai.CredentialOAuth {
			return "", &AuthCommandError{Message: fmt.Sprintf(`Provider "%s" is not configured with an OAuth bearer token`, providerID)}
		}
		label := "API key"
		if kind == AuthCommandPrintBearerToken {
			label = "OAuth bearer token"
		}
		return "", &AuthCommandError{Message: fmt.Sprintf("No usable %s is configured", label)}
	}
	ids := make([]string, 0, len(credentials))
	for _, credential := range credentials {
		ids = append(ids, credential.providerID)
	}
	return "", &AuthCommandError{Message: fmt.Sprintf("Multiple configured providers matched (%s). Specify --provider.", strings.Join(ids, ", "))}
}

func authCommandErrorMessage(err error, fallback string) string {
	if commandErr, ok := errors.AsType[*AuthCommandError](err); ok {
		return commandErr.Message
	}
	return fallback
}

// RunAuthCommand handles a `pi auth ...` invocation. handled is false when the
// first argument is not "auth"; otherwise the exit code is returned.
func RunAuthCommand(args []string, stdout, stderr io.Writer) (bool, int) {
	return RunAuthCommandNamed(AppName, args, stdout, stderr)
}

// RunAuthCommandNamed handles a `pi auth ...` invocation, naming the invoked
// binary in the usage and error text — PrintHelpNamed's counterpart, since the
// port's binary is not upstream's. An empty appName keeps the default.
func RunAuthCommandNamed(appName string, args []string, stdout, stderr io.Writer) (bool, int) {
	if appName == "" {
		appName = AppName
	}
	if len(args) == 0 || args[0] != "auth" {
		return false, 0
	}
	if IsAuthCommandHelp(args) {
		_, _ = fmt.Fprint(stdout, PrintAuthCommandHelp(appName))
		return true, 0
	}
	// Reference: pi v1.7.0 (fb0fe823), main.ts runAuthCommand handles `auth login`
	// and `auth logout` before parseAuthCommand, and each parses its own flags.
	// Routing them through the shared flag loop below rejected `--json`,
	// `--credentials`, `--no-refresh` and `--min-expiry` with another
	// subcommand's error instead of their own usage line (D590).
	if len(args) > 1 && args[1] == "login" {
		// main already applied --offline from the raw argv; upstream drops the
		// flag from the login arguments for the same reason.
		loginArgs := withoutOfflineFlag(args[2:])
		cwd, _ := os.Getwd()
		agentDir := GetAgentDir()
		settings := NewSettingsManagerFromFiles(cwd, agentDir, SettingsManagerCreateOptions{})
		terminal := NewProcessLoginTerminal(os.Stdin, stdout, stderr,
			isInteractiveTerminal(os.Stdin, stdout), terminalSecretFD(os.Stdin))
		return true, RunAuthLogin(appName, loginArgs, terminal, agentDir, cwd, settings.GetOrCreateDeviceID)
	}
	if len(args) > 1 && args[1] == "logout" {
		command := &AuthCommand{Kind: AuthCommandLogout, Args: withoutOfflineFlag(args[2:])}
		return true, runAuthLogout(appName, command, stdout, stderr)
	}
	command, err := parseAuthCommandNamed(appName, args)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, FormatCLIError("Error: "+authCommandErrorMessage(err, "Failed to parse auth command")))
		return true, 1
	}
	if command == nil {
		return false, 0
	}
	parsed := ParseArgs(command.Args)
	if len(parsed.UnknownFlags) > 0 {
		option := parsed.firstUnknownFlag()
		_, _ = fmt.Fprintln(stderr, FormatCLIError(fmt.Sprintf("Unknown option --%s for \"%s\".", option, authCommandName(command.Kind))))
		_, _ = fmt.Fprintln(stderr, FormatCLIDiagnostic(CLIDiagnostic{Type: "status", Message: fmt.Sprintf("Use \"%s --help\" or \"%s\".", appName, authCommandUsage(appName, command.Kind))}))
		return true, 1
	}
	if len(parsed.Diagnostics) > 0 {
		messages := make([]string, 0, len(parsed.Diagnostics))
		for _, diagnostic := range parsed.Diagnostics {
			messages = append(messages, diagnostic.Message)
		}
		_, _ = fmt.Fprintln(stderr, FormatCLIError("Error: "+strings.Join(messages, "\n")))
		if command.Kind == AuthCommandCheck {
			return true, 2
		}
		return true, 1
	}

	authPath := filepath.Join(GetAgentDir(), "auth.json")
	refreshOnCreate := false

	if command.Kind != AuthCommandCheck {
		runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
			AuthPath:          authPath,
			AllowModelNetwork: false,
			RefreshOnCreate:   &refreshOnCreate,
		})
		if err != nil {
			_, _ = fmt.Fprintln(stderr, FormatCLIError("Error: "+authCommandErrorMessage(err, "Failed to resolve credential")))
			return true, 1
		}
		credential, err := ResolveCredentialForPrint(parsed, runtime, command.Kind, command.MinExpiryMS)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, FormatCLIError("Error: "+authCommandErrorMessage(err, "Failed to resolve credential")))
			return true, 1
		}
		_, _ = fmt.Fprintf(stdout, "%s\n", credential)
		return true, 0
	}

	provider, model, argErr := validateAuthCommandArgs(parsed, AuthCommandCheck)
	if argErr != nil {
		_, _ = fmt.Fprintln(stderr, FormatCLIError("Error: "+authCommandErrorMessage(argErr, "Failed to resolve credential")))
		return true, 2
	}
	var credentials ai.CredentialStore
	if command.NoRefresh {
		credentials = NewReadOnlyAuthStorage(authPath)
	} else {
		credentials = NewAuthStorage(authPath)
	}
	// The reference's createAuthCheckModelRuntime (cli/auth-check.ts) creates
	// the runtime without a modelsPath override, so models.json providers are
	// part of the check exactly as they are for print-api-key.
	runtime, err := CreateModelRuntime(CreateModelRuntimeOptions{
		Credentials:       credentials,
		AllowModelNetwork: false,
		RefreshOnCreate:   &refreshOnCreate,
	})
	invalid := func() AuthCheckResult {
		resolved := cmp.Or(provider, model)
		return AuthCheckResult{Status: AuthCheckInvalid, Provider: resolved, Reason: AuthReasonInvalidState}
	}
	var result AuthCheckResult
	credential := ""
	if err != nil {
		result = invalid()
	} else if result, err = CheckProviderAuth(parsed, runtime, !command.NoRefresh); err != nil {
		result = invalid()
	} else if command.Credentials && result.Status == AuthCheckReady {
		credential, err = GetProviderCredential(result.Provider, runtime, credentials, !command.NoRefresh)
		if err != nil || credential == "" {
			result = AuthCheckResult{Status: AuthCheckNotReady, Provider: result.Provider, Reason: AuthReasonCredentialNotAvailable}
		}
	}

	if command.JSON {
		output := struct {
			Status      string `json:"status"`
			Provider    string `json:"provider"`
			Reason      string `json:"reason,omitempty"`
			AuthType    string `json:"authType,omitempty"`
			Credentials string `json:"credentials,omitempty"`
		}{result.Status, result.Provider, result.Reason, result.AuthType, credential}
		encoded, marshalErr := ai.MarshalJSON(output)
		if marshalErr != nil {
			_, _ = fmt.Fprintln(stderr, FormatCLIError("Error: "+marshalErr.Error()))
			return true, 2
		}
		_, _ = fmt.Fprintf(stdout, "%s\n", encoded)
	} else if credential != "" {
		_, _ = fmt.Fprintf(stdout, "%s\n", credential)
	} else {
		_, _ = fmt.Fprintf(stdout, "%s\n", result.Status)
	}
	switch result.Status {
	case AuthCheckReady:
		return true, 0
	case AuthCheckNotReady:
		return true, 1
	default:
		return true, 2
	}
}
