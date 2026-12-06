package stormedo

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	maxTokenBytes         = 16 * 1024
	maxRequestIDBytes     = 255
	clockToleranceSeconds = 60
	defaultIssuer         = "https://api.stormedo.com"
	deliveryTokenType     = "stormedo-delivery+jwt"
)

var bodyDigestPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// VerificationErrorCode identifies why a delivery failed verification.
type VerificationErrorCode string

const (
	CodeMissingHeader             VerificationErrorCode = "missing_header"
	CodeDuplicatedHeader          VerificationErrorCode = "duplicated_header"
	CodeMalformedHeader           VerificationErrorCode = "malformed_header"
	CodeMalformedToken            VerificationErrorCode = "malformed_token"
	CodeTokenTooLarge             VerificationErrorCode = "token_too_large"
	CodeUnsupportedAlgorithm      VerificationErrorCode = "unsupported_algorithm"
	CodeUnsupportedTokenType      VerificationErrorCode = "unsupported_token_type"
	CodeUnsupportedProfileVersion VerificationErrorCode = "unsupported_profile_version"
	CodeJWKSUnavailable           VerificationErrorCode = "jwks_unavailable"
	CodeInvalidJWKS               VerificationErrorCode = "invalid_jwks"
	CodeUnknownSigningKey         VerificationErrorCode = "unknown_signing_key"
	CodeInvalidSignature          VerificationErrorCode = "invalid_signature"
	CodeIssuerMismatch            VerificationErrorCode = "issuer_mismatch"
	CodeProjectMismatch           VerificationErrorCode = "project_mismatch"
	CodeAudienceMismatch          VerificationErrorCode = "audience_mismatch"
	CodeMethodMismatch            VerificationErrorCode = "method_mismatch"
	CodeRequestIDMismatch         VerificationErrorCode = "request_id_mismatch"
	CodeTokenNotYetValid          VerificationErrorCode = "token_not_yet_valid"
	CodeTokenExpired              VerificationErrorCode = "token_expired"
	CodeMalformedBodyDigest       VerificationErrorCode = "malformed_body_digest"
	CodeBodyMismatch              VerificationErrorCode = "body_mismatch"
)

var verificationMessages = map[VerificationErrorCode]string{
	CodeMissingHeader:             "A required Stormedo delivery header is missing.",
	CodeDuplicatedHeader:          "A Stormedo delivery header was provided more than once.",
	CodeMalformedHeader:           "A Stormedo delivery header is malformed or oversized.",
	CodeMalformedToken:            "The Stormedo delivery token is malformed.",
	CodeTokenTooLarge:             "The Stormedo delivery token exceeds the supported size.",
	CodeUnsupportedAlgorithm:      "The Stormedo delivery token uses an unsupported algorithm.",
	CodeUnsupportedTokenType:      "The Stormedo delivery token has an unsupported type.",
	CodeUnsupportedProfileVersion: "The Stormedo delivery token has an unsupported profile version.",
	CodeJWKSUnavailable:           "Stormedo delivery verification keys are unavailable.",
	CodeInvalidJWKS:               "Stormedo delivery verification keys are invalid.",
	CodeUnknownSigningKey:         "The Stormedo delivery signing key is unknown.",
	CodeInvalidSignature:          "The Stormedo delivery signature is invalid.",
	CodeIssuerMismatch:            "The Stormedo delivery issuer does not match.",
	CodeProjectMismatch:           "The Stormedo delivery project does not match.",
	CodeAudienceMismatch:          "The Stormedo delivery destination does not match.",
	CodeMethodMismatch:            "The Stormedo delivery method does not match.",
	CodeRequestIDMismatch:         "The Stormedo delivery request ID does not match.",
	CodeTokenNotYetValid:          "The Stormedo delivery token is not yet valid.",
	CodeTokenExpired:              "The Stormedo delivery token has expired.",
	CodeMalformedBodyDigest:       "The Stormedo delivery body digest is malformed.",
	CodeBodyMismatch:              "The Stormedo delivery body does not match the signed digest.",
}

// DeliveryVerificationError is returned when a delivery cannot be
// authenticated or verified. Use [errors.As] to read the Code. Reject the
// delivery when it is returned.
type DeliveryVerificationError struct {
	Code  VerificationErrorCode
	cause error
}

func (e *DeliveryVerificationError) Error() string {
	return verificationMessages[e.Code]
}

// Unwrap returns the transport or context error behind a jwks_unavailable
// error, if any.
func (e *DeliveryVerificationError) Unwrap() error {
	return e.cause
}

func verificationError(code VerificationErrorCode) error {
	return &DeliveryVerificationError{Code: code}
}

// PayloadIntegrity says whether the body digest was checked.
type PayloadIntegrity string

const (
	PayloadUnchecked PayloadIntegrity = "unchecked"
	PayloadVerified  PayloadIntegrity = "verified"
)

