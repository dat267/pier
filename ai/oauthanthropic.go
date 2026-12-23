package ai

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Port of auth/oauth/anthropic.ts: the Claude Pro/Max OAuth flow.

// AnthropicOAuthClientID is the pi OAuth client id (upstream decodes it from
// base64 at module load).
const AnthropicOAuthClientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"

const anthropicAuthorizeURL = "https://claude.ai/oauth/authorize"

// anthropicTokenURLValue is the token endpoint; tests point it at a local
// server (upstream keeps TOKEN_URL constant and mocks fetch).
var anthropicTokenURLValue = "https://platform.claude.com/v1/oauth/token"

func anthropicTokenURL() string { return anthropicTokenURLValue }

const (
	anthropicCallbackPath = "/callback"
	anthropicScopes       = "org:create_api_key user:profile user:inference user:sessions:claude_code " +
		"user:mcp_servers user:file_upload"
	// AnthropicCallbackPort is the preferred loopback port, so a login can be forwarded
	// into a container or over SSH. Anthropic accepts any loopback port, so a port that
	// cannot be bound falls back to a free one (#10571).
	AnthropicCallbackPort = 53692
)

// AnthropicRedirectURI is the OAuth redirect URI.
const AnthropicRedirectURI = "http://localhost:53692" + anthropicCallbackPath

// Anthropic login methods and the headless redirect (upstream
// ANTHROPIC_*_LOGIN_METHOD and COPY_CODE_REDIRECT_URI): the copy-code flow sends
// the browser to a redirect the CLI never serves, so the user pastes the code
// Anthropic shows.
const (
	AnthropicBrowserLogin        = "browser"
	AnthropicCopyCodeLogin       = "copy_code"
	AnthropicCopyCodeRedirectURI = "https://platform.claude.com/oauth/code/callback"
)

// OAuthAuthorizationInput is the parsed manual-paste input.
type OAuthAuthorizationInput struct {
	Code  string
	State string
}

// ParseAuthorizationInput parses a pasted redirect URL, `code#state` pair, a
// query string, or a bare code (upstream parseAuthorizationInput).
func ParseAuthorizationInput(input string) OAuthAuthorizationInput {
	value := JSTrim(input)
	if value == "" {
		return OAuthAuthorizationInput{}
	}
	// The reference parses any absolute URL, not just http(s): the query is read
	// off the parsed URL whatever its scheme, so "anything?code=abc" yields the
	// code. An http(s) URL without a host is normalized first, as the rest of the
	// port does, so "localhost:1234/cb?code=abc" still parses.
	if parsed, err := url.Parse(value); err == nil && parsed.Scheme != "" {
		if parsed.Host == "" {
			if normalized, _, ok := normalizeOAuthHTTPURL(value); ok {
				parsed = normalized
			}
		}
		code, stateValue := urlSearchParamsGet(parsed.RawQuery, "code"), urlSearchParamsGet(parsed.RawQuery, "state")
		return OAuthAuthorizationInput{Code: code, State: stateValue}
	}
	// JS `value.split("#", 2)` stops after the second part, so "a#b#c" is state
	// "b" and the rest is dropped; strings.Cut would return "b#c".
	if before, after, ok := strings.Cut(value, "#"); ok {
		state := after
		if next := strings.Index(state, "#"); next >= 0 {
			state = state[:next]
		}
		return OAuthAuthorizationInput{Code: before, State: state}
	}
	// URLSearchParams tolerates a leading "?", which url.ParseQuery does not strip
	// (it keeps the "?" in the key), so a bare "?code=abc" needs it removed.
	if strings.Contains(value, "code=") {
		query := strings.TrimPrefix(value, "?")
		return OAuthAuthorizationInput{
			Code:  urlSearchParamsGet(query, "code"),
			State: urlSearchParamsGet(query, "state"),
		}
	}
	return OAuthAuthorizationInput{Code: value}
}

