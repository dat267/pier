package ai

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Port of auth/oauth/openrouter.ts: the OpenRouter PKCE flow. OpenRouter
// exchanges an authorization code for a permanent, user-controlled API key
// rather than an expiring access/refresh token pair.

const (
	// OpenRouterAuthorizeEndpoint is the authorize endpoint.
	OpenRouterAuthorizeEndpoint = "https://openrouter.ai/auth"
	// OpenRouterTokenEndpoint is the key-exchange endpoint.
	OpenRouterTokenEndpoint = "https://openrouter.ai/api/v1/auth/keys"
	openRouterLoginTimeout  = 5 * time.Minute
	openRouterExchangeTTL   = 30 * time.Second
)

// openRouterTokenURLValue is overridable for tests (upstream keeps it constant
// and mocks fetch).
var openRouterTokenURLValue = OpenRouterTokenEndpoint

// oauthCallbackHost returns the loopback host every OAuth callback server binds
// (upstream CALLBACK_HOST in each provider; PI_OAUTH_CALLBACK_HOST overrides it).
func oauthCallbackHost() string {
	if host := os.Getenv("PI_OAUTH_CALLBACK_HOST"); host != "" {
		return host
	}
	return "127.0.0.1"
}

// oauthCallbackPort returns the loopback port a fixed-port callback server binds,
// and the port the flow advertises in redirect_uri. PI_OAUTH_CALLBACK_PORT lets a
// caller give the flow its own port: the isolated test gate runs each test in its
// own process, and two processes cannot share the fixed port the providers
// expect. Production leaves it unset and gets the fixed port.
func oauthCallbackPort(fixed int) int {
	value := strings.TrimSpace(os.Getenv("PI_OAUTH_CALLBACK_PORT"))
	if value == "" {
		return fixed
	}
	port, err := strconv.Atoi(value)
	if err != nil || port <= 0 || port > 65535 {
		return fixed
	}
	return port
}

// ParseOpenRouterAuthorizationInput extracts a code from a pasted redirect URL,
// a query string, or a bare code (upstream parseAuthorizationInput).
func ParseOpenRouterAuthorizationInput(input string) (string, bool) {
	value := JSTrim(input)
	if value == "" {
		return "", false
	}
	// new URL() accepts any absolute URL, with or without a host, and the code is
	// read off whatever it parsed: "javascript:x?code=1", "file:///cb?code=1" and
	// "mailto:a?code=1" all carry one. Requiring a Host sent those to the code=
	// branch, and an absolute URL with no code is not a code at all.
	if parsed, err := url.Parse(value); err == nil && parsed.Scheme != "" {
		if parsed.Host == "" {
			if normalized, _, ok := normalizeOAuthHTTPURL(value); ok {
				parsed = normalized
			}
		}
		if code := urlSearchParamsGet(parsed.RawQuery, "code"); code != "" {
			return code, true
		}
		return "", false
	}
	if strings.Contains(value, "code=") {
		query := strings.TrimPrefix(value, "?")
		if code := urlSearchParamsGet(query, "code"); code != "" {
			return code, true
		}
		return "", false
	}
	return value, true
}

// openRouterErrorDetail extracts the most specific error text from a body.
func openRouterErrorDetail(body map[string]any) string {
	if text, ok := body["error_description"].(string); ok {
		return text
	}
	if text, ok := body["message"].(string); ok {
		return text
	}
	if text, ok := body["error"].(string); ok {
		return text
	}
	if record, ok := body["error"].(map[string]any); ok {
		if text, ok := record["message"].(string); ok {
			return text
		}
	}
	return ""
}

