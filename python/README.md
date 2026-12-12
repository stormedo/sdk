# Stormedo Python SDK

This package sends durable HTTP requests through Stormedo and authenticates or
verifies signed deliveries from Stormedo. It supports Python 3.10 and newer.

## Install

```bash
uv add stormedo
```

## Send requests

Use `Stormedo` in synchronous applications:

```python
import os
from datetime import timedelta

from stormedo import Stormedo

stormedo = Stormedo(os.environ["STORMEDO_TOKEN"])
request = stormedo.send(
    "https://example.com/webhook",
    body={"message": "hello from Stormedo"},
    delay=timedelta(minutes=5),
    max_attempts=5,
)
```

Use `AsyncStormedo` when the application already runs an event loop:

```python
import os

from stormedo import AsyncStormedo

async_stormedo = AsyncStormedo(os.environ["STORMEDO_TOKEN"])
request = await async_stormedo.send(
    "https://example.com/webhook",
    body={"message": "hello from Stormedo"},
)
```

Create one client, reuse it, and call `close()` or `aclose()` during application
shutdown.

Use `raw_body` when bytes must be sent unchanged. Headers supplied in `headers`
are sent to the destination. Stormedo never forwards the project API key.

```python
request = stormedo.send(
    "https://example.com/events",
    raw_body=b"event=created",
    content_type="application/x-www-form-urlencoded",
    headers={"Authorization": "Bearer destination-token"},
)
```

Batch items use `BatchRequest` values instead of dictionaries:

```python
from datetime import timedelta

from stormedo import BatchRequest

requests = stormedo.send_batch(
    [
        BatchRequest(
            url="https://example.com/orders",
            body={"order_id": "ord_123"},
        ),
        BatchRequest(
            url="https://example.com/inventory",
            body={"warehouse_id": "wh_7"},
            delay=timedelta(hours=1),
        ),
    ]
)
```

`delay`, `timeout`, and `max_wait` accept `timedelta`. `deliver_at` accepts a
timezone-aware `datetime`.

`max_wait` caps the wait between two retries. It accepts 1 hour through 1 day in
whole seconds and defaults to 1 hour on the API. A longer cap lets a request
with many attempts ride out a longer destination outage:

```python
stormedo.send(
    "https://example.com/webhook",
    body={"event": "invoice.paid"},
    max_attempts=20,
    max_wait=timedelta(days=1),
)
```

`BatchRequest`, `create_schedule`, and `ScheduleRequest` accept `max_wait` too.
Request detail and schedules report the setting as `max_wait_seconds`.

Keys must be nonblank, contain no control characters and fit in 255 bytes.
Header keys must be ASCII.

Bulk replay makes one attempt per page. If the response is lost, check
progress before continuing because the next call may select different sources.

Replay failed requests in bulk with the request list filters, except `status`.
Each call examines up to `limit` failed requests (1 to 100, default 100), oldest
first, and never replays the same source twice:

```python
page = stormedo.replay_failed_requests(search="billing.example.com")
# page.replayed: ReplayedRequest(source_request_id, request_id) values
# page.skipped: SkippedReplay(source_request_id, reason, message) values
# continue with cursor=page.next_cursor while page.has_more is True

result = stormedo.replay_all_failed_requests(search="billing.example.com")
if result.stopped_by_plan_limit:
    ...  # The monthly allowance ran out. result.next_cursor resumes the pass.
```

`replay_all_failed_requests` follows `next_cursor` until `has_more` is false or
the plan limit stops the pass, and returns every replayed and skipped source in
one `FailedRequestReplay`. A plan limit hit on the first call raises
`StormedoError` with `plan_limit_exceeded`. A plan limit hit on a later call
returns the progress so far with `stopped_by_plan_limit=True`. If a call fails
for another reason, the error is raised and the progress is not returned;
calling again with the same filters is safe because sources that already have a
replay are excluded.

The synchronous and asynchronous clients expose the same operations:

- `send` and `send_batch`
- `list_requests`, `get_request`, `list_request_attempts`, `cancel_request`,
  `replay_request`, `replay_failed_requests`, and `replay_all_failed_requests`
- `create_schedule`, `list_schedules`, `get_schedule`, `update_schedule`,
  `pause_schedule`, `resume_schedule`, and `delete_schedule`

Create schedules with a timing helper instead of constructing the API payload:

