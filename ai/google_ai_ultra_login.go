package ai

// Port of the interactive half of auth/oauth/google-ai-ultra.ts (pi v1.10.0
// e456b5e5d): Google OAuth for the AI Ultra plan with a loopback callback,
// PKCE and DPoP.

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"
)

const (
	googleAIUltraAuthorizeURL       = "https://accounts.google.com/o/oauth2/v2/auth"
	googleAIUltraCallbackPath       = "/oauth2callback"
	googleAIUltraScopes             = "openid email profile " + googleAIUltraQuotaScope
	googleAIUltraCallbackTimeout    = 10 * time.Minute
	googleAIUltraUnpaidTermsMessage = "Requests on the Google AI Ultra plan follow Google's Unpaid Services terms: " +
		"Google may log and review prompts and responses."
	googleAIUltraUnpaidTermsURL = "https://ai.google.dev/gemini-api/terms#unpaid-services"
	// googleAIUltraProviderName is the providerName the shared callback
	// server puts on its pages and failure messages.
	googleAIUltraProviderName = "Google AI Ultra plan"
)

// googleAIUltraCallbackServer is the loopback callback for one sign-in. The
// exchange runs inside the callback so the browser page can show a failed
// exchange instead of "Signed in".
type googleAIUltraCallbackServer struct {
	server      *http.Server
	RedirectURI string
	outcome     *oauthCallbackOutcome[*OAuthCredential]
}

// startGoogleAIUltraCallbackServer binds a free loopback port and serves the
// callback. session's RedirectURI is filled in before the handler settles.
func startGoogleAIUltraCallbackServer(ctx context.Context, client GoogleAIUltraClient, state string, session *googleAIUltraSignInSession) (*googleAIUltraCallbackServer, error) {
	listener, err := net.Listen("tcp", oauthCallbackHost()+":0")
	if err != nil {
		return nil, err
	}
	port := 0
	if address, ok := listener.Addr().(*net.TCPAddr); ok {
		port = address.Port
	}
	outcome := newOAuthCallbackOutcome[*OAuthCredential]()
	server := &googleAIUltraCallbackServer{
		RedirectURI: fmt.Sprintf("http://localhost:%d%s", port, googleAIUltraCallbackPath),
		outcome:     &outcome,
	}
	session.RedirectURI = server.RedirectURI
	mux := http.NewServeMux()
	mux.HandleFunc(googleAIUltraCallbackPath, func(writer http.ResponseWriter, request *http.Request) {
		writeHTML := func(status int, body string) { writeCallbackPage(writer, status, body) }
		query := request.URL.RawQuery
		if request.Method != http.MethodGet || request.URL.Path != googleAIUltraCallbackPath {
			writeHTML(http.StatusNotFound, OAuthErrorHTML("Callback route not found.", ""))
			return
		}
		if urlSearchParamsGet(query, "state") != state {
			writeHTML(http.StatusBadRequest, OAuthErrorHTML("State mismatch.", ""))
			return
		}
		// pi v1.10.0 (23b38e60d) auth/oauth/callback-server.ts checks claimed or
		// settled, settles an error redirect, and claims only once a code is
		// present: a codeless hit is a 400 that leaves the sign-in open for the
		// real redirect.
		if server.outcome.isSettled() {
			writeHTML(http.StatusConflict, OAuthErrorHTML("This sign-in has already been handled.", ""))
			return
		}
		if errParam := urlSearchParamsGet(query, "error"); errParam != "" {
			description := errParam
			if urlSearchParamsHas(query, "error_description") {
				description = urlSearchParamsGet(query, "error_description")
			}
			writeHTML(http.StatusBadRequest, OAuthErrorHTML(googleAIUltraProviderName+" authorization failed.", description))
			server.outcome.fail(fmt.Errorf("%s authorization failed: %s", googleAIUltraProviderName, description))
			return
		}
		code := urlSearchParamsGet(query, "code")
		if code == "" {
			writeHTML(http.StatusBadRequest, OAuthErrorHTML("Missing authorization code.", ""))
			return
		}
		// Claim before the exchange, so a second request for the same single-use
		// code is refused instead of racing this one to settle the sign-in.
		if !server.outcome.claim() {
			writeHTML(http.StatusConflict, OAuthErrorHTML("This sign-in has already been handled.", ""))
			return
		}
		if notify := authInteractionNotifyFromContext(ctx); notify != nil {
			notify(AuthEvent{Type: AuthEventProgress, Message: "Finishing sign-in..."})
		}
		// The flow context, not the browser request: the browser may close the
		// tab after the redirect, and the code is single-use.
		credential, err := completeGoogleAIUltraSignIn(ctx, client, code, *session)
		if err != nil {
			writeHTML(http.StatusBadGateway, OAuthErrorHTML(googleAIUltraProviderName+" sign-in failed.", err.Error()))
			server.outcome.reject(err)
			return
		}
		writeHTML(http.StatusOK, OAuthSuccessHTML("Signed in to "+googleAIUltraProviderName+". You may now close this page."))
		server.outcome.deliver(credential)
	})
	server.server = newOAuthCallbackHTTPServer(mux)
	go func() { _ = server.server.Serve(listener) }()
	return server, nil
}