// ExchangeOpenRouterAuthorizationCode exchanges an authorization code for a
// permanent API key (upstream exchangeAuthorizationCode).
func ExchangeOpenRouterAuthorizationCode(ctx context.Context, code, verifier string) (*OAuthCredential, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, errLoginCancelled
	}
	requestCtx, cancel := context.WithTimeout(context.Background(), openRouterExchangeTTL)
	defer cancel()
	if ctx != nil {
		stop := context.AfterFunc(ctx, cancel)
		defer stop()
	}

	// Field order follows the reference's object literal, so the request body
	// matches its bytes (oauth/openrouter.ts exchangeAuthorizationCode).
	body, err := MarshalJSON(struct {
		Code                string `json:"code"`
		CodeVerifier        string `json:"code_verifier"`
		CodeChallengeMethod string `json:"code_challenge_method"`
	}{Code: code, CodeVerifier: verifier, CodeChallengeMethod: "S256"})
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, openRouterTokenURLValue, strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	request.Header.Set("accept", "application/json")
	request.Header.Set("content-type", "application/json")

	response, err := doFetchRequest(request)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, errLoginCancelled
		}
		if requestCtx.Err() != nil {
			return nil, errors.New("OpenRouter OAuth token exchange timed out")
		}
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, readErr := readCappedDocument(response.Body, oauthDocumentBodyLimit)
	ok := response.StatusCode < 400
	if ok && readErr != nil {
		return nil, readErr
	}
	payload := map[string]any{}
	parsed := any(nil)
	if err := json.Unmarshal(raw, &parsed); err == nil {
		if record, isRecord := parsed.(map[string]any); isRecord {
			payload = record
		}
	} else if record, isRecord := parseJavaScriptRecord(raw); isRecord {
		// encoding/json rejects a document holding a number outside float64
		// range, where JSON.parse keeps an Infinity that `openRouterErrorDetail`
		// never reads; a member the port never reads must not discard a key the
		// server has just issued (D840).
		payload = record
	} else if ok {
		return nil, errors.New("OpenRouter OAuth returned invalid JSON")
	}

	if !ok {
		detail := openRouterErrorDetail(payload)
		message := fmt.Sprintf("OpenRouter OAuth key exchange failed (HTTP %d)", response.StatusCode)
		if detail != "" {
			message += ": " + detail
		}
		return nil, errors.New(message)
	}
	key, _ := payload["key"].(string)
	if key == "" {
		return nil, errors.New(`OpenRouter OAuth response carries no "key"`)
	}
	return &OAuthCredential{
		Access: key,
		// OpenRouter keys do not expire.
		Expires: 9007199254740991}, nil
}

// OpenRouterCallbackServer is the one-shot loopback callback server (upstream
// startCallbackServer).
type OpenRouterCallbackServer struct {
	CallbackURL string

	server  *http.Server
	timeout *time.Timer

	mu         sync.Mutex
	claimed    bool
	settled    bool
	credential *OAuthCredential
	waitErr    error
	done       chan struct{}

	// stopAbort releases the context registration made at start, which upstream
	// removes in finish(); without it a login on a long-lived context (the CLI
	// passes context.Background()) parks a goroutine for the process's life.
	stopAbort     func() bool
	stopAbortOnce sync.Once
}

