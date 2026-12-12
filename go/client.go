package stormedo

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

const (
	defaultBaseURL = "https://api.stormedo.com"
	defaultTimeout = 30 * time.Second
)

// Client calls the Stormedo API with one project token. It is safe for
// concurrent use; create one and reuse it.
type Client struct {
	token   string
	baseURL string
	http    *http.Client
}

type clientOptions struct {
	baseURL    string
	httpClient *http.Client
}

// Option configures a [Client] in [New].
type Option func(*clientOptions)

// WithBaseURL sets the API base URL for local or self-hosted deployments. It
// must be an absolute HTTP or HTTPS URL without credentials, a query, or a
// fragment. The default is https://api.stormedo.com.
func WithBaseURL(baseURL string) Option {
	return func(o *clientOptions) {
		o.baseURL = baseURL
	}
}

// WithHTTPClient sets the HTTP client used for API calls. The client is
// copied, not modified, and the copy never follows redirects. Without this
// option the SDK uses a client with a 30 second timeout.
func WithHTTPClient(httpClient *http.Client) Option {
	return func(o *clientOptions) {
		o.httpClient = httpClient
	}
}

// New returns a client for the project API token. It returns an error
// wrapping [ErrInvalidInput] for an empty token, a token with surrounding
// whitespace, an invalid base URL, or a nil HTTP client.
func New(token string, opts ...Option) (*Client, error) {
	if strings.TrimSpace(token) == "" {
		return nil, invalidInput("token must be a non-empty string")
	}
	if token != strings.TrimSpace(token) {
		return nil, invalidInput("token must not contain surrounding whitespace")
	}
	if !validHeaderValue(token) {
		return nil, invalidInput("token must not contain control characters")
	}
	options := clientOptions{
		baseURL:    defaultBaseURL,
		httpClient: &http.Client{Timeout: defaultTimeout},
	}
	for _, opt := range opts {
		opt(&options)
	}
	baseURL, err := normalizeBaseURL(options.baseURL)
	if err != nil {
		return nil, err
	}
	if options.httpClient == nil {
		return nil, invalidInput("HTTP client must not be nil")
	}
	httpClient := *options.httpClient
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &Client{token: token, baseURL: baseURL, http: &httpClient}, nil
}

func normalizeBaseURL(value string) (string, error) {
	parsed, err := url.Parse(value)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", invalidInput("base URL must be an absolute HTTP or HTTPS URL")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", invalidInput("base URL must not include credentials, a query, or a fragment")
	}
	text := parsed.String()
	if !strings.HasSuffix(text, "/") {
		text += "/"
	}
	return text, nil
}

type apiRequest struct {
	method string
	path   string
	query  url.Values
	header http.Header
	body   []byte
	retry  bool
}

type apiResponse struct {
	status int
	header http.Header
	body   []byte
}

// execute sends the request, retrying once on a transport failure (including
// a failure while reading the response body) with the same body and headers.
// It never retries an HTTP response or a cancelled context.
func (c *Client) execute(ctx context.Context, req apiRequest) (apiResponse, error) {
	endpoint := c.baseURL + strings.TrimLeft(req.path, "/")
	if len(req.query) > 0 {
		endpoint += "?" + req.query.Encode()
	}
	if key := req.header.Get("Idempotency-Key"); key != "" {
		if !validIdempotencyKey(key) || strings.ContainsFunc(key, func(r rune) bool { return r > unicode.MaxASCII }) {
			return apiResponse{}, invalidInput("expected a nonblank Idempotency-Key header of at most 255 printable ASCII characters")
		}
	}
	for name, values := range req.header {
		if !validHeaderName(name) {
			return apiResponse{}, invalidInput("header name %q is not a valid HTTP token", name)
		}
		for _, value := range values {
			if !validHeaderValue(value) {
				return apiResponse{}, invalidInput("header %s must not contain control characters", name)
			}
		}
	}
	attempts := 1
	if req.retry {
		attempts = 2
	}
	var lastErr error
	for range attempts {
		if err := ctx.Err(); err != nil {
			return apiResponse{}, abortedError(err)
		}
		response, err := c.attempt(ctx, endpoint, req)
		if err == nil {
			return response, nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return apiResponse{}, abortedError(ctxErr)
		}
		lastErr = err
	}
	return apiResponse{}, &Error{
		Code:    CodeNetworkError,
		Message: "Could not connect to Stormedo.",
		cause:   lastErr,
	}
}

func (c *Client) attempt(ctx context.Context, endpoint string, req apiRequest) (apiResponse, error) {
	var body io.Reader
	if req.body != nil {
		body = bytes.NewReader(req.body)
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.method, endpoint, body)
	if err != nil {
		return apiResponse{}, err
	}
	for name, values := range req.header {
		httpReq.Header[name] = values
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.token)
	httpReq.Header.Set("User-Agent", "stormedo-go/"+Version)
	response, err := c.http.Do(httpReq)
	if err != nil {
		return apiResponse{}, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return apiResponse{}, err
	}
	return apiResponse{status: response.StatusCode, header: response.Header, body: data}, nil
}

