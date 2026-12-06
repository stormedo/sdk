package stormedo

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

const (
	testIssuer      = "https://api.stormedo.example"
	testProject     = "prj_test_project"
	testRequestID   = "req_test_request"
	testDestination = "https://receiver.example.com/customers/123?event=created"
	testMethod      = "PATCH"
)

var jwksURLCounter atomic.Int64

type signingKey struct {
	kid     string
	private ed25519.PrivateKey
	jwk     map[string]string
}

func newSigningKey(t *testing.T, kid string) signingKey {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return signingKey{kid: kid, private: private, jwk: map[string]string{
		"kty": "OKP", "crv": "Ed25519", "alg": "EdDSA", "use": "sig", "kid": kid,
		"x": base64.RawURLEncoding.EncodeToString(public),
	}}
}

func b64(data []byte) string { return base64.RawURLEncoding.EncodeToString(data) }

func digest(body []byte) string {
	sum := sha256.Sum256(body)
	return b64(sum[:])
}

func signRaw(key signingKey, header, claims string) string {
	signingInput := b64([]byte(header)) + "." + b64([]byte(claims))
	return signingInput + "." + b64(ed25519.Sign(key.private, []byte(signingInput)))
}

// token signs a delivery token for body at the current time, with claim and
// header overrides. A nil override value removes the field.
func token(key signingKey, body []byte, claims, header map[string]any) string {
	now := time.Now().Unix()
	c := map[string]any{
		"ver": 1, "iss": testIssuer, "sub": testProject, "aud": testDestination, "jti": testRequestID,
		"iat": now, "nbf": now - 60, "exp": now + 600, "method": testMethod, "body_sha256": digest(body),
	}
	h := map[string]any{"alg": "EdDSA", "typ": "stormedo-delivery+jwt", "kid": key.kid}
	for name, value := range claims {
		c[name] = value
	}
	for name, value := range header {
		h[name] = value
	}
	headerJSON, _ := json.Marshal(h)
	claimsJSON, _ := json.Marshal(c)
	return signRaw(key, string(headerJSON), string(claimsJSON))
}

// keyServer serves a JWKS document through an in-memory transport, so the
// tests also run inside a synctest bubble.
type keyServer struct {
	mu          sync.Mutex
	requests    []*http.Request
	respond     func(n int, w http.ResponseWriter, r *http.Request)
	url         string
	transportFn func(*http.Request) (*http.Response, error)
}

func (s *keyServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

func (s *keyServer) RoundTrip(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	n := len(s.requests)
	s.requests = append(s.requests, r)
	s.mu.Unlock()
	if s.transportFn != nil {
		return s.transportFn(r)
	}
	recorder := httptest.NewRecorder()
	s.respond(n, recorder, r)
	return recorder.Result(), nil
}

func serveKeys(keys func(n int) []map[string]string) func(int, http.ResponseWriter, *http.Request) {
	return func(n int, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60, must-revalidate")
		w.Header().Set("ETag", `"test-etag"`)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys(n)})
	}
}

func newKeyServer(t *testing.T, respond func(int, http.ResponseWriter, *http.Request)) *keyServer {
	t.Helper()
	server := &keyServer{
		respond: respond,
		url:     fmt.Sprintf("https://keys.stormedo.example/jwks-%d.json", jwksURLCounter.Add(1)),
	}
	previous := jwksHTTPClient.Transport
	jwksHTTPClient.Transport = server
	t.Cleanup(func() { jwksHTTPClient.Transport = previous })
	return server
}