// urlSearchParamsGet reads one name from an application/x-www-form-urlencoded
// query the way `new URLSearchParams(query).get(name)` does (D708).
//
// JS decodes `+` as a space and `%XX` as a byte, and passes a malformed escape
// through **literally** instead of dropping the pair — a pasted `code=%zz`
// keeps its code, where url.ParseQuery reports an error and yields nothing.
// The first occurrence wins, as `get` does.
func urlSearchParamsGet(query, name string) string {
	for pair := range strings.SplitSeq(query, "&") {
		if pair == "" {
			continue
		}
		key, value, hasValue := strings.Cut(pair, "=")
		if urlSearchParamsDecode(key) != name || !hasValue {
			continue
		}
		return urlSearchParamsDecode(value)
	}
	return ""
}

// urlSearchParamsHas reports whether the query names a parameter at all (even
// one without "="), matching URLSearchParams.has.
func urlSearchParamsHas(query, name string) bool {
	for pair := range strings.SplitSeq(query, "&") {
		if pair == "" {
			continue
		}
		key, _, _ := strings.Cut(pair, "=")
		if urlSearchParamsDecode(key) == name {
			return true
		}
	}
	return false
}

// urlSearchParamsDecode replaces `+` with a space and decodes each `%XX` whose
// two following bytes are hex, leaving every other `%` sequence as written.
func urlSearchParamsDecode(text string) string {
	if !strings.ContainsAny(text, "+%") {
		return text
	}
	var builder strings.Builder
	builder.Grow(len(text))
	for index := 0; index < len(text); index++ {
		switch {
		case text[index] == '+':
			builder.WriteByte(' ')
		case text[index] == '%' && index+2 < len(text):
			high, low := jsHexValue(text[index+1]), jsHexValue(text[index+2])
			if high < 0 || low < 0 {
				builder.WriteByte(text[index])
				continue
			}
			builder.WriteByte(byte(high<<4 | low))
			index += 2
		default:
			builder.WriteByte(text[index])
		}
	}
	return builder.String()
}

// jsHexValue reports the value of a hex digit, or -1.
func jsHexValue(value byte) int {
	switch {
	case value >= '0' && value <= '9':
		return int(value - '0')
	case value >= 'a' && value <= 'f':
		return int(value-'a') + 10
	case value >= 'A' && value <= 'F':
		return int(value-'A') + 10
	}
	return -1
}

// FormatOAuthErrorDetails renders an error with its code/errno/cause/stack
// (upstream formatErrorDetails).
func FormatOAuthErrorDetails(err error) string {
	if err == nil {
		return ""
	}
	details := []string{fmt.Sprintf("%T: %s", err, err.Error())}
	if providerErr, ok := errors.AsType[*ProviderError](err); ok {
		details = append(details, fmt.Sprintf("code=%d", providerErr.Status))
	}
	if unwrapped := errors.Unwrap(err); unwrapped != nil {
		details = append(details, "cause="+FormatOAuthErrorDetails(unwrapped))
	}
	return strings.Join(details, "; ")
}

// OAuthCallbackServer is the loopback callback server (upstream
// startCallbackServer).
type OAuthCallbackServer struct {
	server      *http.Server
	RedirectURI string

	mu       sync.Mutex
	settled  bool
	err      error
	result   chan OAuthAuthorizationInput
	finished chan struct{}
}

