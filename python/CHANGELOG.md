# Changelog

## 0.1.0

First stable release for public use. It includes:

- Synchronous `Stormedo` and asynchronous `AsyncStormedo` clients to send one request or a batch, list requests and attempts, and get, cancel, or replay a request.
- Schedule APIs to create, list, get, update, pause, resume, and delete cron and interval schedules.
- Synchronous and asynchronous delivery verification with `authenticate_delivery` and `verify_delivery`, automatic project JWKS discovery, and shared in-memory key caches.
- `StormedoError` and `DeliveryVerificationError` with stable error codes, including `invalid_response` for malformed API data.

Changes since 0.1.0rc2:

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
