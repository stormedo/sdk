# SDK Architecture and Contracts

## Package boundaries

Each language SDK is an independent package with its own manifest, lockfile,
source, tests, README, version, and release artifact. A package contains two
core capabilities:

- a project-authenticated API client for sending and managing durable requests;
- a delivery verifier that validates signed inbound deliveries locally.

The API client communicates with the Stormedo API. Delivery verification does
not call an API verification endpoint. It performs signature, claim, request
context, and body-digest checks inside the application receiving the delivery.

## Public construction

The common path requires only the value the application already owns:

```ts
const stormedo = new Stormedo(token);
const verifier = new DeliveryVerifier(projectId);
```

```python
stormedo = Stormedo(token)
verifier = DeliveryVerifier(project_id)
```

```go
client, err := stormedo.New(token)
verifier, err := stormedo.NewDeliveryVerifier(projectID)
```

```rust
let client = stormedo::Client::new(&token)?;
let verifier = stormedo::DeliveryVerifier::new(&project_id)?;
```

Rust's default constructors use Tokio. For a different executor, pass a
shared transport to each type's `with_transport` constructor. Rust exposes
endpoint overrides through `Client::with_base_url` and
`DeliveryVerifier::with_endpoints`. The other SDKs accept optional constructor
arguments or functional options in Go.

Python provides separate synchronous and asynchronous clients and verifiers so
applications do not need to bridge execution models themselves. Go has one
client and one verifier; every network call takes a `context.Context`, and
construction returns an error instead of panicking.

## Sender contract

Language SDKs should expose the same Stormedo operations using idiomatic names
and types:

- send one request or a batch;
- list requests and inspect attempts;
- get, cancel, and replay a request;
- replay failed requests in bulk, one call or a whole cursor pass;
- create, list, get, update, pause, resume, and delete schedules.

The client owns Stormedo authentication, request serialization, response
mapping, and stable SDK errors. Destination authorization headers remain part
of the forwarded request and must never replace the Stormedo project token.

Validate the response fields used by public models. For malformed remote
data, JavaScript and Python raise `StormedoError`. Go returns
`*stormedo.Error` and Rust returns `stormedo::Error`. Include
`invalid_response`, the HTTP status and the API request ID when available.
Ignore unknown additive fields. Enum-like response fields, such as statuses,
methods, retry reasons and delay sources, accept any string so a new
API value does not require an SDK release. Their types list the known values
for editor completion, and callers must handle unknown values. A wrong JSON
type still raises `invalid_response`. An unknown schedule timing `type` maps
to `{ type: "unknown", rawType }` in JavaScript and keeps the raw `type` with
empty cron and interval fields in Python and Go. Rust preserves the string
as `ScheduleTiming::Unknown`. Go and Rust parse RFC 3339 timestamps into
`time.Time` and `OffsetDateTime` respectively and reject invalid timestamps.
JavaScript and Python return them as strings. Serialize submission bodies once
before retrying so the original body and idempotency key stay together.

`maxAttempts` and `max_attempts` count total delivery attempts, including the
first, and map directly to the API's `max_attempts` for sends, batches, and
schedules.

Schedule creation accepts the name, destination fields, and a language-native
timing value directly. Cron and interval timing helpers keep the backend wire
shape private. Interval helpers accept language-native durations and date
values, then serialize seconds and RFC 3339 timestamps for the API.

Single and batch sends use the same native timing inputs. JavaScript accepts
duration objects and `Date`; Python accepts `timedelta` and timezone-aware
`datetime`; Go accepts `time.Duration` and `time.Time`, where the zero value
means unset. Rust accepts `std::time::Duration` and `OffsetDateTime` and uses
`None` for omitted inputs. Python, Go and Rust use typed `BatchRequest` items.
Rust exposes `send` and `send_raw` and reports local validation errors as
`invalid_input`. Go splits JSON and raw sends into `Send` and `SendRaw`,
and reports invalid arguments before any request with an error wrapping
`ErrInvalidInput`, where JavaScript throws `TypeError` or `RangeError` and
Python raises `TypeError` or `ValueError`.

Submissions use a caller-supplied key or generate one when omitted. Go uses
the empty string for omission. Keys must be nonblank, contain no control
characters and fit in 255 bytes. HTTP header keys must be ASCII. A batch
response must contain exactly one result per submitted item. An omitted
optional model field has the same meaning as an explicit null. Validate the
type whenever a value is present.

Never automatically retry bulk replay. After a lost response, accepted
sources disappear from the next query. Retrying can consume another page
and leave the caller unaware of the first page's results. Schedule updates
and deletes also run once. Other operations may retry one network failure.
Applications remain responsible for business idempotency.

## Delivery verification contract

The verifier exposes two intentionally different operations:

- `authenticateDelivery` or `authenticate_delivery` authenticates the
  signature and trusted request context without checking body integrity;