```python
from datetime import timedelta

from stormedo import cron_timing, interval_timing

schedule = stormedo.create_schedule(
    name="sync-inventory",
    timing=cron_timing("0 */6 * * *", "Asia/Kolkata"),
    url="https://example.com/inventory/sync",
    method="PUT",
    body={"full_sync": True},
    timeout=timedelta(minutes=2),
    max_attempts=4,
)

stormedo.update_schedule(
    schedule.id,
    timing=interval_timing(timedelta(hours=4)),
)
```

`cron_timing` accepts a five-field cron expression and an IANA timezone.
`interval_timing` accepts a `timedelta` containing a whole number of minutes
from one minute through 30 days. Pass a future timezone-aware `datetime` as
`starts_at` to choose the first run time.

Schedule `method` and `timeout` follow the same rules as `send`. `method`
defaults to `POST`. `timeout` is the per-attempt timeout as a `timedelta` from
1 second through 5 minutes and defaults to 50 seconds. Schedule responses
include `method` and `timeout_seconds`. `update_schedule` with `request`
replaces the whole request definition, so an omitted `method` or `timeout`
resets to its default.

## Configure delivery verification

Create one verifier with the project ID and reuse it across requests:

```python
import os

from stormedo import DeliveryVerifier

project_id = os.environ["STORMEDO_PROJECT_ID"]
verifier = DeliveryVerifier(project_id)
```

For asynchronous applications:

```python
from stormedo import AsyncDeliveryVerifier

async_verifier = AsyncDeliveryVerifier(project_id)
```

## Authenticate without checking the body

Use `authenticate_delivery` when the platform cannot provide the raw body. It
authenticates Stormedo and the request context but does not prove payload
integrity.

```python
delivery = verifier.authenticate_delivery(
    signature=signature,
    request_id=request_id,
    expected_url="https://example.com/webhooks/stormedo",
    method="POST",
)

assert delivery.payload_integrity == "unchecked"
```

## Verify the exact body

Use `verify_delivery` when the receiver can capture the exact raw bytes before
a JSON or form parser changes them:

```python
delivery = verifier.verify_delivery(
    signature=signature,
    request_id=request_id,
    expected_url="https://example.com/webhooks/stormedo",
    method="POST",
    raw_body=raw_body,
)

assert delivery.payload_integrity == "verified"
```

## Pass the request headers

Both methods on both verifiers also accept the request's headers as the
keyword-only `headers` argument instead of `signature` and `request_id`. The SDK
reads `Stormedo-Signature` and `Stormedo-Request-Id` from them, matching names
case-insensitively:

```python
delivery = verifier.verify_delivery(
    headers=request.headers,
    expected_url="https://example.com/webhooks/stormedo",
    method="POST",
    raw_body=raw_body,
)
```

`headers` can be `request.headers` from FastAPI or Starlette, Flask or
Werkzeug, Django, and aiohttp, any mapping of header names to values, or an
iterable of `(name, value)` pairs such as the ASGI `scope["headers"]` list.
A missing or empty header raises `DeliveryVerificationError` with
`missing_header`. A header sent more than once, present under two names that
differ only by case, or containing a comma raises `duplicated_header`. Passing
`headers` together with `signature` or `request_id`, or passing neither, raises
`TypeError`.

## Receiver responsibilities

- Reject missing or duplicated `Stormedo-Signature` and
  `Stormedo-Request-Id` headers before calling the core verifier, or pass
  `headers` and let the SDK check them.
- Treat `Stormedo-Attempt` and `Stormedo-Max-Attempts` as unsigned hints.
  The signature does not cover them, so do not rely on them for security
  decisions.
- Supply the complete public destination URL from trusted configuration. Do not
  trust forwarded request headers unless the application has an explicit proxy
  trust boundary.
- Authenticate or verify at ingress while the delivery token is current.
- Parse the application body only after `verify_delivery` succeeds when payload
  integrity is required.

## Errors

Stormedo API and network failures raise `StormedoError`. Use `code` for program
logic and `request_id` when contacting Stormedo support. A response that does
not match the expected shape raises `StormedoError` with code
`invalid_response`.

New values may appear in enum fields such as `status`, `method`, and
`retry.reason`. Their types list the known values, but handle unknown values,
for example with a fallback branch.
A schedule timing type that this SDK version does not know keeps its raw
`timing.type` string, with the cron and interval fields set to `None`.

Verification failures raise `DeliveryVerificationError`. Use its `code` to
handle the failure.