// StartOpenRouterCallbackServer starts the server on an ephemeral port.
func StartOpenRouterCallbackServer(ctx context.Context, callbackPath, verifier string) (*OpenRouterCallbackServer, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, errLoginCancelled
	}
	host := oauthCallbackHost()
	listener, err := net.Listen("tcp", host+":0")
	if err != nil {
		return nil, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	callback := &OpenRouterCallbackServer{
		CallbackURL: fmt.Sprintf("http://%s:%d%s", host, port, callbackPath),
		done:        make(chan struct{}),
	}

	finish := func(credential *OAuthCredential, waitErr error) {
		callback.mu.Lock()
		if callback.settled {
			callback.mu.Unlock()
			return
		}
		callback.settled = true
		callback.credential = credential
		callback.waitErr = waitErr
		callback.mu.Unlock()
		close(callback.done)
		// finish runs inside the callback handler, whose own connection keeps
		// a synchronous Shutdown waiting until its timeout. Upstream's finish
		// only settles; stop the server without holding up the response.
		go callback.stopListening()
	}

	handler := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		sendHTML := func(status int, html string) {
			writeCallbackPage(writer, status, html)
		}
		if request.URL.Path != callbackPath || request.Method != http.MethodGet {
			sendHTML(http.StatusNotFound, OAuthErrorHTML("Callback route not found.", ""))
			return
		}
		if callback.isUsed() {
			sendHTML(http.StatusConflict, OAuthErrorHTML("This sign-in has already been handled.", ""))
			return
		}
		query := request.URL.Query()
		if oauthError := query.Get("error"); oauthError != "" {
			description := cmp.Or(query.Get("error_description"), oauthError)
			sendHTML(http.StatusBadRequest, OAuthErrorHTML("OpenRouter authorization failed.", description))
			finish(nil, fmt.Errorf("OpenRouter authorization failed: %s", description))
			return
		}
		code := query.Get("code")
		if code == "" {
			sendHTML(http.StatusBadRequest, OAuthErrorHTML("Missing authorization code.", ""))
			return
		}
		// Check and claim in one step: handlers run concurrently, so two
		// callbacks that both passed the check above must not both exchange
		// (upstream's single-threaded check and claim cannot interleave).
		if !callback.claim() {
			sendHTML(http.StatusConflict, OAuthErrorHTML("This sign-in has already been handled.", ""))
			return
		}

		credential, exchangeErr := ExchangeOpenRouterAuthorizationCode(ctx, code, verifier)
		if exchangeErr != nil {
			message := exchangeErr.Error()
			sendHTML(http.StatusBadGateway, OAuthErrorHTML("OpenRouter sign-in failed.", message))
			finish(nil, exchangeErr)
			return
		}
		sendHTML(http.StatusOK, OAuthSuccessHTML("Signed in to OpenRouter. You may now close this page."))
		finish(credential, nil)
	})
	stop := func() {
		if ctx == nil {
			return
		}
		select {
		case <-ctx.Done():
			finish(nil, errLoginCancelled)
		default:
		}
	}
	// The abort hook can fire before AfterFunc returns (cancellation racing
	// startup), and the teardown it starts reads these fields. Publish them
	// under the mutex the teardown reads them with, so a hook that runs early
	// sees the registration it has to stop instead of racing the write.
	callback.mu.Lock()
	callback.server = newOAuthCallbackHTTPServer(handler)
	callback.timeout = time.AfterFunc(openRouterLoginTimeout, func() {
		finish(nil, errors.New("OpenRouter OAuth login timed out"))
	})
	if ctx != nil {
		callback.stopAbort = context.AfterFunc(ctx, stop)
	}
	callback.mu.Unlock()
	// Serve only once the timer and abort hook are set: a callback that settles
	// the login stops them from its own goroutine.
	go func() { _ = callback.server.Serve(listener) }()
	return callback, nil
}

func (s *OpenRouterCallbackServer) isUsed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.claimed || s.settled
}

// claim reserves the code exchange for one callback.
func (s *OpenRouterCallbackServer) claim() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.claimed || s.settled {
		return false
	}
	s.claimed = true
	return true
}

// CancelWait hands the login over to manual code entry unless a callback
// already claimed the exchange.
func (s *OpenRouterCallbackServer) CancelWait() {
	s.mu.Lock()
	claimed := s.claimed
	settled := s.settled
	s.mu.Unlock()
	if claimed || settled {
		return
	}
	s.Close()
}

// WaitForCredential waits for the browser callback to complete the exchange, or
// for a cancellation to hand over to manual entry.
func (s *OpenRouterCallbackServer) WaitForCredential() (*OAuthCredential, error) {
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waitErr != nil {
		return nil, s.waitErr
	}
	return s.credential, nil
}

func (s *OpenRouterCallbackServer) stopListening() {
	s.mu.Lock()
	stopAbort := s.stopAbort
	timeout := s.timeout
	server := s.server
	s.mu.Unlock()
	if stopAbort != nil {
		s.stopAbortOnce.Do(func() { _ = stopAbort() })
	}
	if timeout != nil {
		timeout.Stop()
	}
	shutdownCallbackServer(server)
}

