package ai

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Port of packages/ai/test/google-ai-ultra-oauth.test.ts (pi v1.10.0
// e456b5e5d, auth/oauth/google-ai-ultra.ts). The sign-in half (callback server,
// pasted URL, ID token check) arrives with the login port; these cases pin the
// DPoP proof and the token refresh.

const googleAIUltraTestServerDate = "Wed, 25 Nov 2026 12:00:00 GMT"

type googleAIUltraTokenServer struct {
	mu        sync.Mutex
	proofs    []googleAIUltraProofClaims
	responses []googleAIUltraTestResponse
	calls     int
}

type googleAIUltraTestResponse struct {
	status  int
	body    string
	headers map[string]string
}

func (s *googleAIUltraTokenServer) handler(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	proof := r.Header.Get("DPoP")
	claims := googleAIUltraProofClaims{}
	parts := strings.Split(proof, ".")
	if len(parts) == 3 {
		if payload, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil {
			_ = json.Unmarshal(payload, &claims)
		}
	}
	s.proofs = append(s.proofs, claims)
	response := googleAIUltraTestResponse{status: 200, body: `{"access_token":"new","expires_in":3599}`}
	if s.calls < len(s.responses) {
		response = s.responses[s.calls]
	}
	s.calls++
	for name, value := range response.headers {
		w.Header().Set(name, value)
	}
	w.WriteHeader(response.status)
	_, _ = w.Write([]byte(response.body))
}

func newGoogleAIUltraCredential(t *testing.T) *OAuthCredential {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwk := googleAIUltraDpopKey{
		Kty: "EC", Crv: "P-256",
		X: base64.RawURLEncoding.EncodeToString(key.X.FillBytes(make([]byte, 32))),
		Y: base64.RawURLEncoding.EncodeToString(key.Y.FillBytes(make([]byte, 32))),
		D: base64.RawURLEncoding.EncodeToString(key.D.FillBytes(make([]byte, 32))),
	}
	raw, err := MarshalJSON(jwk)
	if err != nil {
		t.Fatal(err)
	}
	return &OAuthCredential{
		Access: "old", Refresh: "refresh-token", Expires: 0,
		Extra: map[string]json.RawMessage{"dpopKey": raw}}
}

func newGoogleAIUltraTokenServer(t *testing.T, responses ...googleAIUltraTestResponse) (*googleAIUltraTokenServer, *httptest.Server) {
	t.Helper()
	state := &googleAIUltraTokenServer{responses: responses}
	server := httptest.NewServer(http.HandlerFunc(state.handler))
	return state, server
}

func TestGoogleAIUltraRefreshRetriesWithServerTime(t *testing.T) {
	state, server := newGoogleAIUltraTokenServer(t,
		googleAIUltraTestResponse{status: 400, body: `{"error":"invalid_dpop_proof"}`, headers: map[string]string{"date": googleAIUltraTestServerDate}},
		googleAIUltraTestResponse{status: 200, body: `{"access_token":"new","expires_in":3599}`, headers: map[string]string{"dpop-nonce": "n1"}},
	)
	defer server.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = server.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	oauth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"})
	next, err := oauth.Refresh(context.Background(), newGoogleAIUltraCredential(t))
	if err != nil {
		t.Fatal(err)
	}
	if state.calls != 2 || len(state.proofs) != 2 {
		t.Fatalf("calls = %d, want 2", state.calls)
	}
	serverTime := int64(0)
	if parsed, err := http.ParseTime(googleAIUltraTestServerDate); err == nil {
		serverTime = parsed.Unix()
	}
	if state.proofs[1].Iat != serverTime {
		t.Errorf("second proof iat = %d, want the server time %d", state.proofs[1].Iat, serverTime)
	}
	if state.proofs[1].Jti == state.proofs[0].Jti {
		t.Error("the retry reused the jti")
	}
	if next.Access != "new" {
		t.Errorf("access = %q, want new", next.Access)
	}
	if nonce := googleAIUltraExtraString(next, googleAIUltraDpopNonceKey); nonce != "n1" {
		t.Errorf("dpopNonce = %q, want n1", nonce)
	}
}

func TestGoogleAIUltraRefreshHandlesNonceThenClock(t *testing.T) {
	state, server := newGoogleAIUltraTokenServer(t,
		googleAIUltraTestResponse{status: 400, body: `{"error":"use_dpop_nonce"}`, headers: map[string]string{"dpop-nonce": "n1", "date": googleAIUltraTestServerDate}},
		googleAIUltraTestResponse{status: 400, body: `{"error":"invalid_dpop_proof"}`, headers: map[string]string{"date": googleAIUltraTestServerDate}},
		googleAIUltraTestResponse{status: 200, body: `{"access_token":"new","expires_in":3599}`},
	)
	defer server.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = server.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	oauth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"})
	if _, err := oauth.Refresh(context.Background(), newGoogleAIUltraCredential(t)); err != nil {
		t.Fatal(err)
	}
	nonces := []string{}
	for _, proof := range state.proofs {
		nonces = append(nonces, proof.Nonce)
	}
	if want := []string{"", "n1", "n1"}; !slices.Equal(nonces, want) {
		t.Errorf("nonces = %v, want %v", nonces, want)
	}
	serverTime := int64(0)
	if parsed, err := http.ParseTime(googleAIUltraTestServerDate); err == nil {
		serverTime = parsed.Unix()
	}
	if state.proofs[2].Iat != serverTime {
		t.Errorf("third proof iat = %d, want %d", state.proofs[2].Iat, serverTime)
	}
}

func TestGoogleAIUltraRefreshKeepsTheWorkingNonce(t *testing.T) {
	_, server := newGoogleAIUltraTokenServer(t,
		googleAIUltraTestResponse{status: 400, body: `{"error":"use_dpop_nonce"}`, headers: map[string]string{"dpop-nonce": "n2"}},
		googleAIUltraTestResponse{status: 200, body: `{"access_token":"new","expires_in":3599}`},
	)
	defer server.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = server.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	credential := newGoogleAIUltraCredential(t)
	credential.Extra[googleAIUltraDpopNonceKey] = json.RawMessage(`"n1"`)
	oauth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"})
	next, err := oauth.Refresh(context.Background(), credential)
	if err != nil {
		t.Fatal(err)
	}
	if nonce := googleAIUltraExtraString(next, googleAIUltraDpopNonceKey); nonce != "n2" {
		t.Errorf("dpopNonce = %q, want n2", nonce)
	}
}

// Reference: pi v1.12.0 (145f6b3a1) auth/oauth/google-ai-ultra.ts
// describeTokenError trims with String.prototype.trim: a trailing U+FEFF is
// removed while a trailing U+0085 is kept.
func TestGoogleAIUltraTokenErrorTrimsLikeJavaScript(t *testing.T) {
	body := googleAIUltraTokenResponse{ErrorDescription: "bad\u0085\uFEFF"}
	got := describeGoogleAIUltraTokenError("Google sign-in failed", 400, body)
	want := "Google sign-in failed: 400  bad\u0085"
	if got != want {
		t.Fatalf("described error = %q, want %q", got, want)
	}
}

func TestGoogleAIUltraRefreshAsksToSignInAgain(t *testing.T) {
	for _, code := range []string{"invalid_grant", "unauthorized_client"} {
		t.Run(code, func(t *testing.T) {
			_, server := newGoogleAIUltraTokenServer(t, googleAIUltraTestResponse{status: 400, body: `{"error":"` + code + `"}`})
			defer server.Close()
			previous := googleAIUltraTokenURLValue
			googleAIUltraTokenURLValue = server.URL
			defer func() { googleAIUltraTokenURLValue = previous }()

			oauth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"})
			_, err := oauth.Refresh(context.Background(), newGoogleAIUltraCredential(t))
			if err == nil || !strings.Contains(err.Error(), "Please sign in again.") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestGoogleAIUltraRefreshGivesUpAfterOneClockRetry(t *testing.T) {
	state, server := newGoogleAIUltraTokenServer(t,
		googleAIUltraTestResponse{status: 400, body: `{"error":"invalid_dpop_proof"}`, headers: map[string]string{"date": googleAIUltraTestServerDate}},
		googleAIUltraTestResponse{status: 400, body: `{"error":"invalid_dpop_proof"}`, headers: map[string]string{"date": googleAIUltraTestServerDate}},
	)
	defer server.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = server.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	oauth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"})
	_, err := oauth.Refresh(context.Background(), newGoogleAIUltraCredential(t))
	if err == nil || !strings.Contains(err.Error(), "Google token refresh failed: 400 invalid_dpop_proof") {
		t.Fatalf("err = %v", err)
	}
	if state.calls != 2 {
		t.Errorf("calls = %d, want 2", state.calls)
	}
}

// The proof is a verifiable ES256 JWT over the token endpoint with Google's
// required header and claims.
func TestGoogleAIUltraDpopProofShape(t *testing.T) {
	credential := newGoogleAIUltraCredential(t)
	key, err := googleAIUltraReadDpopKey(credential)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := createGoogleAIUltraDpopProof(key, googleAIUltraProofClaims{Jti: "jti-1", Htm: "POST", Htu: googleAIUltraTokenURLValue, Iat: 1234})
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(proof, ".")
	if len(parts) != 3 {
		t.Fatalf("proof = %q", proof)
	}
	headerJSON, _ := base64.RawURLEncoding.DecodeString(parts[0])
	var header struct {
		Typ string `json:"typ"`
		Alg string `json:"alg"`
		Jwk struct {
			Kty, Crv, X, Y string
		} `json:"jwk"`
	}
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		t.Fatal(err)
	}
	if header.Typ != "dpop+jwt" || header.Alg != "ES256" || header.Jwk.Kty != "EC" || header.Jwk.Crv != "P-256" {
		t.Fatalf("header = %s", headerJSON)
	}
	payloadJSON, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var payload googleAIUltraProofClaims
	if err := json.Unmarshal(payloadJSON, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Jti != "jti-1" || payload.Htm != "POST" || payload.Htu != googleAIUltraTokenURLValue || payload.Iat != 1234 {
		t.Fatalf("payload = %s", payloadJSON)
	}

	public, err := googleAIUltraPublicKey(key)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(signature) != 64 {
		t.Fatalf("signature = %d bytes, %v", len(signature), err)
	}
	r := new(big.Int).SetBytes(signature[:32])
	s := new(big.Int).SetBytes(signature[32:])
	if !ecdsa.Verify(public, digest[:], r, s) {
		t.Fatal("the DPoP signature does not verify")
	}
}

func googleAIUltraTestIDToken(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

// pi v1.10.0 e456b5e5d (auth/oauth/google-ai-ultra.ts finishSignIn): the
// exchange sends the PKCE verifier and the plan's scope, and the credential
// keeps the DPoP key.
func TestGoogleAIUltraCompleteSignIn(t *testing.T) {
	var form url.Values
	var dpop string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, _ = url.ParseQuery(string(body))
		dpop = r.Header.Get("DPoP")
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"access","refresh_token":"refresh","expires_in":3599,`+
			`"scope":"openid email profile https://www.googleapis.com/auth/generative-language.peruserquota",`+
			`"id_token":`+strconvQuote(googleAIUltraTestIDToken(t, map[string]any{
			"iss": "https://accounts.google.com", "aud": "app-client", "nonce": "nonce-1",
			"exp": time.Now().Add(time.Hour).Unix(),
		}))+`}`)
	}))
	defer server.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = server.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	key, err := createGoogleAIUltraDpopKey()
	if err != nil {
		t.Fatal(err)
	}
	credential, err := completeGoogleAIUltraSignIn(context.Background(), GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"},
		"4/0Aabc", googleAIUltraSignInSession{Verifier: "verifier-1", Nonce: "nonce-1", DpopKey: key, RedirectURI: "http://localhost:1234/oauth2callback"})
	if err != nil {
		t.Fatal(err)
	}
	if form.Get("grant_type") != "authorization_code" || form.Get("code") != "4/0Aabc" ||
		form.Get("code_verifier") != "verifier-1" || form.Get("redirect_uri") != "http://localhost:1234/oauth2callback" ||
		form.Get("client_id") != "app-client" || form.Get("client_secret") != "app-secret" {
		t.Fatalf("form = %v", form)
	}
	if dpop == "" {
		t.Error("the exchange carried no DPoP proof")
	}
	if credential.Access != "access" || credential.Refresh != "refresh" {
		t.Fatalf("credential = %+v", credential)
	}
	if _, ok := credential.Extra[googleAIUltraDpopKeyKey]; !ok {
		t.Error("the credential does not keep the DPoP key")
	}
	if credential.Expires <= time.Now().UnixMilli() {
		t.Errorf("expires = %d, want in the future", credential.Expires)
	}
}

// pi v1.10.0 e456b5e5d: the granted scope and the ID token are checked.
func TestGoogleAIUltraCompleteSignInRejectsBadAnswers(t *testing.T) {
	validToken := func(claims map[string]any) string { return googleAIUltraTestIDToken(t, claims) }
	for _, test := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{
			name:   "missing scope",
			status: http.StatusOK,
			body: `{"access_token":"a","refresh_token":"r","scope":"openid email profile","id_token":"` + validToken(map[string]any{
				"iss": "https://accounts.google.com", "aud": "app-client", "nonce": "nonce-1", "exp": time.Now().Add(time.Hour).Unix(),
			}) + `"}`,
			want: "Google did not grant access to the Google AI Ultra plan",
		},
		{
			name:   "token exchange failed",
			status: http.StatusBadRequest,
			body:   `{"error":"invalid_grant"}`,
			want:   "Google sign-in failed: 400 invalid_grant",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			previous := googleAIUltraTokenURLValue
			googleAIUltraTokenURLValue = server.URL
			defer func() { googleAIUltraTokenURLValue = previous }()

			key, err := createGoogleAIUltraDpopKey()
			if err != nil {
				t.Fatal(err)
			}
			_, err = completeGoogleAIUltraSignIn(context.Background(), GoogleAIUltraClient{ClientID: "app-client"},
				"code", googleAIUltraSignInSession{Verifier: "v", Nonce: "nonce-1", DpopKey: key})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("err = %v, want %q", err, test.want)
			}
		})
	}
}

