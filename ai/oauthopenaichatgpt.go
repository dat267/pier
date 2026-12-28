package ai

// Port of auth/oauth/openai-chatgpt.ts: OpenAI Responses API token sharing
// through "Sign in with ChatGPT". This public-client flow registers a new
// client per login (client_id=dynamic_agent_client) and OpenAI returns the
// issued client id in the callback, which the token exchange and refresh use.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/dat267/pier/internal/whatwgurl"
)

const (
	// OpenAIChatGPTDynamicClientID registers a new client on every login;
	// OpenAI returns the issued client id in the callback.
	OpenAIChatGPTDynamicClientID  = "dynamic_agent_client"
	OpenAIChatGPTAgentNameHint    = "Pi"
	OpenAIChatGPTAuthorizeURL     = "https://auth.openai.com/api/accounts/authorize"
	OpenAIChatGPTResource         = "https://api.openai.com/v1"
	OpenAIChatGPTCallbackPort     = 1455
	OpenAIChatGPTCallbackPath     = "/auth/callback"
	OpenAIChatGPTCallbackHost     = "127.0.0.1"
	OpenAIChatGPTCredentialMargin = 3 * 60 * 1000
	// OpenAIChatGPTDirectTokenScope must be granted for the token to be sent
	// directly to api.openai.com.
	OpenAIChatGPTDirectTokenScope = "chatgpt.tokens.use.direct"
	OpenAIChatGPTScope            = "openid profile email offline_access resource.invoke " + OpenAIChatGPTDirectTokenScope
)

// OpenAIChatGPTTokenURL is the token endpoint; a variable so tests can point it
// at a local server (upstream keeps the constant and mocks fetch).
var OpenAIChatGPTTokenURL = "https://auth.openai.com/api/accounts/oauth/token"

// OpenAIChatGPTUsageURL is where a subscription-limit error points
// (upstream CHATGPT_USAGE_URL).
const OpenAIChatGPTUsageURL = "https://chatgpt.com/settings/usage"

// OpenAIChatGPTWorkspaceLimitHint answers a ChatGPT Business workspace limit:
// the workspace admin sets that limit, so the usage page cannot help
// (upstream CHATGPT_WORKSPACE_LIMIT_HINT, v1.4.0 cedefc532).
const OpenAIChatGPTWorkspaceLimitHint = "You've reached your ChatGPT workspace's usage limit. Ask your workspace admin to increase it at admin.openai.com → Workspace → Usage limits."

// OpenAIChatGPTRedirectURI is the loopback redirect the dynamic client is
// registered against.
func OpenAIChatGPTRedirectURI() string {
	return fmt.Sprintf("http://%s:%d%s", OpenAIChatGPTCallbackHost, oauthCallbackPort(OpenAIChatGPTCallbackPort), OpenAIChatGPTCallbackPath)
}

// openAIChatGPTAgentHostID maps an installation UUID to OpenAI's agent host
// URI, rejecting a missing or malformed id (upstream agentHostId).
func openAIChatGPTAgentHostID(deviceID string) (string, error) {
	if !isUUID(deviceID) {
		return "", errors.New("Sign in with ChatGPT requires a device ID (UUID) for this installation")
	}
	return "urn:uuid:" + strings.ToLower(deviceID), nil
}

// isUUID reports whether value is an 8-4-4-4-12 hex UUID.
func isUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for index, char := range value {
		switch index {
		case 8, 13, 18, 23:
			if char != '-' {
				return false
			}
		default:
			if (char < '0' || char > '9') && (char < 'a' || char > 'f') && (char < 'A' || char > 'F') {
				return false
			}
		}
	}
	return true
}

// OpenAIChatGPTAuthorizationFlow is one pending authorization.
type OpenAIChatGPTAuthorizationFlow struct {
	Verifier string
	State    string
	Nonce    string
	URL      string
}