// Close releases the server and timers without settling a wait.
func (s *OpenRouterCallbackServer) Close() {
	s.mu.Lock()
	if s.settled {
		s.mu.Unlock()
		return
	}
	s.settled = true
	s.mu.Unlock()
	s.stopListening()
	close(s.done)
}

// OpenRouterAuthorizeURL builds the authorize URL for a callback and challenge.
func OpenRouterAuthorizeURL(callbackURL, challenge string) string {
	params := url.Values{}
	params.Set("callback_url", callbackURL)
	params.Set("code_challenge", challenge)
	params.Set("code_challenge_method", "S256")
	return OpenRouterAuthorizeURLBase() + "?" + params.Encode()
}

// OpenRouterAuthorizeURLBase is the authorize endpoint.
func OpenRouterAuthorizeURLBase() string { return OpenRouterAuthorizeEndpoint }

// LoginOpenRouter runs the OpenRouter PKCE login (upstream loginOpenRouter).
func LoginOpenRouter(interaction *AuthInteraction) (*OAuthCredential, error) {
	if interaction == nil {
		return nil, errAuthInteractionRequired
	}
	pkce, err := GeneratePKCE()
	if err != nil {
		return nil, err
	}
	callbackPath := "/oauth/callback/" + randomUUIDString()
	ctx := interaction.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	callback, err := StartOpenRouterCallbackServer(ctx, callbackPath, pkce.Verifier)
	if err != nil {
		return nil, err
	}
	defer callback.Close()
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
			Message:     "Complete sign-in in your browser, or paste the authorization code / redirect URL here:",
			Placeholder: callback.CallbackURL,
		})
		manualCh <- manualResult{input: input, err: perr}
		callback.CancelWait()
	}()

	if interaction.Notify != nil {
		interaction.Notify(AuthEvent{
			Type:    AuthEventProgress,
			Message: "Listening for OpenRouter OAuth callback on " + callback.CallbackURL,
		})
		interaction.Notify(AuthEvent{
			Type: AuthEventAuthURL,
			URL:  OpenRouterAuthorizeURL(callback.CallbackURL, pkce.Challenge),
			Instructions: "Complete sign-in in your browser. If the browser is on another machine, " +
				"paste the final redirect URL here.",
		})
	}

	credential, waitErr := callback.WaitForCredential()
	if waitErr != nil {
		// A manual prompt error wins over the callback outcome (upstream checks
		// manualError first).
		select {
		case manual := <-manualCh:
			if manual.err != nil {
				return nil, manual.err
			}
		default:
		}
		return nil, waitErr
	}
	if credential != nil {
		cancelManual()
		return credential, nil
	}
	manual := <-manualCh
	if manual.err != nil {
		return nil, manual.err
	}
	code, ok := ParseOpenRouterAuthorizationInput(manual.input)
	if !ok {
		return nil, errMissingAuthorizationCode
	}
	if interaction.Notify != nil {
		interaction.Notify(AuthEvent{Type: AuthEventProgress, Message: "Exchanging authorization code for an API key..."})
	}
	return ExchangeOpenRouterAuthorizationCode(ctx, code, pkce.Verifier)
}

// OpenRouterOAuth is the OpenRouter OAuth auth definition (upstream
// openRouterOAuth).
func OpenRouterOAuth() *OAuthAuth {
	return &OAuthAuth{
		Name:       "OpenRouter OAuth",
		LoginLabel: "Sign in with OpenRouter",
		Login:      LoginOpenRouter,
		Refresh: func(ctx context.Context, credential *OAuthCredential) (*OAuthCredential, error) {
			// OpenRouter hands out a permanent key, so refresh is a no-op.
			return credential, nil
		},
		ToAuth: accessTokenAuth,
	}
}

// randomUUIDString generates a v4 UUID for the callback path.
func randomUUIDString() string {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 10)
	}
	random[6] = (random[6] & 0x0f) | 0x40
	random[8] = (random[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(random[:])
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}
