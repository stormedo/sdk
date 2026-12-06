package stormedo

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
)

const (
	// SignatureHeader carries the delivery token.
	SignatureHeader = "Stormedo-Signature"
	// RequestIDHeader carries the Stormedo request ID of the delivery.
	RequestIDHeader = "Stormedo-Request-Id"
	// MaxDeliveryBodyBytes is the largest body Stormedo delivers, 256 KiB.
	MaxDeliveryBodyBytes = 256 * 1024
)

// ErrDeliveryBodyTooLarge is returned by [DeliveryVerifier.VerifyRequest]
// when the body exceeds [MaxDeliveryBodyBytes], so it cannot be a Stormedo
// delivery. Respond with 413 Content Too Large.
var ErrDeliveryBodyTooLarge = errors.New("stormedo: delivery body exceeds 256 KiB")

// VerifyRequest verifies a delivery received by a net/http handler and
// returns the exact body bytes.
//
// expectedURL and method must come from trusted configuration: the public URL
// and HTTP method Stormedo delivers to. They are never taken from r.Host,
// r.URL or forwarding headers, which a client controls.
//
// It reads exactly one Stormedo-Signature and one Stormedo-Request-Id header
// (missing_header when absent or empty, duplicated_header when repeated or
// joined with a comma), reads at most [MaxDeliveryBodyBytes] of the body, and
// replaces r.Body so the handler can read the same bytes again. The body is
// returned whenever it was read, even when verification fails. Errors are a
// [*DeliveryVerificationError], [ErrDeliveryBodyTooLarge], or the error from
// reading the body.
func (v *DeliveryVerifier) VerifyRequest(r *http.Request, expectedURL, method string) (*VerifiedDelivery, []byte, error) {
	signature, err := singleHeader(r.Header, SignatureHeader)
	if err != nil {
		return nil, nil, err
	}
	requestID, err := singleHeader(r.Header, RequestIDHeader)
	if err != nil {
		return nil, nil, err
	}
	var body []byte
	if r.Body != nil {
		body, err = io.ReadAll(io.LimitReader(r.Body, MaxDeliveryBodyBytes+1))
		_ = r.Body.Close()
		if err != nil {
			return nil, nil, err
		}
		if len(body) > MaxDeliveryBodyBytes {
			return nil, nil, ErrDeliveryBodyTooLarge
		}
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	delivery, err := v.VerifyDelivery(r.Context(), VerifyDeliveryInput{
		Signature:   signature,
		RequestID:   requestID,
		ExpectedURL: expectedURL,
		Method:      method,
		RawBody:     body,
	})
	return delivery, body, err
}

func singleHeader(header http.Header, name string) (string, error) {
	values := header.Values(name)
	if len(values) > 1 || (len(values) == 1 && strings.Contains(values[0], ",")) {
		return "", verificationError(CodeDuplicatedHeader)
	}
	if len(values) == 0 || values[0] == "" {
		return "", verificationError(CodeMissingHeader)
	}
	return values[0], nil
}
