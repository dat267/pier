package ai

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/dat267/pier/internal/jsnum"
)

// Port of auth/oauth/radius.ts: the Radius gateway OAuth flow (browser and
// device-code sign-in against a configured gateway).

const (
	RadiusCallbackPort  = 1456
	RadiusCallbackPath  = "/oauth/callback"
	radiusCallbackHost  = "127.0.0.1"
	radiusTokenSkewMS   = 60_000
	RadiusLoginBrowser  = "browser"
	RadiusLoginDevice   = "device-code"
	RadiusOAuthClientID = "pi-gateway"
	RadiusOAuthScope    = "gateway offline_access"
)

// RadiusRedirectURI is the OAuth redirect URI on the default callback port.
// The flow advertises radiusRedirectURI(), which follows
// PI_OAUTH_CALLBACK_PORT when a caller needs its own port.
const RadiusRedirectURI = "http://" + radiusCallbackHost + ":1456" + RadiusCallbackPath

// radiusRedirectURI is RadiusRedirectURI on the effective callback port.
func radiusRedirectURI() string {
	return fmt.Sprintf("http://%s:%d%s", radiusCallbackHost, oauthCallbackPort(RadiusCallbackPort), RadiusCallbackPath)
}

// radiusGatewayEndpointURL mirrors new URL(endpoint, gateway): API endpoints
// are rooted at the gateway origin even when its configured URL has a path.
func radiusGatewayEndpointURL(gateway, endpoint string) (string, error) {
	base, err := url.Parse(gateway)
	if err != nil {
		return "", err
	}
	resolved, err := base.Parse(endpoint)
	if err != nil {
		return "", err
	}
	return resolved.String(), nil
}

// RadiusOAuthOptions configure the Radius OAuth flow.
type RadiusOAuthOptions struct {
	Name    string
	Gateway string
}

// RadiusOAuthDiscovery is the gateway's discovery document.
type RadiusOAuthDiscovery struct {
	AuthorizationEndpoint string
}

// radiusOAuthResponseError carries the parsed OAuth error of a failed response.
type radiusOAuthResponseError struct {
	Status       int
	OAuthError   string
	ErrorMessage string
}

func (e *radiusOAuthResponseError) Error() string { return e.ErrorMessage }

