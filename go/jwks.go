package stormedo

import (
	"container/list"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxJWKSBytes          = 64 * 1024
	maxJWKSKeys           = 8
	jwksTimeout           = 5 * time.Second
	jwksRefreshCooldown   = 30 * time.Second
	maxSharedJWKSCaches   = 128
	maxCacheLifetimeInSec = 10 * 365 * 24 * 60 * 60
)

var (
	base64URLPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	noCachePattern   = regexp.MustCompile(`(?i)(?:^|,)\s*(?:no-store|no-cache)\b`)
	maxAgePattern    = regexp.MustCompile(`(?i)(?:^|,)\s*max-age\s*=\s*"?(\d+)"?`)
	base64URL        = base64.RawURLEncoding.Strict()
)

// jwksHTTPClient fetches signing keys. It never follows redirects; the
// deadline comes from the request context.
var jwksHTTPClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return errors.New("stormedo: JWKS redirects are not followed")
	},
}

// The registry shares one key cache per JWKS URL across verifiers in the
// process, evicting the least recently used URL past 128 entries.
var jwksRegistry = struct {
	sync.Mutex
	order   *list.List
	entries map[string]*list.Element
}{order: list.New(), entries: map[string]*list.Element{}}

func sharedJWKSCache(jwksURL string) *jwksCache {
	jwksRegistry.Lock()
	defer jwksRegistry.Unlock()
	if element, ok := jwksRegistry.entries[jwksURL]; ok {
		jwksRegistry.order.MoveToFront(element)
		return element.Value.(*jwksCache)
	}
	cache := &jwksCache{url: jwksURL}
	jwksRegistry.entries[jwksURL] = jwksRegistry.order.PushFront(cache)
	if jwksRegistry.order.Len() > maxSharedJWKSCaches {
		oldest := jwksRegistry.order.Back()
		jwksRegistry.order.Remove(oldest)
		delete(jwksRegistry.entries, oldest.Value.(*jwksCache).url)
	}
	return cache
}

type keySet struct {
	keys       map[string]ed25519.PublicKey
	expiresAt  time.Time
	generation uint64
	etag       string
}

type keyRefresh struct {
	done   chan struct{}
	result *keySet
	err    error
}

type jwksCache struct {
	url string

	mu          sync.Mutex
	cached      *keySet
	refreshing  *keyRefresh
	generation  uint64
	lastAttempt time.Time
}

func (c *jwksCache) key(ctx context.Context, kid string) (ed25519.PublicKey, error) {
	set, err := c.currentKeySet(ctx)
	if err != nil {
		return nil, err
	}
	if key, ok := set.keys[kid]; ok {
		return key, nil
	}
	c.mu.Lock()
	inCooldown := c.refreshing == nil && !c.lastAttempt.IsZero() && time.Since(c.lastAttempt) < jwksRefreshCooldown
	c.mu.Unlock()
	if inCooldown {
		return nil, verificationError(CodeUnknownSigningKey)
	}
	set, err = c.refresh(ctx, true, set.generation)
	if err != nil {
		return nil, err
	}
	if key, ok := set.keys[kid]; ok {
		return key, nil
	}
	return nil, verificationError(CodeUnknownSigningKey)
}

func (c *jwksCache) currentKeySet(ctx context.Context) (*keySet, error) {
	c.mu.Lock()
	cached := c.cached
	c.mu.Unlock()
	if cached != nil && time.Now().Before(cached.expiresAt) {
		return cached, nil
	}
	var generation uint64
	if cached != nil {
		generation = cached.generation
	}
	return c.refresh(ctx, false, generation)
}

// refresh fetches the key set unless a newer one is already cached. One
// fetch runs at a time, detached from any caller's context and bounded by its
// own deadline, so a cancelled caller does not fail the others. Every caller,
// including the one that started the fetch, waits with its own context.
func (c *jwksCache) refresh(ctx context.Context, force bool, previousGeneration uint64) (*keySet, error) {
	c.mu.Lock()
	if c.cached != nil {
		if force && c.cached.generation > previousGeneration {
			defer c.mu.Unlock()
			return c.cached, nil
		}
		if !force && time.Now().Before(c.cached.expiresAt) {
			defer c.mu.Unlock()
			return c.cached, nil
		}
	}
	running := c.refreshing
	if running == nil && ctx.Err() != nil {
		c.mu.Unlock()
		return nil, &DeliveryVerificationError{Code: CodeJWKSUnavailable, cause: ctx.Err()}
	}
	if running == nil {
		running = &keyRefresh{done: make(chan struct{})}
		c.refreshing = running
		c.lastAttempt = time.Now()
		go c.runRefresh(context.WithoutCancel(ctx), running, c.cached)
	}
	c.mu.Unlock()
	select {
	case <-running.done:
		return running.result, running.err
	case <-ctx.Done():
		return nil, &DeliveryVerificationError{Code: CodeJWKSUnavailable, cause: ctx.Err()}
	}
}