// CreateOpenAIChatGPTAuthorizationFlow builds the authorization URL for a
// device id.
func CreateOpenAIChatGPTAuthorizationFlow(deviceID string, agentName ...string) (*OpenAIChatGPTAuthorizationFlow, error) {
	hostID, err := openAIChatGPTAgentHostID(deviceID)
	if err != nil {
		return nil, err
	}
	pkce, err := GeneratePKCE()
	if err != nil {
		return nil, err
	}
	state, err := randomValue()
	if err != nil {
		return nil, err
	}
	nonce, err := randomValue()
	if err != nil {
		return nil, err
	}
	parsed, err := url.Parse(OpenAIChatGPTAuthorizeURL)
	if err != nil {
		return nil, err
	}
	agentNameHint := OpenAIChatGPTAgentNameHint
	if len(agentName) > 0 && agentName[0] != "" {
		agentNameHint = agentName[0]
	}
	query := parsed.Query()
	query.Set("client_id", OpenAIChatGPTDynamicClientID)
	query.Set("agent_name_hint", agentNameHint)
	query.Set("ext_agent_host_id", hostID)
	query.Set("response_type", "code")
	query.Set("redirect_uri", OpenAIChatGPTRedirectURI())
	query.Set("resource", OpenAIChatGPTResource)
	query.Set("scope", OpenAIChatGPTScope)
	query.Set("state", state)
	query.Set("code_challenge", pkce.Challenge)
	query.Set("code_challenge_method", "S256")
	query.Set("nonce", nonce)
	parsed.RawQuery = query.Encode()
	return &OpenAIChatGPTAuthorizationFlow{Verifier: pkce.Verifier, State: state, Nonce: nonce, URL: parsed.String()}, nil
}

// OpenAIChatGPTAuthorizationResult is a callback's code plus the issued client
// id.
type OpenAIChatGPTAuthorizationResult struct {
	Code     string
	ClientID string
}

// OpenAIChatGPTCallbackServer is the loopback callback server for the fixed
// port. A held port fails the login: the browser's callback would otherwise
// reach whatever else holds it (another pending login or the Codex CLI) and be
// rejected as a state mismatch.
type OpenAIChatGPTCallbackServer struct {
	server *http.Server
	oauthCallbackOutcome[OpenAIChatGPTAuthorizationResult]
}

// StartOpenAIChatGPTCallbackServer serves the ChatGPT callback on the fixed
// port.
func StartOpenAIChatGPTCallbackServer(expectedState string) (*OpenAIChatGPTCallbackServer, error) {
	callback := &OpenAIChatGPTCallbackServer{
		oauthCallbackOutcome: newOAuthCallbackOutcome[OpenAIChatGPTAuthorizationResult](),
	}
	callbackPort := oauthCallbackPort(OpenAIChatGPTCallbackPort)
	listener, err := net.Listen("tcp", fmt.Sprintf("%s:%d", oauthCallbackHost(), callbackPort))
	if err != nil {
		if isAddressInUseError(err) {
			return nil, fmt.Errorf("Port %d is in use, probably by an unfinished login in another pi session or by the Codex CLI. Cancel that login and try again.", callbackPort)
		}
		return nil, err
	}
	mux := http.NewServeMux()
	writeCallbackHTML := func(writer http.ResponseWriter, status int, body string) {
		writeCallbackPage(writer, status, body)
	}
	// openai-chatgpt.ts runs one handler for every request on this port and
	// answers any path but CALLBACK_PATH with its rendered 404 page. A ServeMux
	// pattern alone would let Go answer an unknown path instead, so "/" takes
	// the rest; the more specific CALLBACK_PATH pattern still wins for the
	// callback itself.
	mux.HandleFunc("/", func(writer http.ResponseWriter, request *http.Request) {
		writeCallbackHTML(writer, http.StatusNotFound, OAuthErrorHTML("Callback route not found.", ""))
	})
	mux.HandleFunc(OpenAIChatGPTCallbackPath, func(writer http.ResponseWriter, request *http.Request) {
		parsed, err := url.Parse(request.URL.String())
		if err != nil {
			writeCallbackHTML(writer, http.StatusBadRequest, OAuthErrorHTML("Invalid callback.", ""))
			return
		}
		if errorCode := parsed.Query().Get("error"); errorCode != "" {
			writeCallbackHTML(writer, http.StatusBadRequest, OAuthErrorHTML("ChatGPT was not connected.", "Error: "+errorCode))
			callback.fail(fmt.Errorf("ChatGPT authorization failed: %s", errorCode))
			return
		}
		result, err := authorizationResultFromCallback(parsed, expectedState)
		if err != nil {
			writeCallbackHTML(writer, http.StatusBadRequest, OAuthErrorHTML(err.Error(), ""))
			return
		}
		writeCallbackHTML(writer, http.StatusOK, OAuthSuccessHTML("Signed in to ChatGPT. You may now close this page."))
		callback.settle(result)
	})
	callback.server = newOAuthCallbackHTTPServer(mux)
	go func() { _ = callback.server.Serve(listener) }()
	return callback, nil
}