// StartOAuthCallbackServer binds one loopback port and serves the callback; port 0
// asks the operating system for a free one. The advertised URI names the port that was
// actually bound, because that is what the browser is told to come back to.
func StartOAuthCallbackServer(expectedState string, port int) (*OAuthCallbackServer, error) {
	host := oauthCallbackHost()
	listener, err := net.Listen("tcp", fmt.Sprintf("%s:%d", host, port))
	if err != nil {
		return nil, err
	}
	boundPort := port
	if address, ok := listener.Addr().(*net.TCPAddr); ok {
		boundPort = address.Port
	}
	callback := &OAuthCallbackServer{
		// The advertised host stays "localhost" even when the bound host is 127.0.0.1
		// (upstream redirectHost).
		RedirectURI: fmt.Sprintf("http://localhost:%d%s", boundPort, anthropicCallbackPath),
		result:      make(chan OAuthAuthorizationInput, 1),
		finished:    make(chan struct{}),
	}
	mux := http.NewServeMux()
	mux.HandleFunc(anthropicCallbackPath, func(writer http.ResponseWriter, request *http.Request) {
		query := request.URL.Query()
		writeHTML := func(status int, body string) {
			writeCallbackPage(writer, status, body)
		}
		// callback-server.ts answers 404 for any non-GET before it reads the
		// query, then rejects a repeated callback with 409 before looking at
		// `error`, so a POSTed or replayed callback cannot settle the wait.
		if request.Method != http.MethodGet || request.URL.Path != anthropicCallbackPath {
			writeHTML(http.StatusNotFound, OAuthErrorHTML("Callback route not found.", ""))
			return
		}
		// callback-server.ts checks state, then claimed-or-settled, then settles
		// an error redirect as the wait's failure, and only then reads the code.
		if query.Get("state") != expectedState {
			writeHTML(http.StatusBadRequest, OAuthErrorHTML("State mismatch.", ""))
			return
		}
		if callback.isSettled() {
			writeHTML(http.StatusConflict, OAuthErrorHTML("This sign-in has already been handled.", ""))
			return
		}
		if errParam := query.Get("error"); errParam != "" {
			description := cmp.Or(query.Get("error_description"), errParam)
			writeHTML(http.StatusBadRequest, OAuthErrorHTML("Anthropic authorization failed.", description))
			callback.settleErr(fmt.Errorf("Anthropic authorization failed: %s", description))
			return
		}
		code := query.Get("code")
		state := query.Get("state")
		if code == "" || state == "" {
			writeHTML(http.StatusBadRequest, OAuthErrorHTML("Missing code or state parameter.", ""))
			return
		}
		writeHTML(http.StatusOK, OAuthSuccessHTML("Signed in to Anthropic. You may now close this page."))
		callback.settle(OAuthAuthorizationInput{Code: code, State: state})
	})
	callback.server = newOAuthCallbackHTTPServer(mux)
	go func() { _ = callback.server.Serve(listener) }()
	return callback, nil
}

// isSettled reports whether the wait has already been handed its value.
func (s *OAuthCallbackServer) isSettled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settled
}

func (s *OAuthCallbackServer) settle(value OAuthAuthorizationInput) {
	s.mu.Lock()
	if s.settled {
		s.mu.Unlock()
		return
	}
	s.settled = true
	s.mu.Unlock()
	s.result <- value
	close(s.finished)
}

// settleErr finishes the wait with an authorization failure.
func (s *OAuthCallbackServer) settleErr(err error) {
	s.mu.Lock()
	if s.settled {
		s.mu.Unlock()
		return
	}
	s.settled = true
	s.err = err
	s.mu.Unlock()
	close(s.finished)
}

// WaitError returns the authorization failure that settled the wait, if any.
func (s *OAuthCallbackServer) WaitError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// CancelWait unblocks WaitForCode without a code.
func (s *OAuthCallbackServer) CancelWait() {
	s.mu.Lock()
	if s.settled {
		s.mu.Unlock()
		return
	}
	s.settled = true
	s.mu.Unlock()
	close(s.finished)
}

// WaitForCode waits for the callback or a cancellation; ok is false when the
// wait was cancelled.
func (s *OAuthCallbackServer) WaitForCode(ctx context.Context) (OAuthAuthorizationInput, bool) {
	select {
	case value := <-s.result:
		return value, true
	case <-s.finished:
		select {
		case value := <-s.result:
			return value, true
		default:
			return OAuthAuthorizationInput{}, false
		}
	case <-ctx.Done():
		s.CancelWait()
		return OAuthAuthorizationInput{}, false
	}
}

