# Changelog

## Unreleased

- Stop automatic retries for bulk replay to avoid selecting another page after a lost response.
- Validate supplied idempotency keys and require one batch result per submitted request.
- Accept omitted optional response fields and retain the envelope request ID for malformed API errors.

## 0.4.0

- `authenticateDelivery` and `verifyDelivery` accept `headers` instead of `signature` and `requestId`: a Fetch `Headers` object or a Node.js header record. The SDK reads `Stormedo-Signature` and `Stormedo-Request-Id` case-insensitively, throws `missing_header` for an absent or empty header and `duplicated_header` for a repeated, case-duplicated, or comma-joined one. Passing `headers` together with `signature` or `requestId` throws `TypeError`; omitting all three still throws `missing_header` as before. New exported types: `DeliveryHeaders`, `AuthenticateDeliveryFromHeadersInput`, and `VerifyDeliveryFromHeadersInput`. Existing calls and types are unchanged.

## 0.3.0

Requires the Stormedo API version that returns `max_wait_seconds` on request detail and schedules. Earlier API versions omit it, which raises `invalid_response` from `getRequest`, `getSchedule`, and every method that returns a schedule.

- Add `replayFailedRequests` to replay up to 100 failed requests in one call with the request list filters except `status`. It returns the replayed pairs, skipped sources with a reason and message, `stoppedByPlanLimit`, `hasMore`, and `nextCursor`.
- Add `replayAllFailedRequests`, which follows `nextCursor` until `hasMore` is false or the plan limit stops the pass, and returns one combined result. A plan limit hit after the first call returns the progress so far with `stoppedByPlanLimit: true` instead of throwing.
- Add optional `maxWait` to `send`, `sendBatch` items, `createSchedule`, and `updateSchedule` requests. It caps the wait between retries, accepts a duration object from 1 hour through 1 day, and throws `RangeError` before the request when out of range. It is sent as the `max_wait` query parameter with `rawBody` and as `retry.max_wait` otherwise.
- Add `maxWaitSeconds` to `RequestDetail`, `ScheduleSummary`, and `ScheduleRequestDefinition`.

## 0.2.0

- Add optional `method` and `timeout` to `ScheduleRequest` for `createSchedule` and `updateSchedule`. They are sent as `request.method` and `request.timeout` with the same validation as `send`, so an invalid timeout throws `RangeError` before the request.
- Add `method` and `timeoutSeconds` to `ScheduleSummary` and `ScheduleRequestDefinition`. Requires the Stormedo API version that returns `method` and `timeout_seconds` on schedules. Earlier API versions omit them, which raises `invalid_response`.

## 0.1.0

First stable release for public use. It includes:

- Request APIs to send one request or a batch, list requests and attempts, and get, cancel, or replay a request.
- Schedule APIs to create, list, get, update, pause, resume, and delete cron and interval schedules.
- Delivery verification with `authenticateDelivery` and `verifyDelivery`, automatic project JWKS discovery, and a shared in-memory key cache.
- `StormedoError` and `DeliveryVerificationError` with stable error codes, including `invalid_response` for malformed API data.

Changes since 0.1.0-rc.3:

- Requires the Stormedo API version that uses `max_attempts` on `/send` and schedules. Earlier API versions ignore `max_attempts` on `/send`, reject the new schedule request shape, and return schedules without `max_attempts`, which raises `invalid_response`.
- Send `maxAttempts` as total attempts everywhere. `send` with `rawBody` uses the `max_attempts` query parameter instead of `retry`, and schedule create and update send `request.retry: { max_attempts }` instead of a number of additional retries. Schedule responses are read from `max_attempts` and `request.max_attempts`. The `maxAttempts` option name and meaning are unchanged.
- Map an unknown schedule timing type to `{ type: "unknown", rawType }` instead of raising `invalid_response`. Narrowing on `"cron"` and `"interval"` keeps working.
- Accept unknown values in enum-like response fields instead of raising `invalid_response`. This covers request `status` and `method`, attempt `status`, retry `reason`, `retryAfterStatus`, and `delaySource`, cancellation `status`, and schedule `status` and `lastRunOutcome`. Types keep the known values for editor completion and also allow any string, so exhaustive `switch` statements need a `default` branch. Wrong JSON types still raise `invalid_response`.

## 0.1.0-rc.3

- Accept the `timeout` retry reason in request details and attempt history.
- Document the unsigned `Stormedo-Attempt` and `Stormedo-Max-Attempts` delivery headers.

## 0.1.0-rc.2

- Prepare a release to validate npm trusted publishing through GitHub Actions. Runtime behavior is unchanged from 0.1.0-rc.1.

## 0.1.0-rc.1

- Prepare the initial public release candidate with request and schedule APIs and signed-delivery verification.
- Keep the JWKS timeout active through response-body reading and release failed downloads.
- Retry interrupted API response downloads with the same submission body and idempotency key.
- Report caller cancellation as `request_aborted`, including cancellation after response headers.
- Validate API response fields and preserve status and request ID on `invalid_response` errors.
- Build clean output before packing and include MIT licensing and source-map targets.
