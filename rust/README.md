# Stormedo Rust SDK

Send durable HTTP requests, manage schedules and verify signed deliveries.
Requires Rust 1.88 or newer. During development use a path dependency on
the `rust` directory of [stormedo/sdk](https://github.com/stormedo/sdk).

## Send a request

The default transport uses reqwest with rustls on Tokio. Reuse the client
across tasks. Run the following example inside an async application.

```rust,no_run
# #[cfg(feature = "reqwest")]
# async fn example() -> Result<(), Box<dyn std::error::Error>> {
use std::time::Duration;
use stormedo::{Client, SendOptions};

let client = Client::new(&std::env::var("STORMEDO_TOKEN")?)?;
let request = client.send("https://example.com/webhook", SendOptions {
    body: Some(serde_json::json!({ "event": "created" })),
    delay: Some(Duration::from_secs(300)),
    max_attempts: Some(5),
    ..Default::default()
}).await?;
println!("{}", request.id);
# Ok(())
# }
```

Use `None` to omit the body and `Some(serde_json::Value::Null)` for a JSON
null. Set either `delay` (1 second to 30 days) or `deliver_at` (an
`OffsetDateTime` within 30 days of now). The destination `timeout` is 1 to
300 seconds, `max_attempts` is 1 to 20 including the first delivery and
`max_wait` caps retry delays at 1 hour to 1 day. Durations use whole seconds.

```rust,no_run
# async fn examples(client: &stormedo::Client) -> Result<(), stormedo::Error> {
use stormedo::{BatchRequest, Bytes, RequestFilters, SendRawOptions};

let url = "https://example.com/webhook";
let raw = client.send_raw(url, Bytes::from_static(b"a=1&b=2"), SendRawOptions {
    content_type: Some("application/x-www-form-urlencoded".into()),
    ..Default::default()
}).await?;
let batch = client.send_batch(vec![
    BatchRequest { url: url.into(), options: Default::default() },
], None).await?;
let page = client.list_requests(None, RequestFilters::default()).await?;
let detail = client.get_request(&raw.id).await?;
let attempts = client.list_request_attempts(&raw.id).await?;
# Ok(())
# }
```

Raw sends preserve every byte. Destination headers travel separately from
the API token. Batches accept 1 to 100 requests with unique per-item keys.
The final argument of `send_batch` sets the whole batch's idempotency key.

Use `cancel_request` to cancel pending work and `replay_request` for a new
copy. `replay_failed_requests` returns one page. `replay_all_failed_requests`
follows the cursor. If the plan limit interrupts a pass, save `next_cursor`
and resume with the same filters. A limit error before progress is returned
as an error.

## Schedules

```rust,no_run
# async fn schedule(client: &stormedo::Client) -> Result<(), stormedo::Error> {
use stormedo::{ScheduleRequest, ScheduleUpdate, Timing};
use std::time::Duration;

let schedule = client.create_schedule(
    "Sync",
    Timing::interval(Duration::from_secs(300), None),
    ScheduleRequest {
        url: "https://example.com/sync".into(),
        method: Some("PUT".into()),
        timeout: Some(Duration::from_secs(30)),
        ..Default::default()
    },
    None,
).await?;
client.update_schedule(&schedule.id, ScheduleUpdate {
    timing: Some(Timing::cron("0 3 * * *", "UTC")),
    ..Default::default()
}).await?;
# Ok(())
# }
```

Intervals range from 1 minute to 30 days in whole minutes. On creation,
an explicit start must be in the future. Updating `request` replaces its
entire definition. Use `list_schedules`, `get_schedule`, `pause_schedule`,
`resume_schedule` and `delete_schedule` to manage existing schedules.

## Errors and retries

Inspect `Error.code`, `status`, `request_id`, `message` and `details`.
Unknown response enum strings are preserved as `Unknown(String)`. Handle
a fallback case when matching. Malformed responses yield `invalid_response`.

Pass `None` to generate an idempotency key for a submission, batch, single
replay or schedule creation. Generation uses 128 bits of OS randomness and
fails locally with `randomness_unavailable` if unavailable. Supplied keys
must be nonblank, contain no control characters and fit in 255 bytes.
Header keys must be ASCII. Reuse your own key across SDK calls for the same
logical operation.

The SDK retries one network failure with identical bytes and headers,
except for bulk replay, schedule updates and deletes. If a bulk replay
response is lost, inspect progress before continuing. The next call may
select different sources. HTTP errors and explicit cancellation are final.

## Verify a signed delivery

Supply the exact URL and method from trusted configuration. Capture the
original bytes before parsing the body. The verifier checks both required
headers and rejects repeated or comma-joined values.

```rust,no_run
# async fn receive(verifier: &stormedo::DeliveryVerifier,
#     headers: &stormedo::http::HeaderMap, body: &[u8])
#     -> Result<(), stormedo::VerificationError> {
let delivery = verifier.verify_delivery(
    stormedo::DeliveryHeaders::Headers(headers),
    "https://example.com/webhook",
    "POST",
    body,
).await?;
println!("{}", delivery.request_id);
# Ok(())
# }
```

Construct the verifier with `DeliveryVerifier::new("prj_...")?`. No token
is required. Use `DeliveryHeaders::Values { signature, request_id }` only
after checking that each header occurs exactly once. When the original
body is unavailable, `authenticate_delivery` verifies the signed context
and reports unchecked payload integrity. Verification errors display the
stable wire code. Persist the verified ID atomically with the business
effect to prevent duplicate processing.

## Other executors

Disable the default features and implement [Transport]. Pass the same
`Arc<dyn Transport>` to `Client::with_transport` and
`DeliveryVerifier::with_transport`. The adapter owns the connection pool,
TLS validation, timeout and response byte limit. It must return complete
responses, including non-2xx statuses, without redirects or automatic
retries. Cancel I/O on drop. Keep credentials and payloads out of logs.

```rust
use stormedo::{Bytes, Limits, Transport, TransportError, TransportFuture, http::Request};

// Minimal offline adapter demonstrating a failed network attempt.
struct Offline;
impl Transport for Offline {
    fn execute(&self, _request: Request<Bytes>, _limits: Limits) -> TransportFuture<'_> {
        Box::pin(async { Err(TransportError::Network) })
    }
}

let transport = std::sync::Arc::new(Offline);
let client = stormedo::Client::with_transport("example", transport.clone())?;
let verifier = stormedo::DeliveryVerifier::with_transport("prj_example", transport)?;
# Ok::<(), stormedo::Error>(())
```

The API timeout is 30 seconds per attempt. Signing key downloads have a
five-second total deadline and a 64 KiB maximum. Default verifiers share
keys by trusted URL. Custom transports share keys only across clones of
the same transport handle and URL. For controlled deployments, configure
`Client::with_base_url` and `DeliveryVerifier::with_endpoints`. Key URLs
require HTTPS except on loopback.
