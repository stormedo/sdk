# Changelog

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