func authorizationResultFromCallback(parsed *url.URL, expectedState string) (OpenAIChatGPTAuthorizationResult, error) {
	code := parsed.Query().Get("code")
	if code == "" {
		return OpenAIChatGPTAuthorizationResult{}, errMissingAuthorizationCode
	}
	state := parsed.Query().Get("state")
	if state == "" {
		return OpenAIChatGPTAuthorizationResult{}, errors.New("Missing OAuth state")
	}
	if state != expectedState {
		return OpenAIChatGPTAuthorizationResult{}, errOAuthStateMismatch
	}
	clientID := JSTrim(parsed.Query().Get("client_id"))
	if clientID == "" {
		return OpenAIChatGPTAuthorizationResult{}, errors.New("OpenAI OAuth registration callback did not contain an issued client ID")
	}
	return OpenAIChatGPTAuthorizationResult{Code: code, ClientID: clientID}, nil
}

// ParseOpenAIChatGPTAuthorizationInput extracts the result from a pasted
// callback URL, rejecting a URL that is not this flow's redirect URI.
func ParseOpenAIChatGPTAuthorizationInput(input string, expectedState string) (OpenAIChatGPTAuthorizationResult, error) {
	parsed, _, valid := normalizeOAuthHTTPURL(JSTrim(input))
	if !valid {
		return OpenAIChatGPTAuthorizationResult{}, errors.New("Paste the full callback URL from the browser")
	}
	expected, _ := url.Parse(OpenAIChatGPTRedirectURI())
	// WHATWG resolves "." and ".." segments while parsing, so
	// "/auth/../auth/callback" IS the callback URL there; net/url keeps them, so
	// the paths are resolved before comparing.
	if whatwgurl.Origin(parsed) != whatwgurl.Origin(expected) || whatwgurl.ResolvePath(parsed.Path) != expected.Path {
		return OpenAIChatGPTAuthorizationResult{}, fmt.Errorf("The pasted callback URL must start with %s", OpenAIChatGPTRedirectURI())
	}
	if errorCode := parsed.Query().Get("error"); errorCode != "" {
		return OpenAIChatGPTAuthorizationResult{}, fmt.Errorf("ChatGPT authorization failed: %s", errorCode)
	}
	return authorizationResultFromCallback(parsed, expectedState)
}

// Wait returns the callback result, a failure, or ok=false when cancelled.
func (s *OpenAIChatGPTCallbackServer) Wait() (OpenAIChatGPTAuthorizationResult, bool) {
	return s.wait()
}

// Close shuts the server down and releases a pending wait.
func (s *OpenAIChatGPTCallbackServer) Close() {
	s.CancelWait()
	shutdownCallbackServer(s.server)
}

// openAIChatGPTTokenResponse is the raw token endpoint payload.
type openAIChatGPTTokenResponse struct {
	AccessToken      string
	RefreshToken     string
	IDToken          string
	Scope            string
	ExpiresIn        float64
	HasExpiresInFlag bool
}