// Close shuts the callback server down and releases a pending wait, as the
// reference's close() finishes the wait promise with an error.
func (s *OAuthCallbackServer) Close() {
	s.CancelWait()
	shutdownCallbackServer(s.server)
}

// postOAuthJSON posts a JSON body and returns the response text (upstream
// postJson).
func postOAuthJSON(ctx context.Context, requestURL string, body map[string]any) (string, error) {
	encoded, err := MarshalJSON(body)
	if err != nil {
		return "", err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	requestCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, requestURL, bytes.NewReader(encoded))
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := doFetchRequest(request)
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()
	raw, readErr := readCappedDocument(response.Body, oauthDocumentBodyLimit)
	if response.StatusCode >= 400 {
		return "", fmt.Errorf("HTTP request failed. status=%d; url=%s; body=%s", response.StatusCode, requestURL, string(raw))
	}
	if readErr != nil {
		return "", readErr
	}
	return string(raw), nil
}

// ExchangeAnthropicAuthorizationCode exchanges a code for tokens
// (upstream exchangeAuthorizationCode).
func ExchangeAnthropicAuthorizationCode(ctx context.Context, code, state, verifier, redirectURI string) (*OAuthCredential, error) {
	responseBody, err := postOAuthJSON(ctx, anthropicTokenURL(), map[string]any{
		"grant_type":    "authorization_code",
		"client_id":     AnthropicOAuthClientID,
		"code":          code,
		"state":         state,
		"redirect_uri":  redirectURI,
		"code_verifier": verifier,
	})
	if err != nil {
		return nil, fmt.Errorf(
			"Token exchange request failed. url=%s; redirect_uri=%s; response_type=authorization_code; details=%s",
			anthropicTokenURL(), redirectURI, FormatOAuthErrorDetails(err))
	}
	// expires_in is a JSON number upstream (auth/oauth/anthropic.ts:123), not an
	// integer, so a fractional lifetime must survive the decode: an int64 field
	// made encoding/json reject the whole document and discard a token the server
	// had issued. jsnum.ToInt keeps the reference's truncation toward zero.
	var tokenData struct {
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		ExpiresIn    float64 `json:"expires_in"`
	}
	if err := json.Unmarshal([]byte(responseBody), &tokenData); err != nil {
		return nil, fmt.Errorf("Token exchange returned invalid JSON. url=%s; body=%s; details=%s",
			anthropicTokenURL(), responseBody, FormatOAuthErrorDetails(err))
	}
	return &OAuthCredential{
		Refresh: tokenData.RefreshToken,
		Access:  tokenData.AccessToken,
		Expires: oauthExpiryFromLifetime(tokenData.ExpiresIn, 5*60*1000)}, nil
}

// RefreshAnthropicToken refreshes an Anthropic OAuth credential (upstream
// refreshAnthropicToken).
func RefreshAnthropicToken(ctx context.Context, refreshToken string) (*OAuthCredential, error) {
	responseBody, err := postOAuthJSON(ctx, anthropicTokenURL(), map[string]any{
		"grant_type":    "refresh_token",
		"client_id":     AnthropicOAuthClientID,
		"refresh_token": refreshToken,
	})
	if err != nil {
		return nil, fmt.Errorf("Anthropic token refresh request failed. url=%s; details=%s",
			anthropicTokenURL(), FormatOAuthErrorDetails(err))
	}
	var data struct {
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		ExpiresIn    float64 `json:"expires_in"`
		Scope        string  `json:"scope"`
	}
	if err := json.Unmarshal([]byte(responseBody), &data); err != nil {
		return nil, fmt.Errorf("Anthropic token refresh returned invalid JSON. url=%s; body=%s; details=%s",
			anthropicTokenURL(), responseBody, FormatOAuthErrorDetails(err))
	}
	return &OAuthCredential{
		Refresh: data.RefreshToken,
		Access:  data.AccessToken,
		Expires: oauthExpiryFromLifetime(data.ExpiresIn, 5*60*1000)}, nil
}

