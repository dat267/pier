package ai

// Port of auth/oauth/google-ai-ultra.ts (pi v1.10.0 e456b5e5d): Google OAuth
// for the AI Ultra plan, with DPoP (RFC 9449). Google binds the refresh token
// to a P-256 key created on this machine, and every token request carries a
// proof signed with it; model calls use the access token as a plain Bearer
// token. This file has the DPoP proof and the refresh; the interactive sign-in
// needs the callback server and follows separately.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	googleAIUltraTokenURLValueFallback = "https://oauth2.googleapis.com/token"
	googleAIUltraSignInAgain           = "Your Google AI Ultra plan sign-in is no longer valid. Run /login to sign in again."
	googleAIUltraTokenTimeout          = 30 * time.Second
)

// googleAIUltraTokenURLValue is the token endpoint; tests point it at a local
// server.
var googleAIUltraTokenURLValue = googleAIUltraTokenURLValueFallback

// Credential Extra keys. The DPoP key and latest nonce live next to access,
// refresh and expires, as upstream stores them on the OAuth credential.
const (
	googleAIUltraDpopKeyKey   = "dpopKey"
	googleAIUltraDpopNonceKey = "dpopNonce"
)

// googleAIUltraDpopKey is the P-256 private key in JWK form; the proof header
// carries only the public fields.
type googleAIUltraDpopKey struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
	D   string `json:"d"`
}

type googleAIUltraPublicJwk struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

type googleAIUltraDpopHeader struct {
	Typ string                 `json:"typ"`
	Alg string                 `json:"alg"`
	Jwk googleAIUltraPublicJwk `json:"jwk"`
}

// googleAIUltraProofClaims is both the DPoP payload and the test's view of it.
type googleAIUltraProofClaims struct {
	Jti   string `json:"jti"`
	Nonce string `json:"nonce,omitempty"`
	Htm   string `json:"htm"`
	Htu   string `json:"htu"`
	Iat   int64  `json:"iat"`
}

// googleAIUltraTokenResponse is the token endpoint's answer.
type googleAIUltraTokenResponse struct {
	AccessToken      string   `json:"access_token"`
	RefreshToken     string   `json:"refresh_token"`
	ExpiresIn        *float64 `json:"expires_in"`
	Scope            string   `json:"scope"`
	IDToken          string   `json:"id_token"`
	Error            string   `json:"error"`
	ErrorDescription string   `json:"error_description"`
}

// CreateGoogleAIUltraOAuth builds the plan's OAuth auth for the app's own
// Google client (upstream createGoogleAiUltraOAuth).
func CreateGoogleAIUltraOAuth(client GoogleAIUltraClient) *OAuthAuth {
	return &OAuthAuth{
		Name:           "Google AI Ultra plan",
		IsSubscription: true,
		LoginLabel:     "Sign in with Google (AI Ultra)",
		SignedInLabel:  "Google AI Ultra plan connected",
		Login: func(interaction *AuthInteraction) (*OAuthCredential, error) {
			return LoginGoogleAIUltra(client, interaction)
		},
		Refresh: func(ctx context.Context, credential *OAuthCredential) (*OAuthCredential, error) {
			return refreshGoogleAIUltra(ctx, client, credential)
		},
		ToAuth: func(credential *OAuthCredential) (*ModelAuth, error) {
			if credential == nil {
				return nil, errCredentialRequired
			}
			bearer := "Bearer " + credential.Access
			return &ModelAuth{Headers: ProviderHeaders{"Authorization": &bearer}}, nil
		},
	}
}

// createGoogleAIUltraDpopKey makes the credential's P-256 key.
func createGoogleAIUltraDpopKey() (googleAIUltraDpopKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return googleAIUltraDpopKey{}, err
	}
	return googleAIUltraDpopKey{
		Kty: "EC", Crv: "P-256",
		X: base64.RawURLEncoding.EncodeToString(key.X.FillBytes(make([]byte, 32))),
		Y: base64.RawURLEncoding.EncodeToString(key.Y.FillBytes(make([]byte, 32))),
		D: base64.RawURLEncoding.EncodeToString(key.D.FillBytes(make([]byte, 32))),
	}, nil
}