func TestGoogleAIUltraCheckIDToken(t *testing.T) {
	now := time.Now().Unix()
	valid := map[string]any{"iss": "https://accounts.google.com", "aud": "app-client", "nonce": "nonce-1", "exp": now + 3600}
	for _, test := range []struct {
		name   string
		mutate func(map[string]any)
	}{
		{"wrong issuer", func(c map[string]any) { c["iss"] = "https://evil.example" }},
		{"wrong audience", func(c map[string]any) { c["aud"] = "other-client" }},
		{"wrong nonce", func(c map[string]any) { c["nonce"] = "other" }},
		{"expired", func(c map[string]any) { c["exp"] = now - 3600 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			claims := map[string]any{}
			maps.Copy(claims, valid)
			test.mutate(claims)
			if err := googleAIUltraCheckIDToken(googleAIUltraTestIDToken(t, claims), "nonce-1", "app-client"); err == nil {
				t.Fatal("the ID token was accepted")
			}
		})
	}
	if err := googleAIUltraCheckIDToken(googleAIUltraTestIDToken(t, valid), "nonce-1", "app-client"); err != nil {
		t.Fatalf("valid ID token rejected: %v", err)
	}
	if err := googleAIUltraCheckIDToken("", "nonce-1", "app-client"); err == nil || !strings.Contains(err.Error(), "no ID token") {
		t.Fatalf("missing ID token: %v", err)
	}
}

