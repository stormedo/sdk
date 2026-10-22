# Changelog

## Unreleased

- Serialize JSON submissions once so retries preserve the body and idempotency key.
- Validate API response fields and preserve status and request ID on `invalid_response` errors.
- Ignore additive response fields when constructing response models.
- Report token-parser recursion failures as `malformed_token` on supported Python versions.
- Include MIT licensing and project metadata in distributions.