func requestOpenAIChatGPTToken(ctx context.Context, body url.Values) (*openAIChatGPTTokenResponse, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, OpenAIChatGPTTokenURL, strings.NewReader(body.Encode()))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := doBoundedRequest(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, readErr := readCappedDocument(response.Body, oauthDocumentBodyLimit)
	if response.StatusCode >= 400 {
		return nil, fmt.Errorf("OpenAI OAuth token request failed (%d): %s", response.StatusCode, tokenErrorDetail(raw, response))
	}
	if readErr != nil {
		return nil, readErr
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(raw, &members); err != nil {
		if !json.Valid(raw) {
			return nil, err
		}
		return nil, errors.New("OpenAI OAuth token response must be an object")
	}
	if members == nil {
		return nil, errors.New("OpenAI OAuth token response must be an object")
	}
	decodeString := func(key string) string {
		var value string
		if member, ok := members[key]; ok {
			if err := json.Unmarshal(member, &value); err != nil {
				return ""
			}
		}
		return value
	}
	out := &openAIChatGPTTokenResponse{
		AccessToken: decodeString("access_token"), RefreshToken: decodeString("refresh_token"),
		IDToken: decodeString("id_token"), Scope: decodeString("scope"),
	}
	if rawExpires, ok := members["expires_in"]; ok {
		var value *float64
		if err := json.Unmarshal(rawExpires, &value); err == nil && value != nil {
			out.ExpiresIn, out.HasExpiresInFlag = *value, true
		}
	}
	return out, nil
}

// openAIChatGPTCredentialFromToken validates the token response and builds the
// credential, storing the issued client id and scopes.
func openAIChatGPTCredentialFromToken(token *openAIChatGPTTokenResponse, clientID string) (*OAuthCredential, error) {
	if JSTrim(token.AccessToken) == "" {
		return nil, errors.New("OpenAI OAuth token response has invalid access_token")
	}
	if JSTrim(token.RefreshToken) == "" {
		return nil, errors.New("OpenAI OAuth token response has invalid refresh_token")
	}
	if JSTrim(token.Scope) == "" {
		return nil, errors.New("OpenAI OAuth token response has invalid scope")
	}
	if !token.HasExpiresInFlag || token.ExpiresIn <= 0 {
		return nil, errors.New("OpenAI OAuth token response has invalid expires_in")
	}
	// The reference is `scope.trim().split(/\s+/).filter(Boolean)`, so the class
	// is JavaScript's `\s`, not Go's Unicode space set: they disagree on U+0085
	// (a separator to Go, not to JavaScript) and U+FEFF (the reverse), which
	// changes both the stored `scopes` array and this gate (D734).
	scopes := JSSplitWhitespace(token.Scope)
	if !slices.Contains(scopes, OpenAIChatGPTDirectTokenScope) {
		return nil, fmt.Errorf("OpenAI OAuth grant did not include %s", OpenAIChatGPTDirectTokenScope)
	}
	encodedScopes, err := MarshalJSON(scopes)
	if err != nil {
		return nil, err
	}
	return &OAuthCredential{
		Access:  token.AccessToken,
		Refresh: token.RefreshToken,
		Expires: oauthExpiryFromLifetime(token.ExpiresIn, OpenAIChatGPTCredentialMargin),
		Extra: map[string]json.RawMessage{
			"clientId": jsonRawString(clientID),
			"scopes":   encodedScopes,
		}}, nil
}

// ExchangeOpenAIChatGPTAuthorizationCode exchanges a code for tokens with the
// issued client id.
func ExchangeOpenAIChatGPTAuthorizationCode(ctx context.Context, code, verifier, clientID string) (*OAuthCredential, error) {
	token, err := requestOpenAIChatGPTToken(ctx, url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {clientID},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {OpenAIChatGPTRedirectURI()},
		"resource":      {OpenAIChatGPTResource},
	})
	if err != nil {
		return nil, err
	}
	// Pi does not use the ID token to identify the user, but its presence is
	// part of the token-response contract.
	if JSTrim(token.IDToken) == "" {
		return nil, errors.New("OpenAI OAuth token response did not contain an ID token")
	}
	return openAIChatGPTCredentialFromToken(token, clientID)
}

func normalizeOpenAIChatGPTClientID(value string) string { return JSTrim(value) }

// RefreshOpenAIChatGPTToken refreshes a ChatGPT credential with its stored
// issued client id.
func RefreshOpenAIChatGPTToken(ctx context.Context, credential *OAuthCredential) (*OAuthCredential, error) {
	clientID := ""
	if credential != nil {
		if raw, ok := credential.Extra["clientId"]; ok {
			var value string
			if err := json.Unmarshal(raw, &value); err == nil {
				clientID = value
			}
		}
	}
	clientID = normalizeOpenAIChatGPTClientID(clientID)
	if clientID == "" {
		return nil, errors.New("Stored OpenAI OAuth credential does not contain an issued client ID; reconnect ChatGPT")
	}
	token, err := requestOpenAIChatGPTToken(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {clientID},
		"refresh_token": {credential.Refresh},
		"resource":      {OpenAIChatGPTResource},
	})
	if err != nil {
		return nil, err
	}
	return openAIChatGPTCredentialFromToken(token, clientID)
}