// pi v1.12.0 (145f6b3a1): the pasted URL uses the shared
// authorizationCodeFromRedirect helper, so errors name the Google AI Ultra plan
// and state mismatches say "State mismatch".
func TestGoogleAIUltraRedirectCode(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		want string
	}{
		{"relative URL", "?state=s1&code=4%2F0Aabc", "Expected the full address from the browser's address bar"},
		{"state mismatch", "http://localhost:1/oauth2callback?code=4%2F0Aabc", "State mismatch"},
		{"other state", "http://localhost:1/oauth2callback?code=4%2F0Aabc&state=someone-else", "State mismatch"},
		{"denied", "http://localhost:1/oauth2callback?state=s1&error=access_denied", "Google AI Ultra plan authorization failed: access_denied"},
		{"other error", "http://localhost:1/oauth2callback?state=s1&error=server_error", "Google AI Ultra plan authorization failed: server_error"},
		{"missing code", "http://localhost:1/oauth2callback?state=s1", "Missing authorization code"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := googleAIUltraRedirectCode(test.raw, "s1")
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("err = %v, want %q", err, test.want)
			}
		})
	}
	code, err := googleAIUltraRedirectCode("http://localhost:1/oauth2callback?state=s1&code=4%2F0Aabc", "s1")
	if err != nil || code != "4/0Aabc" {
		t.Fatalf("code = %q, %v", code, err)
	}
}