// LoadRadiusOAuthDiscovery fetches the gateway's OAuth discovery document.
func LoadRadiusOAuthDiscovery(ctx context.Context, gateway string) (*RadiusOAuthDiscovery, error) {
	requestURL, err := radiusGatewayEndpointURL(gateway, "/v1/oauth")
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("accept", "application/json")
	response, err := doBoundedRequest(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, readErr := readCappedDocument(response.Body, oauthDocumentBodyLimit)
	if response.StatusCode >= 400 {
		return nil, fmt.Errorf("Could not load Radius OAuth config from %s: %d %s", gateway, response.StatusCode, string(raw))
	}
	if readErr != nil {
		return nil, readErr
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		// The reference reads `await response.json()`, so a number outside
		// float64 range that `authorizationEndpoint` never touches is not a
		// reason to reject the discovery document (D840).
		record, ok := parseJavaScriptRecord(raw)
		if !ok {
			return nil, fmt.Errorf("Invalid Radius OAuth config from %s", gateway)
		}
		parsed = record
	}
	// The endpoint is opened with the platform URL handler, so only an
	// http(s) URL is trusted (pi v1.5.0 radius.ts trustedHttpUrl).
	endpoint, ok := trustedHTTPURL(parsed["authorizationEndpoint"])
	if !ok {
		return nil, fmt.Errorf("Invalid Radius OAuth config from %s", gateway)
	}
	return &RadiusOAuthDiscovery{AuthorizationEndpoint: endpoint}, nil
}

// readRadiusOAuthError parses a failed response into a coded error.
func readRadiusOAuthError(response *http.Response, message string) error {
	raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	oauthError := ""
	description := ""
	if text := string(raw); text != "" {
		if value, err := decodeOrderedJSON([]byte(text)); err == nil {
			parsed := jsAnyValue(value)
			if parsed == nil {
				// JSON null throws when upstream reads data.error, so the catch
				// keeps the raw body as the description.
				description = text
			} else if record, ok := parsed.(map[string]any); ok {
				oauthError, _ = record["error"].(string)
				description, _ = record["error_description"].(string)
			}
		} else {
			description = text
		}
	}
	var detail string
	switch {
	case oauthError != "" && description != "":
		detail = oauthError + ": " + description
	case oauthError != "":
		detail = oauthError
	case description != "":
		detail = description
	default:
		detail = strconv.Itoa(response.StatusCode)
	}
	return &radiusOAuthResponseError{
		Status:       response.StatusCode,
		OAuthError:   oauthError,
		ErrorMessage: message + ": " + detail,
	}
}

// postRadiusGatewayForm posts one form-encoded OAuth request to the gateway
// and returns the decoded body, reporting cancellation the way every Radius
// login step does.
func postRadiusGatewayForm(ctx context.Context, gateway, path string, form url.Values, failurePrefix string) ([]byte, error) {
	requestURL, err := radiusGatewayEndpointURL(gateway, path)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	request.Header.Set("accept", "application/json")
	request.Header.Set("content-type", "application/x-www-form-urlencoded")
	response, err := doBoundedRequest(request)
	if err != nil {
		if ctx != nil && ctx.Err() != nil {
			return nil, errLoginCancelled
		}
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode >= 400 {
		return nil, readRadiusOAuthError(response, failurePrefix)
	}
	raw, readErr := readCappedDocument(response.Body, oauthDocumentBodyLimit)
	if readErr != nil {
		return nil, readErr
	}
	return raw, nil
}

// RequestRadiusOAuthToken posts a token request to the gateway.
func RequestRadiusOAuthToken(ctx context.Context, gateway string, fields map[string]string) (*OAuthCredential, error) {
	form := url.Values{}
	for key, value := range fields {
		form.Set(key, value)
	}
	raw, err := postRadiusGatewayForm(ctx, gateway, "/v1/oauth/token", form, "Radius OAuth token request failed")
	if err != nil {
		return nil, err
	}
	var payload struct {
		AccessToken  string  `json:"access_token"`
		RefreshToken string  `json:"refresh_token"`
		ExpiresIn    float64 `json:"expires_in"`
		Scope        string  `json:"scope"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		record, ok := parseJavaScriptRecord(raw)
		if !ok {
			return nil, err
		}
		// JSON.parse accepts numbers outside float64 range as Infinity, so
		// read the typed fields from the tolerant record instead of discarding
		// the token. A present field of the wrong type still fails as before.
		if value, present := record["access_token"]; present {
			text, isString := value.(string)
			if !isString {
				return nil, err
			}
			payload.AccessToken = text
		}
		if value, present := record["refresh_token"]; present {
			text, isString := value.(string)
			if !isString {
				return nil, err
			}
			payload.RefreshToken = text
		}
		if value, present := record["scope"]; present {
			text, isString := value.(string)
			if !isString {
				return nil, err
			}
			payload.Scope = text
		}
		if value, present := record["expires_in"]; present {
			number, isNumber := value.(float64)
			if !isNumber {
				return nil, err
			}
			payload.ExpiresIn = number
		}
	}
	extra := map[string]json.RawMessage{}
	if payload.Scope != "" {
		extra["scope"] = jsonRawString(payload.Scope)
	}
	return &OAuthCredential{
		Access:  payload.AccessToken,
		Refresh: payload.RefreshToken,
		Expires: oauthExpiryFromLifetime(payload.ExpiresIn, float64(radiusTokenSkewMS)),
		Extra:   extra}, nil
}

// RadiusCallbackServer is the Radius loopback callback server. When the fixed
// port is unavailable the wait reports no code so the caller errors.
type RadiusCallbackServer struct {
	server      *http.Server
	unavailable bool

	mu          sync.Mutex
	claimed     bool
	settled     bool
	done        chan struct{}
	code        string
	credential  *OAuthCredential
	waitErr     error
	stopAbort   func() bool
	stopAbortMu sync.Once
}

// StartRadiusCallbackServer serves the fixed-port OAuth callback. complete runs
// the code exchange before the browser page is sent, as upstream's callback
// server does, so a failure shows on the page and ends the wait with it.
func StartRadiusCallbackServer(ctx context.Context, expectedState string, complete func(code string) (*OAuthCredential, error)) *RadiusCallbackServer {
	callback := &RadiusCallbackServer{done: make(chan struct{})}
	listener, err := net.Listen("tcp", fmt.Sprintf("%s:%d", radiusCallbackHost, oauthCallbackPort(RadiusCallbackPort)))
	if err != nil {
		// Settled already: the deferred Close must not close done again.
		callback.unavailable = true
		callback.settled = true
		close(callback.done)
		return callback
	}
	if ctx != nil {
		callback.stopAbort = context.AfterFunc(ctx, func() { callback.finish("") })
	}
	mux := http.NewServeMux()
	mux.HandleFunc(RadiusCallbackPath, func(writer http.ResponseWriter, request *http.Request) {
		sendPage := func(status int, html string) {
			writeCallbackPage(writer, status, html)
		}
		query := request.URL.Query()
		// callback-server.ts answers 404 for any non-GET before it reads the
		// query, so a POSTed callback never reaches the code exchange.
		if request.Method != http.MethodGet || request.URL.Path != RadiusCallbackPath {
			sendPage(http.StatusNotFound, OAuthErrorHTML("Callback route not found.", ""))
			return
		}
		if query.Get("state") != expectedState {
			sendPage(http.StatusBadRequest, OAuthErrorHTML("State mismatch.", ""))
			return
		}
		// A repeated or concurrent callback must not run the code exchange
		// again (pi v1.7.0 auth/oauth/callback-server.ts: claimed || settled).
		if callback.isClaimedOrSettled() {
			sendPage(http.StatusConflict, OAuthErrorHTML("This sign-in has already been handled.", ""))
			return
		}
		if oauthError := query.Get("error"); oauthError != "" {
			description := cmp.Or(query.Get("error_description"), oauthError)
			// The shared handler's denial page names the provider and puts the
			// description in the details block (callback-server.ts).
			sendPage(http.StatusBadRequest, OAuthErrorHTML("Radius authorization failed.", description))
			callback.settle("", nil, errors.New("Radius authorization failed: "+description))
			return
		}
		code := query.Get("code")
		if code == "" {
			sendPage(http.StatusBadRequest, OAuthErrorHTML("Missing authorization code.", ""))
			return
		}
		if !callback.claim() {
			sendPage(http.StatusConflict, OAuthErrorHTML("This sign-in has already been handled.", ""))
			return
		}
		var credential *OAuthCredential
		var exchangeErr error
		if complete != nil {
			credential, exchangeErr = complete(code)
		}
		if exchangeErr != nil {
			sendPage(http.StatusBadGateway, OAuthErrorHTML("Radius sign-in failed.", exchangeErr.Error()))
			callback.settle(code, nil, exchangeErr)
			return
		}
		sendPage(http.StatusOK, OAuthSuccessHTML("Signed in to Radius. You may now close this page."))
		callback.settle(code, credential, nil)
	})
	callback.server = newOAuthCallbackHTTPServer(mux)
	go func() { _ = callback.server.Serve(listener) }()
	return callback
}

func (s *RadiusCallbackServer) isClaimedOrSettled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.claimed || s.settled
}

// claim reserves the code exchange for one callback; false when another
// callback already holds it or the wait has settled.
func (s *RadiusCallbackServer) claim() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.claimed || s.settled {
		return false
	}
	s.claimed = true
	return true
}

func (s *RadiusCallbackServer) finish(code string) {
	s.settle(code, nil, nil)
}

func (s *RadiusCallbackServer) settle(code string, credential *OAuthCredential, waitErr error) {
	s.mu.Lock()
	if s.settled {
		s.mu.Unlock()
		return
	}
	s.settled = true
	s.code = code
	s.credential = credential
	s.waitErr = waitErr
	s.mu.Unlock()
	close(s.done)
}

// Wait returns the exchange result, the exchange error, or nil when the wait
// was cancelled or the listener was unavailable.
func (s *RadiusCallbackServer) Wait() (*OAuthCredential, error) {
	if s.unavailable {
		return nil, nil
	}
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.credential, s.waitErr
}

// WaitForCode waits for the callback; ok is false when unavailable or
// cancelled.
func (s *RadiusCallbackServer) WaitForCode() (string, bool) {
	if s.unavailable {
		return "", false
	}
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.code == "" {
		return "", false
	}
	return s.code, true
}

// Close releases the server and its context registration.
func (s *RadiusCallbackServer) Close() {
	s.finish("")
	if s.stopAbort != nil {
		s.stopAbortMu.Do(func() { _ = s.stopAbort() })
	}
	shutdownCallbackServer(s.server)
}

// LoginRadiusWithBrowser runs the browser sign-in (upstream loginWithBrowser).
func LoginRadiusWithBrowser(interaction *AuthInteraction, gateway, authorizationEndpoint string) (*OAuthCredential, error) {
	if interaction == nil {
		return nil, errAuthInteractionRequired
	}
	pkce, err := GeneratePKCE()
	if err != nil {
		return nil, err
	}
	state := randomUUIDString()
	parsed, err := url.Parse(authorizationEndpoint)
	if err != nil {
		return nil, err
	}
	query := parsed.Query()
	query.Set("response_type", "code")
	query.Set("client_id", RadiusOAuthClientID)
	query.Set("redirect_uri", radiusRedirectURI())
	query.Set("scope", RadiusOAuthScope)
	query.Set("code_challenge", pkce.Challenge)
	query.Set("code_challenge_method", "S256")
	query.Set("handoff", "url")
	query.Set("state", state)
	parsed.RawQuery = query.Encode()

	ctx := interaction.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	callbackServer := StartRadiusCallbackServer(ctx, state, func(code string) (*OAuthCredential, error) {
		return RequestRadiusOAuthToken(ctx, gateway, map[string]string{
			"grant_type":    "authorization_code",
			"client_id":     RadiusOAuthClientID,
			"redirect_uri":  radiusRedirectURI(),
			"code":          code,
			"code_verifier": pkce.Verifier,
		})
	})
	if interaction.Notify != nil {
		interaction.Notify(AuthEvent{
			Type:    AuthEventProgress,
			Message: "Listening for OAuth callback on " + radiusRedirectURI(),
		})
		interaction.Notify(AuthEvent{
			Type:         AuthEventAuthURL,
			URL:          parsed.String(),
			Instructions: "Continue in your browser.",
		})
	}
	defer callbackServer.Close()

	credential, waitErr := callbackServer.Wait()
	if waitErr != nil {
		return nil, waitErr
	}
	if credential == nil {
		if ctx.Err() != nil {
			return nil, errLoginCancelled
		}
		return nil, errors.New("OAuth callback did not complete.")
	}
	return credential, nil
}

// RadiusDeviceAuthorization is one device authorization response.
type RadiusDeviceAuthorization struct {
	DeviceCode      string
	UserCode        string
	VerificationURI string
	ExpiresIn       int
	IntervalSeconds *float64
}

// RequestRadiusDeviceAuthorization starts the device authorization.
func RequestRadiusDeviceAuthorization(ctx context.Context, gateway string) (*RadiusDeviceAuthorization, error) {
	form := url.Values{}
	form.Set("client_id", RadiusOAuthClientID)
	form.Set("scope", RadiusOAuthScope)
	raw, err := postRadiusGatewayForm(ctx, gateway, "/v1/oauth/device", form, "Radius OAuth device authorization failed")
	if err != nil {
		return nil, err
	}
	payload, ok := parseJavaScriptRecord(raw)
	if !ok {
		var fallback map[string]any
		if err := json.Unmarshal(raw, &fallback); err != nil {
			return nil, err
		}
		payload = fallback
	}
	deviceCode, _ := payload["device_code"].(string)
	userCode, _ := payload["user_code"].(string)
	expiresIn, hasExpiry := payload["expires_in"].(float64)
	if deviceCode == "" || userCode == "" || !hasExpiry || expiresIn == 0 {
		return nil, errors.New("Radius OAuth device authorization response is missing required fields")
	}
	// The verification URI is opened in the browser, so only a normalized
	// http(s) URL is trusted (pi v1.5.0 radius.ts trustedHttpUrl).
	verificationURI, ok := trustedHTTPURL(payload["verification_uri"])
	if !ok {
		return nil, errors.New("Untrusted verification_uri in Radius OAuth device authorization response")
	}
	device := &RadiusDeviceAuthorization{
		DeviceCode: deviceCode, UserCode: userCode,
		VerificationURI: verificationURI, ExpiresIn: jsnum.ToInt(expiresIn),
	}
	if interval, ok := payload["interval"].(float64); ok {
		device.IntervalSeconds = &interval
	}
	return device, nil
}

// LoginRadiusWithDeviceCode runs the device-code sign-in.
func LoginRadiusWithDeviceCode(interaction *AuthInteraction, gateway string) (*OAuthCredential, error) {
	if interaction == nil {
		return nil, errAuthInteractionRequired
	}
	ctx := interaction.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	device, err := RequestRadiusDeviceAuthorization(ctx, gateway)
	if err != nil {
		return nil, err
	}
	if interaction.Notify != nil {
		event := AuthEvent{
			Type: AuthEventDeviceCode, UserCode: device.UserCode,
			VerificationURI: device.VerificationURI, ExpiresSeconds: device.ExpiresIn,
		}
		if device.IntervalSeconds != nil {
			event.IntervalSeconds = *device.IntervalSeconds
		}
		interaction.Notify(event)
	}
	expiresIn := device.ExpiresIn
	return PollOAuthDeviceCodeFlow(OAuthDeviceCodePollOptions[*OAuthCredential]{
		IntervalSeconds:  device.IntervalSeconds,
		ExpiresInSeconds: &expiresIn,
		Ctx:              ctx,
		Poll: func() (OAuthDeviceCodePollResult[*OAuthCredential], error) {
			credentials, err := RequestRadiusOAuthToken(ctx, gateway, map[string]string{
				"grant_type":  deviceCodeGrantType,
				"client_id":   RadiusOAuthClientID,
				"device_code": device.DeviceCode,
			})
			if err == nil {
				return OAuthDeviceCodePollResult[*OAuthCredential]{Status: "complete", Value: credentials}, nil
			}
			responseErr, ok := errors.AsType[*radiusOAuthResponseError](err)
			if !ok {
				return OAuthDeviceCodePollResult[*OAuthCredential]{Status: "failed", Message: err.Error()}, nil
			}
			switch responseErr.OAuthError {
			case "authorization_pending":
				return OAuthDeviceCodePollResult[*OAuthCredential]{Status: "pending"}, nil
			case "slow_down":
				return OAuthDeviceCodePollResult[*OAuthCredential]{Status: "slow_down"}, nil
			case "expired_token":
				return OAuthDeviceCodePollResult[*OAuthCredential]{
					Status: "failed", Message: "Device authorization expired.",
				}, nil
			case "access_denied":
				return OAuthDeviceCodePollResult[*OAuthCredential]{
					Status: "failed", Message: "Device authorization was denied.",
				}, nil
			default:
				return OAuthDeviceCodePollResult[*OAuthCredential]{Status: "failed", Message: err.Error()}, nil
			}
		},
	})
}

// CreateRadiusOAuth builds the Radius OAuth auth definition (upstream
// createRadiusOAuth).
func CreateRadiusOAuth(options RadiusOAuthOptions) *OAuthAuth {
	gateway := NormalizeRadiusGatewayURL(options.Gateway)
	return &OAuthAuth{
		Name:       options.Name,
		LoginLabel: "Sign in with " + options.Name,
		Login: func(interaction *AuthInteraction) (*OAuthCredential, error) {
			if interaction == nil {
				return nil, errAuthInteractionRequired
			}
			method, err := interaction.Prompt(AuthPrompt{
				Type:    AuthPromptSelect,
				Message: "Sign in to " + options.Name + ":",
				SelectOptions: []AuthSelectOption{
					{ID: RadiusLoginBrowser, Label: "Sign in with browser (recommended)"},
					{ID: RadiusLoginDevice, Label: "Sign in with device code (when signing in from another device)"},
				},
			})
			if err != nil {
				return nil, err
			}
			switch method {
			case RadiusLoginDevice:
				return LoginRadiusWithDeviceCode(interaction, gateway)
			case RadiusLoginBrowser:
				ctx := interaction.Ctx
				if ctx == nil {
					ctx = context.Background()
				}
				discovery, err := LoadRadiusOAuthDiscovery(ctx, gateway)
				if err != nil {
					return nil, err
				}
				return LoginRadiusWithBrowser(interaction, gateway, discovery.AuthorizationEndpoint)
			default:
				return nil, fmt.Errorf("Unknown %s sign-in method: %s", options.Name, method)
			}
		},
		Refresh: func(ctx context.Context, credential *OAuthCredential) (*OAuthCredential, error) {
			if credential == nil {
				return nil, errCredentialRequired
			}
			return RequestRadiusOAuthToken(ctx, gateway, map[string]string{
				"grant_type":    "refresh_token",
				"client_id":     RadiusOAuthClientID,
				"refresh_token": credential.Refresh,
			})
		},
		ToAuth: accessTokenAuth,
	}
}