func newVerifier(t *testing.T, server *keyServer, opts ...VerifierOption) *DeliveryVerifier {
	t.Helper()
	opts = append([]VerifierOption{WithIssuer(testIssuer), WithJWKSURL(server.url)}, opts...)
	verifier, err := NewDeliveryVerifier(testProject, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return verifier
}

func input(signature string) AuthenticateDeliveryInput {
	return AuthenticateDeliveryInput{Signature: signature, RequestID: testRequestID, ExpectedURL: testDestination, Method: testMethod}
}

func verifyInput(signature string, body []byte) VerifyDeliveryInput {
	return VerifyDeliveryInput{Signature: signature, RequestID: testRequestID, ExpectedURL: testDestination, Method: testMethod, RawBody: body}
}

func wantCode(t *testing.T, err error, code VerificationErrorCode) {
	t.Helper()
	var verr *DeliveryVerificationError
	if !errors.As(err, &verr) || verr.Code != code {
		t.Fatalf("got %v, want %s", err, code)
	}
}

func TestVerifiesBackendGeneratedFixtures(t *testing.T) {
	data, err := os.ReadFile("../fixtures/delivery-signature-fixtures.json")
	if errors.Is(err, os.ErrNotExist) {
		t.Skip("fixtures are only available in a repository checkout")
	}
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			BodyBase64 string `json:"body_base64"`
			RequestID  string `json:"request_id"`
			Signature  string `json:"signature"`
		} `json:"cases"`
		JWKS        json.RawMessage `json:"jwks"`
		ExpectedURL string          `json:"expected_url"`
		Issuer      string          `json:"issuer"`
		Method      string          `json:"method"`
		ProjectID   string          `json:"project_id"`
		VerifiedAt  int64           `json:"verified_at"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=60")
		_, _ = w.Write(fixture.JWKS)
	}))
	defer server.Close()
	verifier, err := NewDeliveryVerifier(fixture.ProjectID, WithIssuer(fixture.Issuer), WithJWKSURL(server.URL+"/fixture-jwks.json"))
	if err != nil {
		t.Fatal(err)
	}
	verifier.now = func() time.Time { return time.Unix(fixture.VerifiedAt, 0) }
	ctx := context.Background()
	for _, item := range fixture.Cases {
		body, _ := base64.StdEncoding.DecodeString(item.BodyBase64)
		in := VerifyDeliveryInput{Signature: item.Signature, RequestID: item.RequestID, ExpectedURL: fixture.ExpectedURL, Method: fixture.Method, RawBody: body}
		delivery, err := verifier.VerifyDelivery(ctx, in)
		if err != nil || delivery.PayloadIntegrity != PayloadVerified || delivery.RequestID != item.RequestID {
			t.Fatalf("case %s: %+v %v", item.RequestID, delivery, err)
		}
		changed := in
		changed.RawBody = append(append([]byte{}, body...), 1)
		_, err = verifier.VerifyDelivery(ctx, changed)
		wantCode(t, err, CodeBodyMismatch)
		changed = in
		changed.ExpectedURL += "&changed=1"
		_, err = verifier.VerifyDelivery(ctx, changed)
		wantCode(t, err, CodeAudienceMismatch)
	}
	verifier.now = func() time.Time { return time.Unix(fixture.VerifiedAt+660, 0) }
	item := fixture.Cases[0]
	body, _ := base64.StdEncoding.DecodeString(item.BodyBase64)
	_, err = verifier.VerifyDelivery(ctx, VerifyDeliveryInput{Signature: item.Signature, RequestID: item.RequestID, ExpectedURL: fixture.ExpectedURL, Method: fixture.Method, RawBody: body})
	wantCode(t, err, CodeTokenExpired)
}

func TestDistinguishesAuthenticationFromPayloadVerification(t *testing.T) {
	key := newSigningKey(t, "key_active")
	server := newKeyServer(t, serveKeys(func(int) []map[string]string { return []map[string]string{key.jwk} }))
	verifier := newVerifier(t, server)
	ctx := context.Background()
	body := []byte{0, 159, 146, 150, 10}
	signature := token(key, body, nil, nil)

	authenticated, err := verifier.AuthenticateDelivery(ctx, input(signature))
	if err != nil || authenticated.PayloadIntegrity != PayloadUnchecked {
		t.Fatalf("%+v %v", authenticated, err)
	}
	verified, err := verifier.VerifyDelivery(ctx, verifyInput(signature, body))
	if err != nil || verified.PayloadIntegrity != PayloadVerified || verified.Destination != testDestination {
		t.Fatalf("%+v %v", verified, err)
	}
	if server.count() != 1 {
		t.Fatalf("fetched keys %d times", server.count())
	}
	_, err = verifier.VerifyDelivery(ctx, verifyInput(signature, append(body, 1)))
	wantCode(t, err, CodeBodyMismatch)

	lower := input(signature)
	lower.Method = "patch"
	if _, err := verifier.AuthenticateDelivery(ctx, lower); err != nil {
		t.Fatalf("method comparison is case-sensitive: %v", err)
	}
	if _, err := verifier.VerifyDelivery(ctx, verifyInput(token(key, nil, nil, nil), nil)); err != nil {
		t.Fatalf("empty body: %v", err)
	}
}

func TestDerivesProductionConfigurationFromTheProjectID(t *testing.T) {
	key := newSigningKey(t, "key_active")
	server := newKeyServer(t, serveKeys(func(int) []map[string]string { return []map[string]string{key.jwk} }))
	verifier, err := NewDeliveryVerifier("prj_production_test")
	if err != nil {
		t.Fatal(err)
	}
	body := []byte("payload")
	signature := token(key, body, map[string]any{"iss": "https://api.stormedo.com", "sub": "prj_production_test"}, nil)
	if _, err := verifier.VerifyDelivery(context.Background(), verifyInput(signature, body)); err != nil {
		t.Fatal(err)
	}
	if got := server.requests[0].URL.String(); got != "https://api.stormedo.com/projects/prj_production_test/delivery-signing-keys/jwks.json" {
		t.Fatalf("fetched %s", got)
	}
}

func TestSharesCachedKeysAcrossVerifiers(t *testing.T) {
	key := newSigningKey(t, "key_active")
	release := make(chan struct{})
	server := newKeyServer(t, nil)
	server.respond = func(n int, w http.ResponseWriter, r *http.Request) {
		<-release
		serveKeys(func(int) []map[string]string { return []map[string]string{key.jwk} })(n, w, r)
	}
	body := []byte("payload")
	signature := token(key, body, nil, nil)
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		verifier := newVerifier(t, server)
		wg.Go(func() {
			_, err := verifier.VerifyDelivery(context.Background(), verifyInput(signature, body))
			errs <- err
		})
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if server.count() != 1 {
		t.Fatalf("fetched keys %d times", server.count())
	}
}

func TestRejectsUnsafeVerifierConfiguration(t *testing.T) {
	for _, jwksURL := range []string{
		"http://keys.example/jwks.json",
		"http://127.0.0.256/jwks.json",
		"https://user:secret@keys.example/jwks.json",
		"https://keys.example/jwks.json?tenant=test",
		"https://keys.example/jwks.json#keys",
		"/jwks.json",
	} {
		if _, err := NewDeliveryVerifier(testProject, WithJWKSURL(jwksURL)); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: got %v", jwksURL, err)
		}
	}
	for _, jwksURL := range []string{"http://127.0.0.1:8080/jwks.json", "http://localhost/jwks.json", "http://[::1]:9000/jwks.json"} {
		if _, err := NewDeliveryVerifier(testProject, WithJWKSURL(jwksURL)); err != nil {
			t.Errorf("%s: %v", jwksURL, err)
		}
	}
	if _, err := NewDeliveryVerifier(""); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("empty project: %v", err)
	}
	if _, err := NewDeliveryVerifier(testProject, WithIssuer("")); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("empty issuer: %v", err)
	}
}

func TestRefreshesOnceForARotatedKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		previous := newSigningKey(t, "key_previous")
		active := newSigningKey(t, "key_active")
		server := newKeyServer(t, serveKeys(func(n int) []map[string]string {
			if n == 0 {
				return []map[string]string{previous.jwk}
			}
			return []map[string]string{active.jwk}
		}))
		verifier := newVerifier(t, server)
		ctx := context.Background()
		body := []byte(`{"event":"created"}`)
		if _, err := verifier.VerifyDelivery(ctx, verifyInput(token(previous, body, nil, nil), body)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30*time.Second + time.Millisecond)
		if _, err := verifier.VerifyDelivery(ctx, verifyInput(token(active, body, nil, nil), body)); err != nil {
			t.Fatal(err)
		}
		if server.count() != 2 || server.requests[1].Header.Get("If-None-Match") != `"test-etag"` {
			t.Fatalf("%d requests, If-None-Match %q", server.count(), server.requests[1].Header.Get("If-None-Match"))
		}
	})
}

func TestRateLimitsRefreshesForUnknownKeys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		published := newSigningKey(t, "key_published")
		unknown := newSigningKey(t, "key_unknown")
		server := newKeyServer(t, serveKeys(func(int) []map[string]string { return []map[string]string{published.jwk} }))
		verifier := newVerifier(t, server)
		ctx := context.Background()
		body := []byte("payload")
		if _, err := verifier.VerifyDelivery(ctx, verifyInput(token(published, body, nil, nil), body)); err != nil {
			t.Fatal(err)
		}
		_, err := verifier.AuthenticateDelivery(ctx, input(token(unknown, body, nil, nil)))
		wantCode(t, err, CodeUnknownSigningKey)
		if server.count() != 1 {
			t.Fatalf("refreshed inside the cooldown: %d requests", server.count())
		}
		time.Sleep(30*time.Second + time.Millisecond)
		for range 2 {
			_, err := verifier.AuthenticateDelivery(ctx, input(token(unknown, body, nil, nil)))
			wantCode(t, err, CodeUnknownSigningKey)
		}
		if server.count() != 2 {
			t.Fatalf("%d requests, want 2", server.count())
		}
	})
}

func TestRevalidatesExpiredKeysWithTheETag(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key := newSigningKey(t, "key_active")
		server := newKeyServer(t, func(n int, w http.ResponseWriter, r *http.Request) {
			if n > 0 {
				w.Header().Set("Cache-Control", "max-age=60")
				w.WriteHeader(http.StatusNotModified)
				return
			}
			serveKeys(func(int) []map[string]string { return []map[string]string{key.jwk} })(n, w, r)
		})
		verifier := newVerifier(t, server)
		ctx := context.Background()
		verify := func() {
			t.Helper()
			body := []byte("payload")
			if _, err := verifier.VerifyDelivery(ctx, verifyInput(token(key, body, nil, nil), body)); err != nil {
				t.Fatal(err)
			}
		}
		verify()
		time.Sleep(59 * time.Second)
		verify()
		if server.count() != 1 {
			t.Fatalf("fresh cache fetched again: %d requests", server.count())
		}
		time.Sleep(2 * time.Second)
		verify()
		verify()
		if server.count() != 2 || server.requests[1].Header.Get("If-None-Match") != `"test-etag"` {
			t.Fatalf("%d requests", server.count())
		}
	})
}

func TestBoundsAStalledKeyDownloadAndRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key := newSigningKey(t, "key_active")
		server := newKeyServer(t, serveKeys(func(int) []map[string]string { return []map[string]string{key.jwk} }))
		server.transportFn = func(r *http.Request) (*http.Response, error) {
			if server.count() == 1 {
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: stalledBody{r.Context()}, Request: r}, nil
			}
			recorder := httptest.NewRecorder()
			server.respond(1, recorder, r)
			return recorder.Result(), nil
		}
		verifiers := []*DeliveryVerifier{newVerifier(t, server), newVerifier(t, server)}
		signature := token(key, []byte("payload"), nil, nil)
		started := time.Now()
		var wg sync.WaitGroup
		for _, verifier := range verifiers {
			wg.Go(func() {
				_, err := verifier.AuthenticateDelivery(context.Background(), input(signature))
				wantCode(t, err, CodeJWKSUnavailable)
			})
		}
		wg.Wait()
		if elapsed := time.Since(started); elapsed != jwksTimeout || server.count() != 1 {
			t.Fatalf("gave up after %v with %d requests", elapsed, server.count())
		}
		if _, err := verifiers[0].AuthenticateDelivery(context.Background(), input(signature)); err != nil || server.count() != 2 {
			t.Fatalf("did not recover: %v after %d requests", err, server.count())
		}
	})
}

type stalledBody struct{ ctx context.Context }

func (b stalledBody) Read([]byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func (stalledBody) Close() error { return nil }

func TestRejectsInvalidKeySets(t *testing.T) {
	key := newSigningKey(t, "key_active")
	withPrivate := map[string]string{"d": "secret"}
	for name, value := range key.jwk {
		withPrivate[name] = value
	}
	tooMany := make([]map[string]string, 9)
	for i := range tooMany {
		tooMany[i] = newSigningKey(t, fmt.Sprintf("key_%d", i)).jwk
	}
	shortKey := map[string]string{"x": b64(make([]byte, 31))}
	for name, value := range key.jwk {
		if name != "x" {
			shortKey[name] = value
		}
	}
	cases := map[string]struct {
		respond func(int, http.ResponseWriter, *http.Request)
		code    VerificationErrorCode
	}{
		"private key":   {serveKeys(func(int) []map[string]string { return []map[string]string{withPrivate} }), CodeInvalidJWKS},
		"nine keys":     {serveKeys(func(int) []map[string]string { return tooMany }), CodeInvalidJWKS},
		"short key":     {serveKeys(func(int) []map[string]string { return []map[string]string{shortKey} }), CodeInvalidJWKS},
		"duplicate kid": {serveKeys(func(int) []map[string]string { return []map[string]string{key.jwk, key.jwk} }), CodeInvalidJWKS},
		"keys not array": {func(_ int, w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"keys":{}}`)
		}, CodeInvalidJWKS},
		"oversized body": {func(_ int, w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"keys":[],"padding":"`+strings.Repeat("a", 64*1024)+`"}`)
		}, CodeInvalidJWKS},
		"server error": {func(_ int, w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}, CodeJWKSUnavailable},
		"redirect": {func(_ int, w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.example/jwks.json", http.StatusFound)
		}, CodeJWKSUnavailable},
		"304 without cached keys": {func(_ int, w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotModified)
		}, CodeInvalidJWKS},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server := newKeyServer(t, tc.respond)
			_, err := newVerifier(t, server).AuthenticateDelivery(context.Background(), input(token(key, nil, nil, nil)))
			wantCode(t, err, tc.code)
		})
	}
}

func TestRejectsMismatchedDeliveryContext(t *testing.T) {
	key := newSigningKey(t, "key_active")
	server := newKeyServer(t, serveKeys(func(int) []map[string]string { return []map[string]string{key.jwk} }))
	verifier := newVerifier(t, server)
	ctx := context.Background()
	now := time.Now().Unix()
	verifier.now = func() time.Time { return time.Unix(now, 0) }
	signature := token(key, nil, nil, nil)

	changed := func(change func(*AuthenticateDeliveryInput)) AuthenticateDeliveryInput {
		in := input(signature)
		change(&in)
		return in
	}
	cases := []struct {
		in   AuthenticateDeliveryInput
		code VerificationErrorCode
	}{
		{changed(func(in *AuthenticateDeliveryInput) { in.ExpectedURL = "https://receiver.example.com/other" }), CodeAudienceMismatch},
		{changed(func(in *AuthenticateDeliveryInput) { in.Method = "POST" }), CodeMethodMismatch},
		{changed(func(in *AuthenticateDeliveryInput) { in.RequestID = "req_other" }), CodeRequestIDMismatch},
		{changed(func(in *AuthenticateDeliveryInput) { in.Signature = "" }), CodeMissingHeader},
		{changed(func(in *AuthenticateDeliveryInput) { in.RequestID = strings.Repeat("r", 256) }), CodeMalformedHeader},
		{changed(func(in *AuthenticateDeliveryInput) { in.Signature = strings.Repeat("a", 16*1024+1) }), CodeTokenTooLarge},
		{input(token(key, nil, map[string]any{"iss": "https://other.example"}, nil)), CodeIssuerMismatch},
		{input(token(key, nil, map[string]any{"sub": "prj_other"}, nil)), CodeProjectMismatch},
		{input(token(key, nil, map[string]any{"iat": now - 700, "nbf": now - 760, "exp": now - 61}, nil)), CodeTokenExpired},
		{input(token(key, nil, map[string]any{"iat": now + 61}, nil)), CodeTokenNotYetValid},
		{input(token(key, nil, map[string]any{"nbf": now + 61}, nil)), CodeTokenNotYetValid},
		{input(token(key, nil, map[string]any{"body_sha256": "invalid"}, nil)), CodeMalformedBodyDigest},
		{input(token(key, nil, map[string]any{"ver": 2}, nil)), CodeUnsupportedProfileVersion},
		{input(token(key, nil, map[string]any{"ver": "1"}, nil)), CodeMalformedToken},
		{input(token(key, nil, map[string]any{"exp": 1.5}, nil)), CodeMalformedToken},
		{input(token(key, nil, map[string]any{"jti": nil}, nil)), CodeMalformedToken},
		{input(token(key, nil, nil, map[string]any{"typ": "JWT"})), CodeUnsupportedTokenType},
		{input(token(key, nil, nil, map[string]any{"alg": "HS256"})), CodeUnsupportedAlgorithm},
		{input(token(key, nil, nil, map[string]any{"kid": ""})), CodeMalformedToken},
	}
	for i, tc := range cases {
		_, err := verifier.AuthenticateDelivery(ctx, tc.in)
		if err == nil {
			t.Fatalf("case %d: accepted, want %s", i, tc.code)
		}
		wantCode(t, err, tc.code)
	}

	parts := strings.Split(signature, ".")
	parts[2] = map[bool]string{true: "B", false: "A"}[parts[2][0] == 'A'] + parts[2][1:]
	_, err := verifier.AuthenticateDelivery(ctx, input(strings.Join(parts, ".")))
	wantCode(t, err, CodeInvalidSignature)

	for _, other := range []VerifierOption{WithIssuer("https://other.example")} {
		_, err := newVerifier(t, server, other).AuthenticateDelivery(ctx, input(signature))
		wantCode(t, err, CodeIssuerMismatch)
	}
}

func TestNeverFetchesKeysForUnsafeTokens(t *testing.T) {
	key := newSigningKey(t, "key_active")
	server := newKeyServer(t, serveKeys(func(int) []map[string]string { return []map[string]string{key.jwk} }))
	verifier := newVerifier(t, server)
	for _, signature := range []string{
		token(key, nil, nil, map[string]any{"jku": "https://attacker.example/jwks.json"}),
		token(key, nil, nil, map[string]any{"jwk": key.jwk}),
		token(key, nil, nil, map[string]any{"b64": false}),
		signRaw(key, `{"alg":"EdDSA","alg":"EdDSA","typ":"stormedo-delivery+jwt","kid":"key_active"}`, `{}`),
		"a.b",
		"a.b.c=",
	} {
		_, err := verifier.AuthenticateDelivery(context.Background(), input(signature))
		wantCode(t, err, CodeMalformedToken)
	}
	if server.count() != 0 {
		t.Fatalf("fetched keys %d times", server.count())
	}
}

func TestRejectsDuplicatedClaimsAfterSignatureVerification(t *testing.T) {
	key := newSigningKey(t, "key_active")
	server := newKeyServer(t, serveKeys(func(int) []map[string]string { return []map[string]string{key.jwk} }))
	now := time.Now().Unix()
	claims := fmt.Sprintf(`{"ver":1,"iss":%q,"iss":%q,"sub":%q,"aud":%q,"jti":%q,"iat":%d,"nbf":%d,"exp":%d,"method":%q,"body_sha256":%q}`,
		testIssuer, testIssuer, testProject, testDestination, testRequestID, now, now-60, now+600, testMethod, digest(nil))
	signature := signRaw(key, `{"alg":"EdDSA","typ":"stormedo-delivery+jwt","kid":"key_active"}`, claims)
	_, err := newVerifier(t, server).AuthenticateDelivery(context.Background(), input(signature))
	wantCode(t, err, CodeMalformedToken)
}

func TestVerifyRequestReadsHeadersAndBodySafely(t *testing.T) {
	key := newSigningKey(t, "key_active")
	server := newKeyServer(t, serveKeys(func(int) []map[string]string { return []map[string]string{key.jwk} }))
	verifier := newVerifier(t, server)
	body := []byte(`{"event":"created"}`)
	signature := token(key, body, nil, nil)
	request := func(headers map[string][]string, body []byte) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "http://internal:8080/hook?spoofed=1", strings.NewReader(string(body)))
		r.Header.Set("X-Forwarded-Host", "attacker.example")
		for name, values := range headers {
			for _, value := range values {
				r.Header.Add(name, value)
			}
		}
		return r
	}
	valid := map[string][]string{"stormedo-signature": {signature}, "STORMEDO-REQUEST-ID": {testRequestID}}

	r := request(valid, body)
	delivery, got, err := verifier.VerifyRequest(r, testDestination, testMethod)
	if err != nil || delivery.PayloadIntegrity != PayloadVerified || string(got) != string(body) {
		t.Fatalf("%+v %q %v", delivery, got, err)
	}
	again, _ := io.ReadAll(r.Body)
	if string(again) != string(body) {
		t.Fatalf("handler cannot reread the body: %q", again)
	}

	for name, headers := range map[string]map[string][]string{
		"missing signature":  {RequestIDHeader: {testRequestID}},
		"empty request ID":   {SignatureHeader: {signature}, RequestIDHeader: {""}},
		"repeated signature": {SignatureHeader: {signature, signature}, RequestIDHeader: {testRequestID}},
		"joined request ID":  {SignatureHeader: {signature}, RequestIDHeader: {testRequestID + ", req_other"}},
	} {
		_, _, err := verifier.VerifyRequest(request(headers, body), testDestination, testMethod)
		want := CodeDuplicatedHeader
		if strings.HasPrefix(name, "missing") || strings.HasPrefix(name, "empty") {
			want = CodeMissingHeader
		}
		wantCode(t, err, want)
	}

	_, got, err = verifier.VerifyRequest(request(valid, append(body, ' ')), testDestination, testMethod)
	wantCode(t, err, CodeBodyMismatch)
	if string(got) != string(body)+" " {
		t.Fatalf("body not returned on failure: %q", got)
	}
	if _, _, err := verifier.VerifyRequest(request(valid, make([]byte, MaxDeliveryBodyBytes+1)), testDestination, testMethod); !errors.Is(err, ErrDeliveryBodyTooLarge) {
		t.Fatalf("got %v", err)
	}
}

func TestACancelledCallerDoesNotFailASharedKeyFetch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key := newSigningKey(t, "key_active")
		release := make(chan struct{})
		server := newKeyServer(t, nil)
		server.respond = func(n int, w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			serveKeys(func(int) []map[string]string { return []map[string]string{key.jwk} })(n, w, r)
		}
		verifier := newVerifier(t, server)
		signature := token(key, nil, nil, nil)

		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := verifier.AuthenticateDelivery(cancelled, input(signature))
		wantCode(t, err, CodeJWKSUnavailable)
		if !errors.Is(err, context.Canceled) || server.count() != 0 {
			t.Fatalf("a cancelled caller started a fetch: %v, %d requests", err, server.count())
		}

		starter, cancelStarter := context.WithCancel(context.Background())
		var starterErr, waiterErr error
		var wg sync.WaitGroup
		wg.Go(func() { _, starterErr = verifier.AuthenticateDelivery(starter, input(signature)) })
		synctest.Wait()
		wg.Go(func() { _, waiterErr = verifier.AuthenticateDelivery(context.Background(), input(signature)) })
		synctest.Wait()
		cancelStarter()
		synctest.Wait()
		close(release)
		wg.Wait()
		wantCode(t, starterErr, CodeJWKSUnavailable)
		if waiterErr != nil || server.count() != 1 {
			t.Fatalf("waiter got %v after %d requests", waiterErr, server.count())
		}
	})
}
