# Changelog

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