func strconvQuote(value string) string {
	encoded, _ := MarshalJSON(value)
	return string(encoded)
}

// pi v1.10.0 e456b5e5d (auth/oauth/google-ai-ultra.ts login): the sign-in
// sends the auth URL, then the Unpaid Services notice; a pasted final URL
// without the flow's state is rejected before any token request.
func TestLoginGoogleAIUltraRejectsForeignState(t *testing.T) {
	state, server := newGoogleAIUltraTokenServer(t)
	defer server.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = server.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	oauth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"})
	run := func(paste func(redirectURI string) string) error {
		interaction := &AuthInteraction{Ctx: context.Background()}
		authURL := ""
		interaction.Notify = func(event AuthEvent) {
			if event.Type == AuthEventAuthURL {
				authURL = event.URL
			}
		}
		interaction.Prompt = func(prompt AuthPrompt) (string, error) {
			parsed, err := url.Parse(authURL)
			if err != nil {
				return "", err
			}
			return paste(parsed.Query().Get("redirect_uri")), nil
		}
		_, err := oauth.Login(interaction)
		return err
	}

	for _, paste := range []func(string) string{
		func(redirectURI string) string { return redirectURI + "?code=4%2F0Aabc" },
		func(redirectURI string) string { return redirectURI + "?code=4%2F0Aabc&state=someone-else" },
	} {
		if err := run(paste); err == nil || !strings.Contains(err.Error(), "State mismatch") {
			t.Fatalf("err = %v, want a state mismatch", err)
		}
	}
	if state.calls != 0 {
		t.Errorf("token endpoint called %d times, want 0", state.calls)
	}
}

