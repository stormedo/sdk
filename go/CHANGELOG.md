# Changelog

## Unreleased

- Stop automatic retries for bulk replay to avoid selecting another page after a lost response.
- Validate supplied idempotency keys and require one batch result per submitted request.
- Accept omitted optional response fields and retain the envelope request ID for malformed API errors.

## 0.1.0

- Add the Go module `github.com/stormedo/sdk/go` (package `stormedo`) with no dependencies outside the standard library. Requires Go 1.26 or newer.
- Add `New` with `WithBaseURL` and `WithHTTPClient`. The client never follows redirects and uses a 30 second timeout unless an HTTP client is supplied.
- Add `Send`, `SendRaw`, `SendBatch`, `ListRequests`, `GetRequest`, `ListRequestAttempts`, `CancelRequest`, `ReplayRequest`, `ReplayFailedRequests` and `ReplayAllFailedRequests` with the same validation ranges, automatic idempotency keys and single network retry as the JavaScript and Python SDKs.
- Add `CreateSchedule`, `ListSchedules`, `GetSchedule`, `UpdateSchedule`, `PauseSchedule`, `ResumeSchedule` and `DeleteSchedule` with `CronTiming` and `IntervalTiming`. Timing is validated when the schedule is created or updated. An unknown timing type keeps its `Type` with empty cron and interval fields.
- Add `NewDeliveryVerifier` with `AuthenticateDelivery` and `VerifyDelivery`, the same checks, limits, key caching and 21 error codes as the other SDKs, and a shared in-memory key cache per JWKS URL.
- Add `VerifyRequest` for `net/http` handlers. It reads the `Stormedo-Signature` and `Stormedo-Request-Id` headers, rejects absent, repeated or comma-joined values, reads at most 256 KiB of body, verifies the delivery against a caller-supplied URL and method, and leaves `r.Body` readable.
- Return `*Error` with `Code`, `Status`, `RequestID`, `Message` and `Details` for API, network, cancellation and malformed response failures. Invalid arguments return an error wrapping `ErrInvalidInput` before any request.
- Parse response timestamps into `time.Time`. A timestamp that is not RFC 3339 is an `invalid_response` error.