// googleAIUltraPublicKey decodes the private key's public half.
func googleAIUltraPublicKey(key googleAIUltraDpopKey) (*ecdsa.PublicKey, error) {
	x, err := base64.RawURLEncoding.DecodeString(key.X)
	if err != nil {
		return nil, err
	}
	y, err := base64.RawURLEncoding.DecodeString(key.Y)
	if err != nil {
		return nil, err
	}
	return &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}, nil
}

func googleAIUltraPrivateKey(key googleAIUltraDpopKey) (*ecdsa.PrivateKey, error) {
	public, err := googleAIUltraPublicKey(key)
	if err != nil {
		return nil, err
	}
	d, err := base64.RawURLEncoding.DecodeString(key.D)
	if err != nil {
		return nil, err
	}
	return &ecdsa.PrivateKey{PublicKey: *public, D: new(big.Int).SetBytes(d)}, nil
}

// createGoogleAIUltraDpopProof signs a DPoP proof for the token endpoint.
// WebCrypto ECDSA signatures are raw R||S (64 bytes), the format Google
// requires; Go's ASN.1 form is not.
func createGoogleAIUltraDpopProof(key googleAIUltraDpopKey, claims googleAIUltraProofClaims) (string, error) {
	if claims.Htm == "" {
		claims.Htm = http.MethodPost
	}
	if claims.Htu == "" {
		claims.Htu = googleAIUltraTokenURLValue
	}
	if claims.Iat == 0 {
		claims.Iat = time.Now().Unix()
	}
	headerJSON, err := MarshalJSON(googleAIUltraDpopHeader{
		Typ: "dpop+jwt", Alg: "ES256",
		Jwk: googleAIUltraPublicJwk{Kty: key.Kty, Crv: key.Crv, X: key.X, Y: key.Y},
	})
	if err != nil {
		return "", err
	}
	payloadJSON, err := MarshalJSON(claims)
	if err != nil {
		return "", err
	}
	input := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(payloadJSON)
	privateKey, err := googleAIUltraPrivateKey(key)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, privateKey, digest[:])
	if err != nil {
		return "", err
	}
	signature := make([]byte, 64)
	r.FillBytes(signature[:32])
	s.FillBytes(signature[32:])
	return input + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// googleAIUltraExtraString reads a string member from a credential's Extra.
func googleAIUltraExtraString(credential *OAuthCredential, key string) string {
	raw, ok := credential.Extra[key]
	if !ok {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return value
}

// googleAIUltraReadDpopKey reads the stored key; auth.json comes from disk, so
// its shape is checked here.
func googleAIUltraReadDpopKey(credential *OAuthCredential) (googleAIUltraDpopKey, error) {
	raw, ok := credential.Extra[googleAIUltraDpopKeyKey]
	if !ok {
		return googleAIUltraDpopKey{}, fmt.Errorf("%s", googleAIUltraSignInAgain)
	}
	var key googleAIUltraDpopKey
	if err := json.Unmarshal(raw, &key); err != nil {
		return googleAIUltraDpopKey{}, fmt.Errorf("%s", googleAIUltraSignInAgain)
	}
	if key.Kty == "" || key.Crv == "" || key.X == "" || key.Y == "" || key.D == "" {
		return googleAIUltraDpopKey{}, fmt.Errorf("%s", googleAIUltraSignInAgain)
	}
	return key, nil
}

// postGoogleAIUltraToken posts one token request with its DPoP proof.
func postGoogleAIUltraToken(ctx context.Context, client GoogleAIUltraClient, params url.Values, proof string) (int, googleAIUltraTokenResponse, string, int64) {
	ctx, cancel := context.WithTimeout(ctx, googleAIUltraTokenTimeout)
	defer cancel()
	params.Set("client_id", client.ClientID)
	params.Set("client_secret", client.ClientSecret)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, googleAIUltraTokenURLValue, strings.NewReader(params.Encode()))
	if err != nil {
		return 0, googleAIUltraTokenResponse{Error: err.Error()}, "", 0
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("DPoP", proof)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, googleAIUltraTokenResponse{Error: err.Error()}, "", 0
	}
	defer func() { _ = response.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	var parsed googleAIUltraTokenResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		parsed = googleAIUltraTokenResponse{Error: "HTTP " + fmt.Sprint(response.StatusCode), ErrorDescription: string(body)}
	}
	nonce := response.Header.Get("DPoP-Nonce")
	var serverTime int64
	if parsedDate, err := http.ParseTime(response.Header.Get("Date")); err == nil {
		serverTime = parsedDate.Unix()
	}
	return response.StatusCode, parsed, nonce, serverTime
}