// Close shuts the callback server down and releases a pending wait.
func (s *googleAIUltraCallbackServer) Close() {
	s.outcome.CancelWait()
	shutdownCallbackServer(s.server)
}

// LoginGoogleAIUltra runs the interactive Google AI Ultra sign-in (upstream
// login): a loopback callback and a concurrent manual paste, whichever settles
// first.
func LoginGoogleAIUltra(client GoogleAIUltraClient, interaction *AuthInteraction) (*OAuthCredential, error) {
	if interaction == nil {
		return nil, errAuthInteractionRequired
	}
	pkce, err := GeneratePKCE()
	if err != nil {
		return nil, err
	}
	state := googleAIUltraRandomToken(32)
	nonce := googleAIUltraRandomToken(32)
	key, err := createGoogleAIUltraDpopKey()
	if err != nil {
		return nil, err
	}
	session := &googleAIUltraSignInSession{Verifier: pkce.Verifier, Nonce: nonce, DpopKey: key}

	parent := interaction.Ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, googleAIUltraCallbackTimeout)
	defer cancel()
	if interaction.Notify != nil {
		ctx = context.WithValue(ctx, authInteractionNotifyKey{}, interaction.Notify)
	}
	server, err := startGoogleAIUltraCallbackServer(ctx, client, state, session)
	if err != nil {
		return nil, err
	}
	defer server.Close()

	params := url.Values{
		"client_id":             {client.ClientID},
		"redirect_uri":          {server.RedirectURI},
		"response_type":         {"code"},
		"scope":                 {googleAIUltraScopes},
		"code_challenge":        {pkce.Challenge},
		"code_challenge_method": {"S256"},
		"state":                 {state},
		"nonce":                 {nonce},
	}
	authorizeURL := googleAIUltraAuthorizeURL + "?" + params.Encode()
	if interaction.Notify != nil {
		interaction.Notify(AuthEvent{
			Type: AuthEventAuthURL, URL: authorizeURL,
			Instructions: "Continue with Google in your browser. If the browser is on another machine, " +
				"paste the final URL from its address bar here:",
		})
		// Google's branding rules ask for this notice at sign-in. It comes after
		// the link because clients may clear earlier output when they show it.
		interaction.Notify(AuthEvent{
			Type:    AuthEventInfo,
			Message: googleAIUltraUnpaidTermsMessage,
			Links:   []AuthInfoLink{{Label: "Unpaid Services terms", URL: googleAIUltraUnpaidTermsURL}},
		})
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
			Message:     "Continue with Google in your browser. If the browser is on another machine, paste the final URL from its address bar here:",
			Placeholder: server.RedirectURI,
		})
		// The callback wait races this prompt (upstream
		// waitForCallbackOrManualInput cancels the callback when the prompt
		// settles), so a pasted URL completes the login instead of waiting for
		// a browser that never comes.
		server.outcome.CancelWait()
		manualCh <- manualResult{input: input, err: perr}
	}()

	// Race the callback wait against the login context: a manual prompt that
	// never settles must not pin the login after the caller cancels (H21).
	type waitResult struct {
		credential *OAuthCredential
		ok         bool
	}
	waitCh := make(chan waitResult, 1)
	go func() {
		credential, ok := server.outcome.wait()
		waitCh <- waitResult{credential, ok}
	}()
	var credential *OAuthCredential
	var ok bool
	select {
	case waited := <-waitCh:
		credential, ok = waited.credential, waited.ok
	case <-ctx.Done():
		server.outcome.CancelWait()
		return nil, errLoginCancelled
	}
	if ok {
		cancelManual()
		return credential, nil
	}
	// A callback failure ends the sign-in; only a manual-entry handoff waits for
	// the prompt (pi v1.10.0 e456b5e5d callback-server.ts wait()).
	if lastErr := server.outcome.LastError(); lastErr != nil {
		return nil, lastErr
	}
	var manual manualResult
	select {
	case manual = <-manualCh:
	case <-ctx.Done():
		server.outcome.CancelWait()
		return nil, errLoginCancelled
	}
	if manual.err != nil {
		return nil, manual.err
	}
	code, err := googleAIUltraRedirectCode(manual.input, state)
	if err != nil {
		return nil, err
	}
	if interaction.Notify != nil {
		interaction.Notify(AuthEvent{Type: AuthEventProgress, Message: "Finishing sign-in..."})
	}
	return completeGoogleAIUltraSignIn(ctx, client, code, *session)
}

// authInteractionNotifyFromContext is a hook for the callback handler to report
// progress; the sign-in passes its interaction through the flow context.
type authInteractionNotifyKey struct{}

func authInteractionNotifyFromContext(ctx context.Context) func(AuthEvent) {
	notify, _ := ctx.Value(authInteractionNotifyKey{}).(func(AuthEvent))
	return notify
}