func (c *jwksCache) runRefresh(ctx context.Context, running *keyRefresh, cached *keySet) {
	result, err := c.fetch(ctx, cached)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.generation++
		result.generation = c.generation
		c.cached = result
	}
	running.result, running.err = result, err
	c.refreshing = nil
	close(running.done)
}

func (c *jwksCache) fetch(ctx context.Context, cached *keySet) (*keySet, error) {
	ctx, cancel := context.WithTimeout(ctx, jwksTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return nil, &DeliveryVerificationError{Code: CodeJWKSUnavailable, cause: err}
	}
	request.Header.Set("Accept", "application/json")
	if cached != nil && cached.etag != "" {
		request.Header.Set("If-None-Match", cached.etag)
	}
	response, err := jwksHTTPClient.Do(request)
	if err != nil {
		return nil, &DeliveryVerificationError{Code: CodeJWKSUnavailable, cause: err}
	}
	defer response.Body.Close()

	expiresAt := cacheExpiry(response.Header.Get("Cache-Control"))
	if response.StatusCode == http.StatusNotModified {
		if cached == nil {
			return nil, verificationError(CodeInvalidJWKS)
		}
		return &keySet{keys: cached.keys, expiresAt: expiresAt, etag: cached.etag}, nil
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, verificationError(CodeJWKSUnavailable)
	}
	if response.ContentLength > maxJWKSBytes {
		return nil, verificationError(CodeInvalidJWKS)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxJWKSBytes+1))
	if err != nil {
		return nil, &DeliveryVerificationError{Code: CodeJWKSUnavailable, cause: err}
	}
	if len(body) > maxJWKSBytes {
		return nil, verificationError(CodeInvalidJWKS)
	}
	keys, err := parseKeySet(body)
	if err != nil {
		return nil, err
	}
	return &keySet{keys: keys, expiresAt: expiresAt, etag: response.Header.Get("ETag")}, nil
}

func parseKeySet(body []byte) (map[string]ed25519.PublicKey, error) {
	var document struct {
		Keys []map[string]json.RawMessage `json:"keys"`
	}
	var top map[string]json.RawMessage
	if !utf8.Valid(body) || json.Unmarshal(body, &top) != nil || top == nil {
		return nil, verificationError(CodeInvalidJWKS)
	}
	if raw, ok := top["keys"]; !ok || len(raw) == 0 || raw[0] != '[' || json.Unmarshal(raw, &document.Keys) != nil {
		return nil, verificationError(CodeInvalidJWKS)
	}
	if len(document.Keys) > maxJWKSKeys {
		return nil, verificationError(CodeInvalidJWKS)
	}
	keys := make(map[string]ed25519.PublicKey, len(document.Keys))
	for _, jwk := range document.Keys {
		kid, key, ok := parsePublicJWK(jwk)
		if !ok {
			return nil, verificationError(CodeInvalidJWKS)
		}
		if _, duplicate := keys[kid]; duplicate {
			return nil, verificationError(CodeInvalidJWKS)
		}
		keys[kid] = key
	}
	return keys, nil
}

func parsePublicJWK(jwk map[string]json.RawMessage) (string, ed25519.PublicKey, bool) {
	if jwk == nil {
		return "", nil, false
	}
	for name, want := range map[string]string{"kty": "OKP", "crv": "Ed25519", "alg": "EdDSA", "use": "sig"} {
		if value, ok := jsonString(jwk[name]); !ok || value != want {
			return "", nil, false
		}
	}
	if _, private := jwk["d"]; private {
		return "", nil, false
	}
	kid, ok := jsonString(jwk["kid"])
	if !ok || kid == "" {
		return "", nil, false
	}
	x, ok := jsonString(jwk["x"])
	if !ok || !base64URLPattern.MatchString(x) {
		return "", nil, false
	}
	key, err := base64URL.DecodeString(x)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return "", nil, false
	}
	return kid, ed25519.PublicKey(key), true
}

func cacheExpiry(cacheControl string) time.Time {
	now := time.Now()
	if cacheControl == "" || noCachePattern.MatchString(cacheControl) {
		return now
	}
	match := maxAgePattern.FindStringSubmatch(cacheControl)
	if match == nil {
		return now
	}
	seconds, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		return now
	}
	return now.Add(time.Duration(min(seconds, maxCacheLifetimeInSec)) * time.Second)
}

func validateJWKSURL(value string) (string, error) {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", invalidInput("JWKS URL must be an absolute URL")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", invalidInput("JWKS URL must not include credentials, a query, or a fragment")
	}
	if parsed.Scheme == "https" || (parsed.Scheme == "http" && isLoopbackHost(parsed.Hostname())) {
		return parsed.String(), nil
	}
	return "", invalidInput("JWKS URL must use HTTPS except for loopback development")
}

func isLoopbackHost(hostname string) bool {
	if hostname == "localhost" || hostname == "::1" {
		return true
	}
	octets := strings.Split(hostname, ".")
	if len(octets) != 4 || octets[0] != "127" {
		return false
	}
	for _, octet := range octets {
		value, err := strconv.Atoi(octet)
		if err != nil || len(octet) > 3 || strings.TrimLeft(octet, "0123456789") != "" || value > 255 {
			return false
		}
	}
	return true
}