// refreshGoogleAIUltra exchanges the refresh token, retrying once for a stale
// nonce and once for a local clock ahead of Google's.
func refreshGoogleAIUltra(ctx context.Context, client GoogleAIUltraClient, credential *OAuthCredential) (*OAuthCredential, error) {
	key, err := googleAIUltraReadDpopKey(credential)
	if err != nil {
		return nil, err
	}
	proof := googleAIUltraProofClaims{Nonce: googleAIUltraExtraString(credential, googleAIUltraDpopNonceKey)}
	postRefresh := func() (int, googleAIUltraTokenResponse, string, int64) {
		// A fresh jti per request: a reused one fails.
		claims := proof
		claims.Jti = googleAIUltraRandomToken(24)
		encoded, err := createGoogleAIUltraDpopProof(key, claims)
		if err != nil {
			return 0, googleAIUltraTokenResponse{Error: err.Error()}, "", 0
		}
		return postGoogleAIUltraToken(ctx, client, url.Values{
			"grant_type": {"refresh_token"}, "refresh_token": {credential.Refresh},
		}, encoded)
	}
	status, body, nonce, serverTime := postRefresh()
	// Two rejections are fixed by retrying once each, in either order. A stale
	// nonce (and none at all after sign-in) gets use_dpop_nonce with a fresh
	// nonce. A clock more than 10 s ahead of Google's gets invalid_dpop_proof;
	// the retry takes the proof time from the response's Date header.
	for range 2 {
		if body.Error == "use_dpop_nonce" && nonce != "" && proof.Nonce != nonce {
			proof.Nonce = nonce
		} else if body.Error == "invalid_dpop_proof" && proof.Iat == 0 && serverTime != 0 {
			proof.Iat = serverTime
		} else {
			break
		}
		status, body, nonce, serverTime = postRefresh()
	}
	if status != 200 || body.AccessToken == "" {
		// Google's docs name these two as final: the grant expired (7 days) or
		// was revoked, or the client is no longer allowed for this token.
		if body.Error == "invalid_grant" || body.Error == "unauthorized_client" {
			return nil, fmt.Errorf("%s", googleAIUltraSignInAgain)
		}
		return nil, fmt.Errorf("%s", describeGoogleAIUltraTokenError("Google token refresh failed", status, body))
	}
	next := *credential
	next.Access = body.AccessToken
	next.Expires = googleAIUltraAccessExpiry(body)
	next.Extra = map[string]json.RawMessage{}
	maps.Copy(next.Extra, credential.Extra)
	// Keep Google's newest nonce, else the one this request just used.
	dpopNonce := nonce
	if dpopNonce == "" {
		dpopNonce = proof.Nonce
	}
	if dpopNonce != "" {
		encoded, err := MarshalJSON(dpopNonce)
		if err != nil {
			return nil, err
		}
		next.Extra[googleAIUltraDpopNonceKey] = encoded
	}
	return &next, nil
}

func describeGoogleAIUltraTokenError(prefix string, status int, body googleAIUltraTokenResponse) string {
	return strings.TrimSpace(fmt.Sprintf("%s: %d %s %s", prefix, status, body.Error, body.ErrorDescription))
}

// googleAIUltraAccessExpiry is when the access token really expires; pi
// refreshes 5 minutes before that. expires_in is a JSON number, so a fractional
// lifetime is kept, as accessExpiry does.
func googleAIUltraAccessExpiry(body googleAIUltraTokenResponse) int64 {
	expiresIn := 3599.0
	if body.ExpiresIn != nil {
		expiresIn = *body.ExpiresIn
	}
	return clampOAuthExpiryUnixMillis(float64(time.Now().UnixMilli()) + expiresIn*1000)
}

func googleAIUltraRandomToken(byteLength int) string {
	buffer := make([]byte, byteLength)
	if _, err := rand.Read(buffer); err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(buffer)
}

// googleAIUltraQuotaScope is the scope that grants the plan's per-user quota.
const googleAIUltraQuotaScope = "https://www.googleapis.com/auth/generative-language.peruserquota"

// googleAIUltraSignInSession is one sign-in's exchange state (upstream
// finishSignIn's session).
type googleAIUltraSignInSession struct {
	Verifier    string
	Nonce       string
	DpopKey     googleAIUltraDpopKey
	RedirectURI string
}