- `verifyDelivery` or `verify_delivery` performs the same authentication and
  also verifies the SHA-256 digest of the exact raw body bytes.

Callers choose one operation. They do not need to authenticate and then verify
the same delivery. A successful authentication result reports unchecked
payload integrity, while a successful verification result reports verified
payload integrity.

The caller supplies the expected public URL and HTTP method from trusted
application configuration. Framework code must reject missing or duplicated
Stormedo headers and capture raw bytes before JSON, form, or text parsing when
complete verification is required.

JavaScript and Python callers can instead pass the request's headers object.
The SDK then finds `Stormedo-Signature` and `Stormedo-Request-Id`
case-insensitively and applies the same rules as Go's `VerifyRequest`: an absent or empty header fails with
`missing_header`; more than one value, two names that differ only by case, or a
value containing a comma fails with `duplicated_header`, because frameworks and
proxies join repeated headers with commas and a valid token or request ID never
contains one. Passing headers together with the individual values is invalid
input, not a verification error. Omitting both forms keeps each language's
existing behavior: `missing_header` in JavaScript and a `TypeError` for the
missing keyword arguments in Python.

The SDK does not perform business side effects or provide durable request-ID
deduplication. The receiving application must persist the validated request ID
atomically with its business side effect. Committing the ID first can lose work after a crash.

## JWKS discovery and caching

For the production service, a verifier derives its trusted values from the
project ID:

```text
issuer:   https://api.stormedo.com
jwks_url: https://api.stormedo.com/projects/{project_id}/delivery-signing-keys/jwks.json
```

The verifier fetches signing keys automatically. Verifier instances with the
same trusted JWKS URL share an in-memory cache inside the process. Python keeps
separate synchronous caches and asynchronous caches per event loop. Reusing a
verifier remains the simplest usage pattern, but repeated construction does
not start with an empty cache.

Normal request behavior is:

1. The first delivery fetches the project JWKS.
2. Deliveries signed by a cached key perform no JWKS request while the cache is
   fresh.
3. After expiry, the verifier revalidates with the cached `ETag` and can reuse
   the keys after a `304 Not Modified` response.
4. An unknown `kid` triggers one refresh for safe signing-key rotation when
   the cooldown permits it. A key set fetched during the cooldown is not
   fetched a second time, and verification fails if the key is still absent.

Concurrent refreshes are coalesced or serialized within a shared cache. The
cache is process-local and is not a distributed or persistent cache. The
shared registry uses least-recently-used eviction and retains at most 128 JWKS
URLs. Unknown-key refreshes have a 30-second cooldown per URL to prevent
attacker-controlled key IDs from causing repeated network requests. Separate
application processes and serverless cold starts have their own caches. The
JWKS endpoint controls freshness through its cache headers.

The verifier never accepts a key location supplied by a token. It accepts only
the trusted project JWKS URL and enforces bounded response size, key count,
timeout, redirect, transport, and Ed25519 key requirements. Custom JWKS URLs
cannot contain credentials, a query, or a fragment. HTTPS is required except
for loopback development.

JavaScript, Go and the default Rust transport bound the whole fetch,
including the response body, to five seconds. Python uses a five-second
HTTPX inactivity timeout per transport operation, so a download that keeps
making progress can take longer overall. Go runs the shared fetch separately
so a caller can cancel without interrupting other waiters.

## Cross-language consistency

SDKs share behavior, error categories, security limits, and protocol meaning,
but not necessarily identical method signatures. Naming, synchronous versus
asynchronous APIs, byte types, dates, and error representation should remain
idiomatic for the language.

Framework-specific support stays thin. It should extract headers, preserve raw
body bytes, determine a trusted expected URL, call the core verifier, and map
errors into the framework response. Cryptography, JWKS caching, and claim
validation remain in the language SDK core. The Go module includes one such
helper for `net/http`, `VerifyRequest`, because `net/http` is part of the
standard library. It takes the expected URL and method from the caller, reads
exactly one value of each Stormedo header, caps the body at 256 KiB, and
leaves the body readable for the handler.

## Rust transport and verification

The Rust SDK exposes one async client and a separate delivery verifier.
The default constructors use reqwest on Tokio. Without default features,
both accept a shared transport implementing one bounded HTTP attempt.
The SDK owns idempotency and retries. The transport handles redirects by
returning the original status, validates TLS and applies the timeout and
response limit through the last byte. See [the adapter contract](../rust/README.md#other-executors).

Default verifiers share signing keys by trusted JWKS URL. Custom transports
also require the same transport instance to share entries. Each refresh
runs on the caller's executor. Fresh keys remain readable during refresh.
Cancellation leaves the cooldown in place for unknown keys. A waiter can
take over a cold or expired fetch. An unfinished fetch never replaces a
valid key set. Use `DeliveryHeaders::Headers` for a borrowed HTTP header
map. Use `DeliveryHeaders::Values` only after rejecting duplicate headers.