// pi v1.10.0 e456b5e5d: a matching pasted URL decodes the code and uses the
// app's client.
func TestLoginGoogleAIUltraPastedURLExchange(t *testing.T) {
	_, server := newGoogleAIUltraTokenServer(t)
	defer server.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = server.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	var form url.Values
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		form, _ = url.ParseQuery(string(body))
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
	})

	oauth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"})
	authURL := ""
	interaction := &AuthInteraction{
		Ctx: context.Background(),
		Notify: func(event AuthEvent) {
			if event.Type == AuthEventAuthURL {
				authURL = event.URL
			}
		},
		Prompt: func(prompt AuthPrompt) (string, error) {
			parsed, err := url.Parse(authURL)
			if err != nil {
				return "", err
			}
			query := parsed.Query()
			return query.Get("redirect_uri") + "?state=" + query.Get("state") + "&code=4%2F0Aabc", nil
		},
	}
	_, err := oauth.Login(interaction)
	if err == nil || !strings.Contains(err.Error(), "Google sign-in failed: 400 invalid_grant") {
		t.Fatalf("err = %v", err)
	}
	if form.Get("code") != "4/0Aabc" || form.Get("client_id") != "app-client" || form.Get("client_secret") != "app-secret" {
		t.Fatalf("form = %v", form)
	}
}

// pi v1.10.0 e456b5e5d: the Unpaid Services terms notice follows the sign-in
// link, because clients may clear earlier output when they show the link.
func TestLoginGoogleAIUltraShowsUnpaidTermsNotice(t *testing.T) {
	_, server := newGoogleAIUltraTokenServer(t)
	defer server.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = server.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	var events []AuthEvent
	interaction := &AuthInteraction{
		Ctx: context.Background(),
		Notify: func(event AuthEvent) {
			events = append(events, event)
		},
		Prompt: func(prompt AuthPrompt) (string, error) {
			return "http://127.0.0.1/oauth2callback?state=other", nil
		},
	}
	oauth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"})
	if _, err := oauth.Login(interaction); err == nil || !strings.Contains(err.Error(), "State mismatch") {
		t.Fatalf("err = %v", err)
	}
	if len(events) < 2 || events[0].Type != AuthEventAuthURL || events[1].Type != AuthEventInfo {
		t.Fatalf("events = %+v", events)
	}
	if len(events[1].Links) != 1 || events[1].Links[0].URL != "https://ai.google.dev/gemini-api/terms#unpaid-services" ||
		events[1].Links[0].Label != "Unpaid Services terms" {
		t.Fatalf("info links = %+v", events[1].Links)
	}
	if !strings.Contains(events[1].Message, "Unpaid Services terms") {
		t.Errorf("notice = %q", events[1].Message)
	}
}