// LoginOpenAIChatGPT runs the browser login path with the manual paste race.
func LoginOpenAIChatGPT(interaction *AuthInteraction) (*OAuthCredential, error) {
	if interaction == nil {
		return nil, errAuthInteractionRequired
	}
	deviceID := ""
	if interaction.GetDeviceID != nil {
		deviceID = interaction.GetDeviceID()
	}
	flow, err := CreateOpenAIChatGPTAuthorizationFlow(deviceID, interaction.AgentName)
	if err != nil {
		return nil, err
	}
	ctx := interaction.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	server, err := StartOpenAIChatGPTCallbackServer(flow.State)
	if err != nil {
		return nil, err
	}
	defer server.Close()

	type manualResult struct {
		result OpenAIChatGPTAuthorizationResult
		err    error
	}
	// The manual prompt races the callback and is cancelled when the login ends,
	// as upstream aborts it in finally: otherwise a browser login leaves the
	// prompt (and its goroutine) waiting forever.
	manualCtx, cancelManual := context.WithCancel(ctx)
	defer cancelManual()
	manualCh := make(chan manualResult, 1)
	go func() {
		input, perr := interaction.Prompt(AuthPrompt{
			Type:        AuthPromptManualCode,
			Ctx:         manualCtx,
			Message:     "Complete login in your browser, or paste the final redirect URL here:",
			Placeholder: OpenAIChatGPTRedirectURI(),
		})
		if perr != nil {
			manualCh <- manualResult{err: perr}
			server.CancelWait()
			return
		}
		result, rerr := ParseOpenAIChatGPTAuthorizationInput(input, flow.State)
		manualCh <- manualResult{result: result, err: rerr}
		server.CancelWait()
	}()

	if interaction.Notify != nil {
		interaction.Notify(AuthEvent{
			Type:         AuthEventAuthURL,
			URL:          flow.URL,
			Instructions: "Complete sign-in in your browser. If the callback does not complete, paste the final redirect URL here.",
		})
	}

	// Race the callback wait against the login context: a manual prompt that
	// never settles must not pin the login after the caller cancels (the
	// Anthropic flow's WaitForCode(manualCtx) has the same shape).
	type waitResult struct {
		result OpenAIChatGPTAuthorizationResult
		ok     bool
	}
	waitCh := make(chan waitResult, 1)
	go func() {
		result, ok := server.Wait()
		waitCh <- waitResult{result, ok}
	}()
	var result OpenAIChatGPTAuthorizationResult
	var ok bool
	select {
	case waited := <-waitCh:
		result, ok = waited.result, waited.ok
	case <-ctx.Done():
		server.CancelWait()
		return nil, errLoginCancelled
	}
	if !ok {
		if lastErr := server.LastError(); lastErr != nil {
			return nil, lastErr
		}
		manual := <-manualCh
		if manual.err != nil {
			return nil, manual.err
		}
		result = manual.result
	}
	if interaction.Notify != nil {
		interaction.Notify(AuthEvent{Type: AuthEventProgress, Message: "Exchanging authorization code for tokens..."})
	}
	credential, err := ExchangeOpenAIChatGPTAuthorizationCode(ctx, result.Code, flow.Verifier, result.ClientID)
	if err != nil {
		return nil, err
	}
	return credential, nil
}

// OpenAIChatGPTOAuth is the ChatGPT-subscription OAuth auth definition.
func OpenAIChatGPTOAuth() *OAuthAuth {
	return &OAuthAuth{
		Name:           "OpenAI (ChatGPT subscription)",
		IsSubscription: true,
		LoginLabel:     "Sign in with ChatGPT",
		Login:          LoginOpenAIChatGPT,
		Refresh:        RefreshOpenAIChatGPTToken,
		ToAuth:         accessTokenAuth,
	}
}
