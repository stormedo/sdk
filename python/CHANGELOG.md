# Changelog

## Unreleased

- Add optional `method` and `timeout` to `create_schedule` and to `ScheduleRequest` for `update_schedule`, on both clients. They are sent as `request.method` and `request.timeout` with the same validation as `send`, so an invalid `timedelta` raises `ValueError` before the request.
- Add `method` and `timeout_seconds` to `ScheduleSummary` and `ScheduleRequestDefinition`. Requires the Stormedo API version that returns `method` and `timeout_seconds` on schedules. Earlier API versions omit them, which raises `invalid_response`.

## 0.1.0

First stable release for public use. It includes:

- Synchronous `Stormedo` and asynchronous `AsyncStormedo` clients to send one request or a batch, list requests and attempts, and get, cancel, or replay a request.
- Schedule APIs to create, list, get, update, pause, resume, and delete cron and interval schedules.
- Synchronous and asynchronous delivery verification with `authenticate_delivery` and `verify_delivery`, automatic project JWKS discovery, and shared in-memory key caches.
- `StormedoError` and `DeliveryVerificationError` with stable error codes, including `invalid_response` for malformed API data.

Changes since 0.1.0rc2:

- Requires the Stormedo API version that uses `max_attempts` on `/send` and schedules. Earlier API versions ignore `max_attempts` on `/send`, reject the new schedule request shape, and return schedules without `max_attempts`, which raises `invalid_response`.
- Send `max_attempts` as total attempts everywhere. `send` with `raw_body` uses the `max_attempts` query parameter instead of `retry`, and schedule create and update send `request.retry: {"max_attempts": ...}` instead of a number of additional retries. Schedule responses are read from `max_attempts` and `request.max_attempts`. The `max_attempts` argument name and meaning are unchanged.
- Keep an unknown schedule timing type as the raw `ScheduleTimingDefinition.type` string, with the cron and interval fields set to `None`, instead of raising `invalid_response`.
- Accept unknown values in enum-like response fields instead of raising `invalid_response`. This covers request `status` and `method`, attempt `status`, retry `reason`, `retry_after_status`, and `delay_source`, cancellation `status`, and schedule `status` and `last_run_outcome`. Type hints keep the known `Literal` values and also allow `str`, so add a fallback branch when matching these fields. Wrong JSON types still raise `invalid_response`.
- Add the `Development Status :: 4 - Beta` classifier. The 0.x API may still change in minor releases before 1.0.

## 0.1.0rc2

- Accept the `timeout` retry reason in request details and attempt history.
- Document the unsigned `Stormedo-Attempt` and `Stormedo-Max-Attempts` delivery headers.

## 0.1.0rc1

- Prepare the initial public release candidate with synchronous and asynchronous request and schedule APIs and signed-delivery verification.
- Serialize JSON submissions once so retries preserve the body and idempotency key.
- Validate API response fields and preserve status and request ID on `invalid_response` errors.
- Ignore additive response fields when constructing response models.
- Report token-parser recursion failures as `malformed_token` on supported Python versions.
- Include MIT licensing and project metadata in distributions.