// pi v1.10.0 e456b5e5d: the loopback callback completes the exchange inside
// the handler, so the browser page reports a failed exchange.
func TestLoginGoogleAIUltraLoopbackCallback(t *testing.T) {
	var nonce string
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"cb-access","refresh_token":"cb-refresh","expires_in":3599,`+
			`"scope":"openid email profile https://www.googleapis.com/auth/generative-language.peruserquota",`+
			`"id_token":`+strconvQuote(googleAIUltraTestIDToken(t, map[string]any{
			"iss": "https://accounts.google.com", "aud": "app-client", "nonce": nonce, "exp": time.Now().Add(time.Hour).Unix(),
		}))+`}`)
	}))
	defer tokenServer.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = tokenServer.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	oauth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"})
	callbackDone := make(chan error, 1)
	interaction := &AuthInteraction{
		Ctx: context.Background(),
		Notify: func(event AuthEvent) {
			if event.Type != AuthEventAuthURL {
				return
			}
			parsed, err := url.Parse(event.URL)
			if err != nil {
				callbackDone <- err
				return
			}
			query := parsed.Query()
			redirectURI := query.Get("redirect_uri")
			nonce = query.Get("nonce")
			go func() {
				response, err := http.Get(redirectURI + "?state=" + query.Get("state") + "&code=4%2F0Aabc")
				if err != nil {
					callbackDone <- err
					return
				}
				defer func() { _ = response.Body.Close() }()
				body, _ := io.ReadAll(response.Body)
				if response.StatusCode != http.StatusOK {
					callbackDone <- fmt.Errorf("callback status %d: %s", response.StatusCode, body)
					return
				}
				// pi v1.11.0 968e93846 auth/oauth/callback-server.ts sends
				// oauthSuccessHtml(`Signed in to ${providerName}. You may now close this page.`).
				if !strings.Contains(string(body), "Signed in to Google AI Ultra plan. You may now close this page.") {
					callbackDone <- fmt.Errorf("callback body = %s", body)
					return
				}
				callbackDone <- nil
			}()
		},
		Prompt: func(prompt AuthPrompt) (string, error) {
			<-prompt.Ctx.Done()
			return "", prompt.Ctx.Err()
		},
	}
	credential, err := oauth.Login(interaction)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if callbackErr := <-callbackDone; callbackErr != nil {
		t.Fatal(callbackErr)
	}
	if credential.Access != "cb-access" || credential.Refresh != "cb-refresh" {
		t.Fatalf("credential = %+v", credential)
	}
}

// pi v1.10.0 e456b5e5d (auth/oauth/callback-server.ts): wait() rejects on a
// callback failure, so the login fails with that error instead of waiting for
// the manual prompt.
func TestLoginGoogleAIUltraReportsACallbackFailure(t *testing.T) {
	state, server := newGoogleAIUltraTokenServer(t)
	defer server.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = server.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	type callbackPage struct {
		status int
		body   string
	}
	callbackPages := make(chan callbackPage, 1)
	oauth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"})
	interaction := &AuthInteraction{
		Ctx: ctx,
		Notify: func(event AuthEvent) {
			if event.Type != AuthEventAuthURL {
				return
			}
			parsed, err := url.Parse(event.URL)
			if err != nil {
				t.Error(err)
				return
			}
			query := parsed.Query()
			go func() {
				response, err := http.Get(query.Get("redirect_uri") + "?state=" + query.Get("state") +
					"&error=access_denied&error_description=User+denied")
				if err != nil {
					t.Error(err)
					return
				}
				defer func() { _ = response.Body.Close() }()
				body, _ := io.ReadAll(response.Body)
				callbackPages <- callbackPage{status: response.StatusCode, body: string(body)}
			}()
		},
		Prompt: func(prompt AuthPrompt) (string, error) {
			<-prompt.Ctx.Done()
			return "", prompt.Ctx.Err()
		},
	}
	_, err := oauth.Login(interaction)
	// pi v1.11.0 968e93846 auth/oauth/callback-server.ts names the provider
	// and puts error_description (or the error code) on the page and in wait().
	if err == nil || err.Error() != "Google AI Ultra plan authorization failed: User denied" {
		t.Fatalf("err = %v, want the shared callback failure", err)
	}
	page := <-callbackPages
	if page.status != http.StatusBadRequest {
		t.Fatalf("callback status = %d, want 400", page.status)
	}
	if !strings.Contains(page.body, "Google AI Ultra plan authorization failed.") ||
		!strings.Contains(page.body, "User denied") {
		t.Fatalf("callback body = %s", page.body)
	}
	if state.calls != 0 {
		t.Fatalf("token endpoint called %d times, want 0", state.calls)
	}
}

// pi v1.10.0 e456b5e5d (auth/oauth/callback-server.ts): the handler claims the
// sign-in before exchanging, so a second request for the same single-use code
// gets 409 and no second exchange runs.
func TestLoginGoogleAIUltraRefusesADuplicateCallback(t *testing.T) {
	var (
		mu    sync.Mutex
		calls int
		nonce string
	)
	started := make(chan struct{})
	release := make(chan struct{})
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			close(started)
			<-release
		}
		mu.Lock()
		sessionNonce := nonce
		mu.Unlock()
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"dup-access","refresh_token":"dup-refresh","expires_in":3599,`+
			`"scope":"openid email profile https://www.googleapis.com/auth/generative-language.peruserquota",`+
			`"id_token":`+strconvQuote(googleAIUltraTestIDToken(t, map[string]any{
			"iss": "https://accounts.google.com", "aud": "app-client", "nonce": sessionNonce,
			"exp": time.Now().Add(time.Hour).Unix(),
		}))+`}`)
	}))
	defer tokenServer.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = tokenServer.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	authURL := make(chan string, 1)
	oauth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"})
	interaction := &AuthInteraction{
		Ctx: context.Background(),
		Notify: func(event AuthEvent) {
			if event.Type == AuthEventAuthURL {
				authURL <- event.URL
			}
		},
		Prompt: func(prompt AuthPrompt) (string, error) {
			<-prompt.Ctx.Done()
			return "", prompt.Ctx.Err()
		},
	}
	result := make(chan error, 1)
	go func() {
		_, err := oauth.Login(interaction)
		result <- err
	}()
	parsed, err := url.Parse(<-authURL)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	mu.Lock()
	nonce = query.Get("nonce")
	mu.Unlock()
	target := query.Get("redirect_uri") + "?state=" + query.Get("state") + "&code=4%2F0Aabc"

	firstStatus := make(chan int, 1)
	go func() {
		response, err := http.Get(target)
		if err != nil {
			t.Error(err)
			firstStatus <- 0
			return
		}
		defer func() { _ = response.Body.Close() }()
		firstStatus <- response.StatusCode
	}()

	<-started
	second, err := http.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	_ = second.Body.Close()
	if second.StatusCode != http.StatusConflict {
		t.Errorf("second callback status = %d, want 409", second.StatusCode)
	}
	close(release)
	if status := <-firstStatus; status != http.StatusOK {
		t.Errorf("first callback status = %d, want 200", status)
	}
	if err := <-result; err != nil {
		t.Fatalf("login: %v", err)
	}
	mu.Lock()
	got := calls
	mu.Unlock()
	if got != 1 {
		t.Fatalf("token endpoint called %d times, want 1", got)
	}
}