// AnthropicAuthorizeURL builds the authorize URL for a PKCE challenge
// (upstream login's auth params).
func AnthropicAuthorizeURL(challenge, verifier string, redirectURI string) string {
	params := url.Values{}
	params.Set("code", "true")
	params.Set("client_id", AnthropicOAuthClientID)
	params.Set("response_type", "code")
	params.Set("redirect_uri", redirectURI)
	params.Set("scope", anthropicScopes)
	params.Set("code_challenge", challenge)
	params.Set("code_challenge_method", "S256")
	params.Set("state", verifier)
	return anthropicAuthorizeURL + "?" + params.Encode()
}

// startAnthropicCallbackServer binds the preferred port and falls back to a free one.
// A nil result means neither could be bound, and the login continues with the pasted
// redirect URL (upstream's `.catch(() => undefined)`).
func startAnthropicCallbackServer(expectedState string) *OAuthCallbackServer {
	if server, err := StartOAuthCallbackServer(expectedState, AnthropicCallbackPort); err == nil {
		return server
	}
	if server, err := StartOAuthCallbackServer(expectedState, 0); err == nil {
		return server
	}
	return nil
}

// LoginAnthropic runs the interactive Anthropic OAuth flow (upstream
// loginAnthropic): it starts the loopback callback server, offers the manual
// paste path concurrently, and exchanges whichever arrives first.
func LoginAnthropic(interaction *AuthInteraction) (*OAuthCredential, error) {
	if interaction == nil {
		return nil, errAuthInteractionRequired
	}
	pkce, err := GeneratePKCE()
	if err != nil {
		return nil, err
	}
	// The login still works without a callback server: the user pastes the redirect URL.
	server := startAnthropicCallbackServer(pkce.Verifier)
	if server != nil {
		defer server.Close()
	}
	redirectURI := AnthropicRedirectURI
	if server != nil {
		redirectURI = server.RedirectURI
	}

	ctx := interaction.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	manualCtx, cancelManual := context.WithCancel(ctx)
	defer cancelManual()

	type manualResult struct {
		input string
		err   error
	}
	manualCh := make(chan manualResult, 1)
	go func() {
		input, perr := interaction.Prompt(AuthPrompt{
			Type:        AuthPromptManualCode,
			Ctx:         manualCtx,
			Message:     "Complete login in your browser, or paste the authorization code / redirect URL here:",
			Placeholder: redirectURI,
		})
		// The callback wait races this prompt (upstream waitForCallbackOrManualInput
		// calls callback.cancel() when the prompt settles), so a pasted code
		// completes the login instead of waiting for a browser that never comes.
		if server != nil {
			server.CancelWait()
		}
		manualCh <- manualResult{input: input, err: perr}
	}()

	if interaction.Notify != nil {
		interaction.Notify(AuthEvent{
			Type: AuthEventAuthURL,
			URL:  AnthropicAuthorizeURL(pkce.Challenge, pkce.Verifier, redirectURI),
			Instructions: "Complete login in your browser. If the browser is on another machine, " +
				"paste the final redirect URL here.",
		})
	}

	var code, state string
	var result OAuthAuthorizationInput
	ok := false
	if server != nil {
		result, ok = server.WaitForCode(manualCtx)
	}
	if !ok && server != nil {
		if err := server.WaitError(); err != nil {
			return nil, err
		}
	}
	if ok && result.Code != "" {
		cancelManual()
		code = result.Code
		state = result.State
	} else {
		// The manual paste path: wait for the prompt to settle, racing the
		// login context so a prompt that never settles cannot pin the login
		// after cancellation (H22).
		var manual manualResult
		select {
		case manual = <-manualCh:
		case <-ctx.Done():
			return nil, errLoginCancelled
		}
		if manual.err != nil {
			return nil, manual.err
		}
		parsed := ParseAuthorizationInput(manual.input)
		if parsed.State != "" && parsed.State != pkce.Verifier {
			return nil, errOAuthStateMismatch
		}
		code = parsed.Code
		state = parsed.State
		if state == "" {
			state = pkce.Verifier
		}
	}
	if code == "" {
		return nil, errMissingAuthorizationCode
	}
	if state == "" {
		return nil, errors.New("Missing OAuth state")
	}
	if interaction.Notify != nil {
		interaction.Notify(AuthEvent{Type: AuthEventProgress, Message: "Exchanging authorization code for tokens..."})
	}
	return ExchangeAnthropicAuthorizationCode(ctx, code, state, pkce.Verifier, redirectURI)
}

