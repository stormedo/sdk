# Stormedo Go SDK

Official Go SDK for [Stormedo](https://stormedo.com): send HTTP requests now,
later or on a schedule, with durable retries, and verify the signed deliveries
you receive.

```bash
go get github.com/stormedo/sdk/go
```

Requires Go 1.26 or newer and has no dependencies outside the standard library.
The import path ends in `go`, so import the package with an explicit name:

```go
import stormedo "github.com/stormedo/sdk/go"
```

## Send a request

```go
client, err := stormedo.New(os.Getenv("STORMEDO_TOKEN"))
if err != nil {
	return err
}

request, err := client.Send(ctx, "https://example.com/webhook", stormedo.SendOptions{
	Body:        map[string]any{"event": "created"},
	Delay:       5 * time.Minute,
	MaxAttempts: 5,
	MaxWait:     6 * time.Hour,
})
if err != nil {
	return err
}
fmt.Println(request.ID, request.Status)
```

Create one client and reuse it; it is safe for concurrent use. Options use
their zero value for "not set":

| Option | Range |
| --- | --- |
| `Delay` | 1 second to 30 days, whole seconds. Not with `DeliverAt` |
| `DeliverAt` | within 30 days of now |
| `Timeout` | 1 second to 5 minutes, whole seconds |
| `MaxAttempts` | 1 to 20 total attempts, including the first |
| `MaxWait` | 1 hour to 1 day between retries, whole seconds |

`Body` is encoded as JSON once. Use `json.RawMessage("null")` to send a JSON
`null`; a nil `Body` sends no body.

To forward exact bytes, such as a form body or a signed payload, use `SendRaw`.
Its `Headers` go to the destination with an `X-Forward-` prefix, so a
destination `Authorization` header never replaces the Stormedo token:

```go
request, err := client.SendRaw(ctx, "https://example.com/events", []byte("event=created"), stormedo.SendRawOptions{
	ContentType: "application/x-www-form-urlencoded",
	Headers:     map[string]string{"Authorization": "Bearer destination-token"},
})
```

`SendBatch` submits 1 to 100 requests in one call. Per item idempotency keys
must be unique within the batch.

```go
requests, err := client.SendBatch(ctx, []stormedo.BatchRequest{
	{URL: "https://example.com/orders", Body: order, IdempotencyKey: "order-" + order.ID},
	{URL: "https://example.com/audit", DeliverAt: time.Now().Add(time.Hour)},
}, stormedo.SendBatchOptions{})
```

## History, cancel and replay

```go
page, err := client.ListRequests(ctx, stormedo.ListRequestsOptions{
	Status: stormedo.RequestStatusFailed,
	From:   time.Now().Add(-24 * time.Hour),
	Limit:  50,
})
// Pass *page.NextCursor as Cursor to read the next page.

detail, err := client.GetRequest(ctx, "req_123")
attempts, err := client.ListRequestAttempts(ctx, "req_123")
cancellation, err := client.CancelRequest(ctx, "req_123")
replay, err := client.ReplayRequest(ctx, "req_123", stormedo.ReplayRequestOptions{})
```

Keys must be nonblank, contain no control characters and fit in 255 bytes.
Header keys must be ASCII. An empty string means the key was omitted.

Bulk replay makes one attempt per page. If the response is lost, check
progress before continuing because the next call may select different sources.

`ReplayFailedRequests` replays up to 100 failed requests that match the list
filters except `Status`. `ReplayAllFailedRequests` follows the cursor until
nothing remains and returns one combined result. If the plan limit stops the
pass after the first call, it returns the progress so far with
`StoppedByPlanLimit` set instead of an error.

```go
result, err := client.ReplayAllFailedRequests(ctx, stormedo.ReplayFailedRequestsOptions{
	Search: "billing.example.com",
})
fmt.Println(len(result.Replayed), len(result.Skipped), result.StoppedByPlanLimit)
```

Enum-like response fields such as `Status`, `Method` and retry reasons accept
any string, so a value added to the API later does not need an SDK release.
Keep a `default` branch when switching on them.

## Schedules

```go
schedule, err := client.CreateSchedule(ctx, stormedo.CreateScheduleInput{
	Name:   "nightly-report",
	Timing: stormedo.CronTiming("0 2 * * *", "Europe/Berlin"),
	URL:    "https://example.com/reports",
	Body:   map[string]any{"kind": "daily"},
}, stormedo.CreateScheduleOptions{})

schedule, err = client.CreateSchedule(ctx, stormedo.CreateScheduleInput{
	Name:   "sync-inventory",
	Timing: stormedo.IntervalTiming(90*time.Minute, time.Now().Add(time.Hour)),
	URL:    "https://example.com/inventory/sync",
}, stormedo.CreateScheduleOptions{})
```

`CronTiming` takes a five-field cron expression and an IANA timezone.
`IntervalTiming` takes 1 minute to 30 days in whole minutes and an optional
first run time, which must be in the future on create (pass `time.Time{}` to
let the API choose). Timing is validated when the schedule is created or
updated, before any request.

```go
schedules, err := client.ListSchedules(ctx)
detail, err := client.GetSchedule(ctx, "sch_123")
updated, err := client.UpdateSchedule(ctx, "sch_123", stormedo.UpdateScheduleInput{
	Timing: stormedo.CronTiming("0 3 * * *", "UTC"),
})
paused, err := client.PauseSchedule(ctx, "sch_123")
resumed, err := client.ResumeSchedule(ctx, "sch_123")
err = client.DeleteSchedule(ctx, "sch_123")
```

`UpdateSchedule` changes only the parts you set; `Request` replaces the whole
request definition. A timing type this SDK version does not know keeps its
`Type` with the other timing fields empty. `UpdateSchedule` and
`DeleteSchedule` are not retried after a network failure.

## Verify signed deliveries

Every delivery carries a `Stormedo-Signature` token and a `Stormedo-Request-Id`
header. The verifier checks them locally with the project's public signing
keys, which it fetches and caches automatically. Verifiers with the same key
URL share one cache in the process.

`VerifyRequest` does the work for a `net/http` handler: it reads both headers,
reads the body (at most 256 KiB), verifies the signature, context and body
digest, and leaves `r.Body` readable again.

```go
verifier, err := stormedo.NewDeliveryVerifier(os.Getenv("STORMEDO_PROJECT_ID"))
if err != nil {
	log.Fatal(err)
}

// The public URL and method Stormedo delivers to, from your configuration.
const hookURL = "https://example.com/webhooks/stormedo"

http.HandleFunc("POST /webhooks/stormedo", func(w http.ResponseWriter, r *http.Request) {
	delivery, body, err := verifier.VerifyRequest(r, hookURL, http.MethodPost)
	if errors.Is(err, stormedo.ErrDeliveryBodyTooLarge) {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	var verr *stormedo.DeliveryVerificationError
	if errors.As(err, &verr) {
		http.Error(w, string(verr.Code), http.StatusUnauthorized)
		return
	}
	if err != nil {
		http.Error(w, "could not read the delivery", http.StatusBadRequest)
		return
	}
	// Store delivery.RequestID in the same transaction as your side effect
	// to ignore a retried delivery.
	handleEvent(r.Context(), delivery.RequestID, body)
	w.WriteHeader(http.StatusNoContent)
})
```

Take the expected URL and method from trusted configuration, never from
`r.Host`, `r.URL` or forwarding headers. A header that is absent or empty fails
with `missing_header`; one that is repeated or holds a comma fails with
`duplicated_header`.

Outside `net/http`, call the verifier directly with the header values and the
exact body bytes, read before any JSON or form parsing:

```go
delivery, err := verifier.VerifyDelivery(ctx, stormedo.VerifyDeliveryInput{
	Signature:   signature,
	RequestID:   requestID,
	ExpectedURL: hookURL,
	Method:      "POST",
	RawBody:     body,
})
```

`AuthenticateDelivery` checks the signature and context without the body, and
reports `PayloadIntegrity` as `unchecked`. Failures are a
`*stormedo.DeliveryVerificationError` whose `Code` is one of the stable codes,
such as `invalid_signature`, `token_expired`, `audience_mismatch`,
`body_mismatch` or `jwks_unavailable`. For a self-hosted deployment, pass
`stormedo.WithIssuer` and, if needed, `stormedo.WithJWKSURL`; the key URL must
use HTTPS except on loopback.

## Errors

Invalid arguments fail before any request with an error wrapping
`stormedo.ErrInvalidInput`. Every other failure is a `*stormedo.Error`:

```go
var apiErr *stormedo.Error
if errors.As(err, &apiErr) {
	log.Println(apiErr.Code, apiErr.Status, apiErr.RequestID, apiErr.Message)
}
```

| Code | Meaning |
| --- | --- |
| an API code such as `validation_error` | the API rejected the call; `Details` holds the raw JSON details |
| `http_error` | the API failed without an error code |
| `invalid_response` | the response was not the expected JSON shape |
| `network_error` | no complete response |
| `request_aborted` | the context was cancelled or timed out; `errors.Is(err, context.DeadlineExceeded)` works |

Except for bulk replay, schedule updates and deletes, the client retries one
transport failure with the same body and headers. HTTP error responses and cancelled
contexts are never retried. Submissions get a random idempotency key unless
you set `IdempotencyKey`. These keys make a retried submission safe; they do
not replace idempotency in your own business logic.

## Configuration

```go
client, err := stormedo.New(token,
	stormedo.WithBaseURL("http://localhost:8080"),
	stormedo.WithHTTPClient(&http.Client{Timeout: 10 * time.Second}),
)
```

The HTTP client is copied, not modified, and the copy never follows redirects.
Without `WithHTTPClient` the SDK uses a 30 second timeout. Use the context for
per call deadlines.

## License

[MIT](LICENSE)