func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for _, b := range []byte(name) {
		if b <= ' ' || b >= 0x7f || strings.IndexByte(`"(),/:;<=>?@[\]{}`, b) >= 0 {
			return false
		}
	}
	return true
}

// validHeaderValue rejects the control characters, such as CR, LF and NUL,
// that net/http refuses to send. Horizontal tab is allowed.
func validHeaderValue(value string) bool {
	for _, b := range []byte(value) {
		if (b < ' ' && b != '\t') || b == 0x7f {
			return false
		}
	}
	return true
}

func abortedError(cause error) *Error {
	return &Error{
		Code:    CodeRequestAborted,
		Message: "The request to Stormedo was cancelled.",
		cause:   cause,
	}
}

// parseEnvelope validates the API envelope and returns its data, or the
// API error it carries.
func parseEnvelope(response apiResponse) (json.RawMessage, string, error) {
	requestID := response.header.Get("X-Request-Id")
	invalid := func(message string, cause error) error {
		return &Error{
			Code:      CodeInvalidResponse,
			Status:    response.status,
			RequestID: requestID,
			Message:   message,
			cause:     cause,
		}
	}
	if !json.Valid(response.body) {
		return nil, "", invalid("Stormedo returned an invalid JSON response.", nil)
	}
	r := &reader{}
	envelope := r.object(response.body, "response")
	success := envelope.boolean("success")
	data := envelope.get("data")
	errorRaw := envelope.get("error")
	if id := envelope.str("request_id"); r.err == nil && id != "" {
		requestID = id
	}
	var apiError object
	if r.err == nil && !isNull(errorRaw) {
		apiError = r.object(errorRaw, "response.error")
		apiError.str("code")
		apiError.str("message")
	}
	if r.err != nil {
		return nil, "", invalid("Stormedo returned an invalid API response.", r.err)
	}

	if response.status < 200 || response.status > 299 || !success {
		failure := &Error{
			Code:      CodeHTTPError,
			Status:    response.status,
			RequestID: requestID,
			Message:   fmt.Sprintf("Stormedo returned HTTP %d.", response.status),
		}
		if apiError.m != nil {
			if code := apiError.str("code"); code != "" {
				failure.Code = code
			}
			if message := apiError.str("message"); message != "" {
				failure.Message = message
			}
			if details, ok := apiError.m["details"]; ok && !isNull(details) {
				failure.Details = details
			}
		}
		return nil, requestID, failure
	}
	if isNull(data) {
		return nil, requestID, &Error{
			Code:      CodeInvalidResponse,
			Status:    response.status,
			RequestID: requestID,
			Message:   "Stormedo returned a response without data.",
		}
	}
	return data, requestID, nil
}

// call executes the request and maps the response data with parse. Any
// field that parse rejects becomes an invalid_response error.
func call[T any](c *Client, ctx context.Context, req apiRequest, parse func(*reader, json.RawMessage) T) (T, error) {
	var zero T
	response, err := c.execute(ctx, req)
	if err != nil {
		return zero, err
	}
	data, requestID, err := parseEnvelope(response)
	if err != nil {
		return zero, err
	}
	r := &reader{}
	result := parse(r, data)
	if r.err != nil {
		return zero, &Error{
			Code:      CodeInvalidResponse,
			Status:    response.status,
			RequestID: requestID,
			Message:   "Stormedo returned invalid data.",
			cause:     r.err,
		}
	}
	return result, nil
}

func jsonRequest(method, path string, payload any, idempotencyKey string) (apiRequest, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return apiRequest{}, invalidInput("request body must be JSON serializable: %v", err)
	}
	header := http.Header{}
	header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		header.Set("Idempotency-Key", idempotencyKey)
	}
	return apiRequest{method: method, path: path, header: header, body: body, retry: true}, nil
}

func validIdempotencyKey(key string) bool {
	return strings.TrimSpace(key) != "" && len(key) <= 255 && !strings.ContainsFunc(key, unicode.IsControl)
}

func idempotencyKey(key string) string {
	if key != "" {
		return key
	}
	return newUUID()
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	var out [36]byte
	hex.Encode(out[0:8], b[0:4])
	out[8] = '-'
	hex.Encode(out[9:13], b[4:6])
	out[13] = '-'
	hex.Encode(out[14:18], b[6:8])
	out[18] = '-'
	hex.Encode(out[19:23], b[8:10])
	out[23] = '-'
	hex.Encode(out[24:], b[10:])
	return string(out[:])
}

func resourcePath(format, id string) (string, error) {
	if id == "" {
		return "", invalidInput("resource ID must be a non-empty string")
	}
	return fmt.Sprintf(format, url.PathEscape(id)), nil
}