// LoginAnthropicCopyCode runs the headless Anthropic login (upstream
// loginAnthropicCopyCode): the authorize URL redirects to a page Anthropic
// serves instead of the loopback callback server, and the user pastes the
// `code#state` it shows.
func LoginAnthropicCopyCode(interaction *AuthInteraction) (*OAuthCredential, error) {
	if interaction == nil {
		return nil, errAuthInteractionRequired
	}
	pkce, err := GeneratePKCE()
	if err != nil {
		return nil, err
	}
	ctx := interaction.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if interaction.Notify != nil {
		interaction.Notify(AuthEvent{
			Type: AuthEventAuthURL,
			URL:  AnthropicAuthorizeURL(pkce.Challenge, pkce.Verifier, AnthropicCopyCodeRedirectURI),
			Instructions: "Complete login in your browser, then copy the code Anthropic shows and " +
				"paste it here.",
		})
	}
	input, err := interaction.Prompt(AuthPrompt{
		Type:        AuthPromptManualCode,
		Ctx:         ctx,
		Message:     "Paste the code Anthropic shows after you sign in:",
		Placeholder: "code#state",
	})
	if err != nil {
		return nil, err
	}
	parsed := ParseAuthorizationInput(input)
	if parsed.State != "" && parsed.State != pkce.Verifier {
		return nil, errOAuthStateMismatch
	}
	if parsed.Code == "" {
		return nil, errMissingAuthorizationCode
	}
	if interaction.Notify != nil {
		interaction.Notify(AuthEvent{Type: AuthEventProgress, Message: "Exchanging authorization code for tokens..."})
	}
	state := parsed.State
	if state == "" {
		state = pkce.Verifier
	}
	return ExchangeAnthropicAuthorizationCode(ctx, parsed.Code, state, pkce.Verifier, AnthropicCopyCodeRedirectURI)
}

// AnthropicOAuth is the Anthropic OAuth auth definition (upstream
// anthropicOAuth): a login-method select that routes to the browser flow or the
// headless copy-code flow.
func AnthropicOAuth() *OAuthAuth {
	return &OAuthAuth{
		Name:           "Anthropic (Claude Pro/Max)",
		IsSubscription: true,
		Login: func(interaction *AuthInteraction) (*OAuthCredential, error) {
			if interaction == nil {
				return nil, errAuthInteractionRequired
			}
			method, err := interaction.Prompt(AuthPrompt{
				Type:    AuthPromptSelect,
				Message: "Select Anthropic login method:",
				SelectOptions: []AuthSelectOption{
					{ID: AnthropicBrowserLogin, Label: "Browser login (default)"},
					{ID: AnthropicCopyCodeLogin, Label: "Copy code login (headless)"},
				},
				Default: AnthropicBrowserLogin,
			})
			if err != nil {
				return nil, err
			}
			switch method {
			case AnthropicCopyCodeLogin:
				return LoginAnthropicCopyCode(interaction)
			case AnthropicBrowserLogin:
				return LoginAnthropic(interaction)
			default:
				return nil, fmt.Errorf("Unknown Anthropic login method: %s", method)
			}
		},
		Refresh: refreshWithToken(RefreshAnthropicToken),
		ToAuth:  accessTokenAuth,
	}
}