// pi v1.10.0 e456b5e5d (auth/oauth/callback-server.ts): the exchange runs under
// the flow's signal, not the browser request, so a browser that closes the tab
// after the redirect does not cancel a sign-in that Google will accept.
func TestLoginGoogleAIUltraCompletesAfterTheBrowserDrops(t *testing.T) {
	var (
		mu    sync.Mutex
		calls int
		nonce string
	)
	started := make(chan struct{})
	release := make(chan struct{})
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		first := calls == 1
		sessionNonce := nonce
		mu.Unlock()
		if first {
			close(started)
			<-release
		}
		w.Header().Set("content-type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"drop-access","refresh_token":"drop-refresh","expires_in":3599,`+
			`"scope":"openid email profile https://www.googleapis.com/auth/generative-language.peruserquota",`+
			`"id_token":`+strconvQuote(googleAIUltraTestIDToken(t, map[string]any{
			"iss": "https://accounts.google.com", "aud": "app-client", "nonce": sessionNonce,
			"exp": time.Now().Add(time.Hour).Unix(),
		}))+`}`)
	}))
	defer tokenServer.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = tokenServer.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	dialErr := make(chan error, 1)
	oauth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"})
	interaction := &AuthInteraction{
		Ctx: ctx,
		Notify: func(event AuthEvent) {
			if event.Type != AuthEventAuthURL {
				return
			}
			parsed, err := url.Parse(event.URL)
			if err != nil {
				dialErr <- err
				return
			}
			query := parsed.Query()
			mu.Lock()
			nonce = query.Get("nonce")
			mu.Unlock()
			redirect, err := url.Parse(query.Get("redirect_uri"))
			if err != nil {
				dialErr <- err
				return
			}
			go func() {
				conn, err := net.Dial("tcp", redirect.Host)
				if err != nil {
					dialErr <- err
					return
				}
				_, err = fmt.Fprintf(conn, "GET %s?state=%s&code=4%%2F0Aabc HTTP/1.1\r\nHost: localhost\r\n\r\n",
					redirect.Path, url.QueryEscape(query.Get("state")))
				// Drop the connection before the exchange answers.
				_ = conn.Close()
				dialErr <- err
			}()
		},
		Prompt: func(prompt AuthPrompt) (string, error) {
			<-prompt.Ctx.Done()
			return "", prompt.Ctx.Err()
		},
	}
	type outcome struct {
		credential *OAuthCredential
		err        error
	}
	done := make(chan outcome, 1)
	go func() {
		credential, err := oauth.Login(interaction)
		done <- outcome{credential, err}
	}()
	select {
	case <-started:
		close(release)
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("the exchange was cancelled with the browser connection")
	}
	result := <-done
	if err := <-dialErr; err != nil {
		t.Fatalf("callback dial: %v", err)
	}
	if result.err != nil {
		t.Fatalf("login: %v", result.err)
	}
	if result.credential.Access != "drop-access" {
		t.Fatalf("credential = %+v", result.credential)
	}
}

// Reference: pi v1.10.0 (23b38e60d) auth/oauth/callback-server.ts close()
// rejects a pending wait; the Google sign-in's outcome must be released too.
func TestGoogleAIUltraCallbackServerCloseUnblocksWait(t *testing.T) {
	session := &googleAIUltraSignInSession{}
	server, err := startGoogleAIUltraCallbackServer(context.Background(), GoogleAIUltraClient{}, "state", session)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	waited := make(chan bool, 1)
	go func() {
		_, ok := server.outcome.wait()
		waited <- ok
	}()
	server.Close()
	select {
	case ok := <-waited:
		if ok {
			t.Fatal("Close returned a credential for a wait that never received one")
		}
	case <-time.After(time.Second):
		t.Fatal("Close left the callback wait blocked")
	}
}