// AuthenticateDeliveryInput is a received delivery. ExpectedURL and Method
// must come from trusted application configuration, never from the request's
// Host, URL or forwarding headers.
type AuthenticateDeliveryInput struct {
	// Signature is the single Stormedo-Signature header value.
	Signature string
	// RequestID is the single Stormedo-Request-Id header value.
	RequestID string
	// ExpectedURL is the public URL Stormedo delivers to, exactly as
	// configured when sending, including the query.
	ExpectedURL string
	// Method is the expected HTTP method, compared case-insensitively.
	Method string
}

// VerifyDeliveryInput is a received delivery with its exact body bytes, read
// before any JSON or form parsing.
type VerifyDeliveryInput struct {
	Signature   string
	RequestID   string
	ExpectedURL string
	Method      string
	RawBody     []byte
}

// AuthenticatedDelivery is a delivery whose signature and context are
// valid. Its body was not checked.
type AuthenticatedDelivery struct {
	RequestID        string
	ProjectID        string
	Destination      string
	Method           string
	IssuedAt         time.Time
	ExpiresAt        time.Time
	PayloadIntegrity PayloadIntegrity
}

// VerifiedDelivery is a delivery whose signature, context and body are all
// valid. Persist RequestID atomically with your side effect to deduplicate
// retried deliveries.
type VerifiedDelivery struct {
	RequestID        string
	ProjectID        string
	Destination      string
	Method           string
	IssuedAt         time.Time
	ExpiresAt        time.Time
	PayloadIntegrity PayloadIntegrity
}

// DeliveryVerifier checks signed Stormedo deliveries locally. Verifiers with
// the same JWKS URL share one in-memory key cache in the process. It is safe
// for concurrent use.
type DeliveryVerifier struct {
	issuer    string
	projectID string
	jwks      *jwksCache
	now       func() time.Time
}

type verifierOptions struct {
	issuer  string
	jwksURL string
}

// VerifierOption configures a [DeliveryVerifier] in [NewDeliveryVerifier].
type VerifierOption func(*verifierOptions)

// WithIssuer sets the expected token issuer for local or self-hosted
// deployments. The default is https://api.stormedo.com.
func WithIssuer(issuer string) VerifierOption {
	return func(o *verifierOptions) {
		o.issuer = issuer
	}
}

// WithJWKSURL sets the signing key location. It must use HTTPS, except for
// loopback development, and has no credentials, query or fragment. The
// default is derived from the issuer and project ID.
func WithJWKSURL(jwksURL string) VerifierOption {
	return func(o *verifierOptions) {
		o.jwksURL = jwksURL
	}
}

// NewDeliveryVerifier returns a verifier for deliveries of one project. It
// returns an error wrapping [ErrInvalidInput] for an empty project ID or
// issuer, or an unsafe JWKS URL.
func NewDeliveryVerifier(projectID string, opts ...VerifierOption) (*DeliveryVerifier, error) {
	options := verifierOptions{issuer: defaultIssuer}
	for _, opt := range opts {
		opt(&options)
	}
	if options.issuer == "" {
		return nil, invalidInput("issuer must not be empty")
	}
	if projectID == "" {
		return nil, invalidInput("project ID must not be empty")
	}
	if options.jwksURL == "" {
		options.jwksURL = strings.TrimRight(options.issuer, "/") + "/projects/" + url.PathEscape(projectID) + "/delivery-signing-keys/jwks.json"
	}
	jwksURL, err := validateJWKSURL(options.jwksURL)
	if err != nil {
		return nil, err
	}
	return &DeliveryVerifier{
		issuer:    options.issuer,
		projectID: projectID,
		jwks:      sharedJWKSCache(jwksURL),
		now:       time.Now,
	}, nil
}

type authenticatedContext struct {
	delivery   AuthenticatedDelivery
	bodyDigest []byte
}

// AuthenticateDelivery checks the signature and the trusted request context
// without checking the body. Use [DeliveryVerifier.VerifyDelivery] when the
// raw body is available.
func (v *DeliveryVerifier) AuthenticateDelivery(ctx context.Context, input AuthenticateDeliveryInput) (*AuthenticatedDelivery, error) {
	authenticated, err := v.authenticate(ctx, input)
	if err != nil {
		return nil, err
	}
	delivery := authenticated.delivery
	delivery.PayloadIntegrity = PayloadUnchecked
	return &delivery, nil
}

// VerifyDelivery checks the signature, the trusted request context and the
// SHA-256 digest of the exact body bytes.
func (v *DeliveryVerifier) VerifyDelivery(ctx context.Context, input VerifyDeliveryInput) (*VerifiedDelivery, error) {
	authenticated, err := v.authenticate(ctx, AuthenticateDeliveryInput{
		Signature:   input.Signature,
		RequestID:   input.RequestID,
		ExpectedURL: input.ExpectedURL,
		Method:      input.Method,
	})
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(input.RawBody)
	if subtle.ConstantTimeCompare(digest[:], authenticated.bodyDigest) != 1 {
		return nil, verificationError(CodeBodyMismatch)
	}
	delivery := VerifiedDelivery(authenticated.delivery)
	delivery.PayloadIntegrity = PayloadVerified
	return &delivery, nil
}

