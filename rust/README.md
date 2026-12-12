# Stormedo Rust SDK

Send durable HTTP requests, manage schedules and verify signed deliveries.
Requires Rust 1.88 or newer. The default transport uses reqwest with rustls
on Tokio. You can also [bring your own transport](#other-executors).

## Install the preview

From a Cargo project, install the preview from the public SDK repository.
The examples use Tokio and `serde_json`.

```bash
cargo add --git https://github.com/stormedo/sdk.git --rev 8f8cb0c04b5942c0f55f61d2bb3e00b737ddb880 stormedo
cargo add tokio@1 --features macros,rt-multi-thread
cargo add serde_json@1
```

To work against a local checkout, replace the first command with
`cargo add --path ../sdk/rust`, adjusting the path to your checkout.

## Send a request

Create a project API key in the [dashboard](https://app.stormedo.com) and set
`STORMEDO_TOKEN` in your server environment. In a Tokio application, create a
client with `Client::new(&std::env::var("STORMEDO_TOKEN")?)?` and reuse it
across tasks. The [repository quickstart](https://github.com/stormedo/sdk#send-a-request)
shows a complete program.

This function schedules a test delivery for five minutes from now. It returns
the accepted request ID. Use that ID to check the delivery outcome in the
dashboard or with `get_request`.

```rust,no_run
use std::time::Duration;
use stormedo::{Client, SendOptions};

async fn schedule_ping(client: &Client) -> Result<String, stormedo::Error> {
    let options = SendOptions {
        body: Some(serde_json::json!({ "event": "created" })),
        delay: Some(Duration::from_secs(300)),
        max_attempts: Some(5),
        ..Default::default()
    };
    let request = client.send("https://api.stormedo.com/ping", options).await?;
    Ok(request.id)
}
```

Use `None` to omit the body and `Some(serde_json::Value::Null)` for a JSON
null. Set either `delay` (1 second to 30 days) or `deliver_at` (an
`OffsetDateTime` within 30 days of now). The destination `timeout` is 1 to
300 seconds, `max_attempts` is 1 to 20 including the first delivery and
`max_wait` caps retry delays at 1 hour to 1 day. Durations use whole seconds.

## Send raw bytes or a batch

```rust,no_run
use stormedo::{BatchRequest, Bytes, Client, SendRawOptions};

async fn submit(client: &Client, url: &str) -> Result<(), stormedo::Error> {
    let options = SendRawOptions {
        content_type: Some("application/x-www-form-urlencoded".into()),
        ..Default::default()
    };
    let raw = client.send_raw(url, Bytes::from_static(b"a=1&b=2"), options).await?;
    println!("Raw request {}", raw.id);

    let items = vec![BatchRequest { url: url.into(), options: Default::default() }];
    let batch = client.send_batch(items, None).await?;
    for request in batch {
        println!("Batch item {}", request.id);
    }
    Ok(())
}
```

Raw sends preserve every byte. Destination headers travel separately from
the API token. Batches accept 1 to 100 requests with unique per-item keys.
The final argument of `send_batch` sets the whole batch's idempotency key.

## Inspect, cancel and replay requests

```rust,no_run
use stormedo::{Client, RequestFilters};

async fn inspect(client: &Client, id: &str) -> Result<(), stormedo::Error> {
    let page = client.list_requests(None, RequestFilters::default()).await?;
    println!("{} requests on this page", page.items.len());
    let detail = client.get_request(id).await?;
    let attempts = client.list_request_attempts(id).await?;
    println!("{} after {} attempts", detail.summary.status.as_str(), attempts.len());
    Ok(())
}
```

Pass `page.next_cursor` as `RequestFilters.cursor` for the next page, keeping
the same filters. A new request can take a moment to appear in history.
Use `cancel_request` to cancel pending work and `replay_request` for a new
copy. `replay_failed_requests` returns one page. `replay_all_failed_requests`
follows the cursor. If the plan limit interrupts a pass, save `next_cursor`
and resume with the same filters. A limit error before progress is returned
as an error.

## Schedules

```rust,no_run
use std::time::Duration;
use stormedo::{Client, ScheduleRequest, ScheduleUpdate, Timing};

async fn schedule(client: &Client, url: &str) -> Result<(), stormedo::Error> {
    let request = ScheduleRequest {
        url: url.into(),
        method: Some("PUT".into()),
        timeout: Some(Duration::from_secs(30)),
        ..Default::default()
    };
    let timing = Timing::interval(Duration::from_secs(300), None);
    let schedule = client.create_schedule("Sync", timing, request, None).await?;
    let changes = ScheduleUpdate {
        timing: Some(Timing::cron("0 3 * * *", "UTC")),
        ..Default::default()
    };
    client.update_schedule(&schedule.id, changes).await?;
    Ok(())
}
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
use stormedo::{DeliveryHeaders, DeliveryVerifier, VerificationError, http::HeaderMap};

async fn receive(
    verifier: &DeliveryVerifier,
    headers: &HeaderMap,
    body: &[u8],
) -> Result<String, VerificationError> {
    let delivery = verifier.verify_delivery(
        DeliveryHeaders::Headers(headers),
        "https://example.com/webhook",
        "POST",
        body,
    ).await?;
    Ok(delivery.request_id)
}
```

Construct the verifier with `DeliveryVerifier::new("prj_...")?`. No token
is required. Use `DeliveryHeaders::Values { signature, request_id }` only
after checking that each header occurs exactly once. When the original
body is unavailable, `authenticate_delivery` verifies the signed context
and reports unchecked payload integrity. Verification errors display the
stable wire code. Persist the verified ID atomically with the business
effect to prevent duplicate processing.

## Other executors

For a fresh project on another executor, install the SDK without the
default transport. This leaves Tokio and reqwest out of the SDK's runtime
dependencies.

```bash
cargo add --git https://github.com/stormedo/sdk.git --rev 8f8cb0c04b5942c0f55f61d2bb3e00b737ddb880 stormedo --no-default-features
```

Implement `Transport` with your HTTP client. Pass the same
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

fn main() -> Result<(), stormedo::Error> {
    let transport = std::sync::Arc::new(Offline);
    let _client = stormedo::Client::with_transport("example", transport.clone())?;
    let _verifier = stormedo::DeliveryVerifier::with_transport("prj_example", transport)?;
    Ok(())
}
```

The API timeout is 30 seconds per attempt. Signing key downloads have a
five-second total deadline and a 64 KiB maximum. Default verifiers share
keys by trusted URL. Custom transports share keys only across clones of
the same transport handle and URL. For controlled deployments, configure
`Client::with_base_url` and `DeliveryVerifier::with_endpoints`. Key URLs
require HTTPS except on loopback.