// completeGoogleAIUltraSignIn exchanges the authorization code for tokens,
// checks the result, and builds the credential (upstream finishSignIn).
func completeGoogleAIUltraSignIn(ctx context.Context, client GoogleAIUltraClient, code string, session googleAIUltraSignInSession) (*OAuthCredential, error) {
	// The code-exchange proof uses the code's hash as jti; a random jti fails
	// and burns the single-use code.
	digest := sha256.Sum256([]byte(code))
	jti := base64.RawURLEncoding.EncodeToString(digest[:])
	proof, err := createGoogleAIUltraDpopProof(session.DpopKey, googleAIUltraProofClaims{Jti: jti})
	if err != nil {
		return nil, err
	}
	// The exchange also returns a DPoP-Nonce, but refreshes use a separate
	// nonce, so it is not kept.
	status, body, _, _ := postGoogleAIUltraToken(ctx, client, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {session.Verifier},
		"redirect_uri":  {session.RedirectURI},
	}, proof)
	if status != 200 || body.AccessToken == "" || body.RefreshToken == "" {
		return nil, fmt.Errorf("%s", describeGoogleAIUltraTokenError("Google sign-in failed", status, body))
	}
	granted := slices.Contains(strings.Split(body.Scope, " "), googleAIUltraQuotaScope)
	if !granted {
		return nil, fmt.Errorf("Google did not grant access to the Google AI Ultra plan. Try signing in again.")
	}
	if err := googleAIUltraCheckIDToken(body.IDToken, session.Nonce, client.ClientID); err != nil {
		return nil, err
	}
	rawKey, err := MarshalJSON(session.DpopKey)
	if err != nil {
		return nil, err
	}
	return &OAuthCredential{
		Access:  body.AccessToken,
		Refresh: body.RefreshToken,
		Expires: googleAIUltraAccessExpiry(body),
		Extra:   map[string]json.RawMessage{googleAIUltraDpopKeyKey: rawKey}}, nil
}

// googleAIUltraCheckIDToken checks the ID token's issuer, audience, expiry and
// nonce, as Google's docs require. The token comes straight from Google's token
// endpoint over TLS, so the claims are read without verifying the signature
// (OpenID Connect Core 3.1.3.7).
func googleAIUltraCheckIDToken(idToken, nonce, clientID string) error {
	if idToken == "" {
		return fmt.Errorf("Google sign-in returned no ID token")
	}
	parts := strings.Split(idToken, ".")
	if len(parts) < 2 {
		return fmt.Errorf("Google sign-in returned an ID token that failed validation")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return fmt.Errorf("Google sign-in returned an ID token that failed validation")
	}
	var claims struct {
		Iss   string  `json:"iss"`
		Aud   string  `json:"aud"`
		Exp   float64 `json:"exp"`
		Nonce string  `json:"nonce"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return fmt.Errorf("Google sign-in returned an ID token that failed validation")
	}
	issuerOK := claims.Iss == "https://accounts.google.com" || claims.Iss == "accounts.google.com"
	notExpired := int64(claims.Exp*1000) > time.Now().UnixMilli()-60_000
	if !issuerOK || claims.Aud != clientID || claims.Nonce != nonce || !notExpired {
		return fmt.Errorf("Google sign-in returned an ID token that failed validation")
	}
	return nil
}

// googleAIUltraRedirectCode reads the authorization code from a pasted final
// URL; a matching state proves the URL belongs to this sign-in.
func googleAIUltraRedirectCode(rawURL, state string) (string, error) {
	parsed, ok := parseAbsoluteRedirectURL(JSTrim(rawURL))
	if !ok {
		return "", fmt.Errorf("Invalid URL")
	}
	query := parsed.RawQuery
	if urlSearchParamsGet(query, "state") != state {
		return "", fmt.Errorf("Sign-in state mismatch")
	}
	if errParam := urlSearchParamsGet(query, "error"); errParam != "" {
		if errParam == "access_denied" {
			return "", fmt.Errorf("Sign-in was canceled")
		}
		return "", fmt.Errorf("Google sign-in failed: %s", errParam)
	}
	code := urlSearchParamsGet(query, "code")
	if code == "" {
		return "", fmt.Errorf("Missing authorization code")
	}
	return code, nil
}