func (v *DeliveryVerifier) authenticate(ctx context.Context, input AuthenticateDeliveryInput) (*authenticatedContext, error) {
	if input.Signature == "" || input.RequestID == "" {
		return nil, verificationError(CodeMissingHeader)
	}
	if len(input.Signature) > maxTokenBytes {
		return nil, verificationError(CodeTokenTooLarge)
	}
	if len(input.RequestID) > maxRequestIDBytes {
		return nil, verificationError(CodeMalformedHeader)
	}
	parts := strings.Split(input.Signature, ".")
	if len(parts) != 3 {
		return nil, verificationError(CodeMalformedToken)
	}
	for _, part := range parts {
		if !base64URLPattern.MatchString(part) {
			return nil, verificationError(CodeMalformedToken)
		}
	}
	protectedBytes, err := base64URL.DecodeString(parts[0])
	if err != nil {
		return nil, verificationError(CodeMalformedToken)
	}
	header, err := parseTokenJSON(protectedBytes)
	if err != nil {
		return nil, err
	}
	if alg, _ := jsonString(header["alg"]); alg != "EdDSA" {
		return nil, verificationError(CodeUnsupportedAlgorithm)
	}
	if typ, _ := jsonString(header["typ"]); typ != deliveryTokenType {
		return nil, verificationError(CodeUnsupportedTokenType)
	}
	for _, name := range []string{"jku", "jwk", "x5u", "x5c", "crit", "b64"} {
		if _, present := header[name]; present {
			return nil, verificationError(CodeMalformedToken)
		}
	}
	kid, ok := jsonString(header["kid"])
	if !ok || kid == "" {
		return nil, verificationError(CodeMalformedToken)
	}

	key, err := v.jwks.key(ctx, kid)
	if err != nil {
		return nil, err
	}
	signature, err := base64URL.DecodeString(parts[2])
	if err != nil || !ed25519.Verify(key, []byte(parts[0]+"."+parts[1]), signature) {
		return nil, verificationError(CodeInvalidSignature)
	}
	claimBytes, err := base64URL.DecodeString(parts[1])
	if err != nil {
		return nil, verificationError(CodeMalformedToken)
	}
	claims, err := parseTokenJSON(claimBytes)
	if err != nil {
		return nil, err
	}
	return v.validateClaims(claims, input)
}

func (v *DeliveryVerifier) validateClaims(claims map[string]json.RawMessage, input AuthenticateDeliveryInput) (*authenticatedContext, error) {
	version, ok := jsonSafeInteger(claims["ver"])
	if !ok {
		return nil, verificationError(CodeMalformedToken)
	}
	if version != 1 {
		return nil, verificationError(CodeUnsupportedProfileVersion)
	}
	strs := map[string]string{}
	for _, name := range []string{"iss", "sub", "aud", "jti"} {
		if strs[name], ok = jsonString(claims[name]); !ok {
			return nil, verificationError(CodeMalformedToken)
		}
	}
	ints := map[string]int64{}
	for _, name := range []string{"iat", "nbf", "exp"} {
		if ints[name], ok = jsonSafeInteger(claims[name]); !ok {
			return nil, verificationError(CodeMalformedToken)
		}
	}
	for _, name := range []string{"method", "body_sha256"} {
		if strs[name], ok = jsonString(claims[name]); !ok {
			return nil, verificationError(CodeMalformedToken)
		}
	}

	now := v.now().Unix()
	switch {
	case strs["iss"] != v.issuer:
		return nil, verificationError(CodeIssuerMismatch)
	case strs["sub"] != v.projectID:
		return nil, verificationError(CodeProjectMismatch)
	case strs["aud"] != input.ExpectedURL:
		return nil, verificationError(CodeAudienceMismatch)
	case strs["method"] != strings.ToUpper(input.Method):
		return nil, verificationError(CodeMethodMismatch)
	case strs["jti"] != input.RequestID:
		return nil, verificationError(CodeRequestIDMismatch)
	case ints["iat"] > now+clockToleranceSeconds || ints["nbf"] > now+clockToleranceSeconds:
		return nil, verificationError(CodeTokenNotYetValid)
	case ints["exp"] <= now-clockToleranceSeconds:
		return nil, verificationError(CodeTokenExpired)
	}

	encodedDigest := strs["body_sha256"]
	if !bodyDigestPattern.MatchString(encodedDigest) {
		return nil, verificationError(CodeMalformedBodyDigest)
	}
	digest, err := base64URL.DecodeString(encodedDigest)
	if err != nil || len(digest) != sha256.Size {
		return nil, verificationError(CodeMalformedBodyDigest)
	}
	return &authenticatedContext{
		delivery: AuthenticatedDelivery{
			RequestID:   strs["jti"],
			ProjectID:   strs["sub"],
			Destination: strs["aud"],
			Method:      strs["method"],
			IssuedAt:    time.Unix(ints["iat"], 0).UTC(),
			ExpiresAt:   time.Unix(ints["exp"], 0).UTC(),
		},
		bodyDigest: digest,
	}, nil
}
