package ai

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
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
	return &OAuthCredential{OAuthCredentials: OAuthCredentials{
		Access: "old", Refresh: "refresh-token", Expires: 0,
		Extra: map[string]json.RawMessage{"dpopKey": raw},
	}}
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
	if want := []string{"", "n1", "n1"}; strings.Join(nonces, ",") != strings.Join(want, ",") {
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
			if err == nil || !strings.Contains(err.Error(), "Run /login to sign in again.") {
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