// Reference: pi v1.10.0 (23b38e60d) auth/oauth/callback-server.ts claims the
// callback only after the code check: a request with no code gets 400 and
// leaves the sign-in unsettled, so the real redirect can still complete. The
// port claimed first, so a codeless hit made every later callback a 409.
func TestGoogleAIUltraCodelessCallbackDoesNotClaimTheSignIn(t *testing.T) {
	_, tokenServer := newGoogleAIUltraTokenServer(t,
		googleAIUltraTestResponse{status: 500, body: `{"error":"server_error","error_description":"down"}`})
	defer tokenServer.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = tokenServer.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	key, err := createGoogleAIUltraDpopKey()
	if err != nil {
		t.Fatal(err)
	}
	session := &googleAIUltraSignInSession{DpopKey: key}
	server, err := startGoogleAIUltraCallbackServer(context.Background(),
		GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"}, "state", session)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	for _, query := range []string{"?state=state", "?state=state&code=abc"} {
		response, err := http.Get(server.RedirectURI + query)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if query == "?state=state" {
			if response.StatusCode != http.StatusBadRequest {
				t.Fatalf("codeless callback status = %d, want 400", response.StatusCode)
			}
			if server.outcome.isSettled() {
				t.Fatal("a codeless callback settled the sign-in")
			}
			continue
		}
		// pi v1.11.0 968e93846 auth/oauth/callback-server.ts renders an
		// exchange failure as 502 and "${providerName} sign-in failed.".
		if response.StatusCode != http.StatusBadGateway {
			t.Fatalf("exchange-failure callback status = %d, want 502", response.StatusCode)
		}
		if !strings.Contains(string(body), "Google AI Ultra plan sign-in failed.") {
			t.Fatalf("exchange-failure callback body = %s", body)
		}
	}
}

// Reference: pi v1.10.0 (23b38e60d) auth/oauth/google-ai-ultra.ts:56,312:
// expires_in is a JSON number and accessExpiry keeps a fractional lifetime.
// The port decoded it into int64, so 3599.5 rejected the whole token response.
func TestGoogleAIUltraRefreshAcceptsAFractionalExpiresIn(t *testing.T) {
	_, server := newGoogleAIUltraTokenServer(t,
		googleAIUltraTestResponse{status: 200, body: `{"access_token":"new","expires_in":3599.5}`})
	defer server.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = server.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	oauth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"})
	before := time.Now().UnixMilli()
	next, err := oauth.Refresh(context.Background(), newGoogleAIUltraCredential(t))
	if err != nil {
		t.Fatalf("fractional expires_in rejected: %v", err)
	}
	want := before + 3_599_500
	if delta := next.Expires - want; delta < -5_000 || delta > 5_000 {
		t.Fatalf("expires = %d, want about %d (delta %d)", next.Expires, want, delta)
	}
}

// Reference: pi v1.10.0 (23b38e60d) auth/oauth/google-ai-ultra.ts:307-324:
// accessExpiry returns Date.now() + expires_in * 1000 as a JavaScript number.
// Pier stores expires as int64 (D304), so a very large finite lifetime must
// saturate to MaxInt64 instead of overflowing the conversion to MinInt64 and
// looking already expired.
func TestGoogleAIUltraRefreshSaturatesHugeExpiresIn(t *testing.T) {
	_, server := newGoogleAIUltraTokenServer(t,
		googleAIUltraTestResponse{status: 200, body: `{"access_token":"new","expires_in":1e300}`})
	defer server.Close()
	previous := googleAIUltraTokenURLValue
	googleAIUltraTokenURLValue = server.URL
	defer func() { googleAIUltraTokenURLValue = previous }()

	oauth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "app-client", ClientSecret: "app-secret"})
	next, err := oauth.Refresh(context.Background(), newGoogleAIUltraCredential(t))
	if err != nil {
		t.Fatalf("huge expires_in rejected: %v", err)
	}
	if next.Expires != math.MaxInt64 {
		t.Fatalf("expires = %d, want %d", next.Expires, int64(math.MaxInt64))
	}
}

func TestGoogleAIUltraToAuthRejectsNilCredential(t *testing.T) {
	auth := CreateGoogleAIUltraOAuth(GoogleAIUltraClient{ClientID: "cid", ClientSecret: "sec"})
	if _, err := auth.ToAuth(nil); !errors.Is(err, errCredentialRequired) {
		t.Fatalf("ToAuth(nil) err = %v, want errCredentialRequired", err)
	}
}

// Cancelling the login context must release LoginGoogleAIUltra even when
// the manual prompt never settles (H21, the ChatGPT/Codex H17/H19 shape).
func TestLoginGoogleAIUltraCancelReleasesWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{})
	release := make(chan struct{})
	defer func() { close(release) }()
	var enteredOnce sync.Once
	interaction := &AuthInteraction{
		Ctx: ctx,
		Prompt: func(AuthPrompt) (string, error) {
			enteredOnce.Do(func() { close(entered) })
			<-release
			return "", errors.New("prompt released")
		},
	}
	done := make(chan error, 1)
	go func() {
		_, err := LoginGoogleAIUltra(GoogleAIUltraClient{ClientID: "cid", ClientSecret: "sec"}, interaction)
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the manual prompt was never entered")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, errLoginCancelled) {
			t.Fatalf("login err = %v, want Login cancelled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("login did not return after cancel")
	}
}
