# Stormedo SDKs

[![npm](https://img.shields.io/npm/v/@stormedo/sdk?label=npm)](https://www.npmjs.com/package/@stormedo/sdk)
[![PyPI](https://img.shields.io/pypi/v/stormedo?label=PyPI)](https://pypi.org/project/stormedo/)
[![crates.io](https://img.shields.io/crates/v/stormedo)](https://crates.io/crates/stormedo)
[![Go Reference](https://pkg.go.dev/badge/github.com/stormedo/sdk/go.svg)](https://pkg.go.dev/github.com/stormedo/sdk/go)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

Official JavaScript, TypeScript, Python, Go and Rust SDKs for [Stormedo](https://stormedo.com).

Stormedo sends HTTP requests for your app: now, after a delay, or on a
schedule. It retries failed deliveries with backoff and signs every delivery
so your endpoint can verify it came from Stormedo. Automatic retries never
count as extra requests.

| Language | Package | Requires | Docs |
| --- | --- | --- | --- |
| JavaScript and TypeScript | [`@stormedo/sdk`](https://www.npmjs.com/package/@stormedo/sdk) | Node.js 22+ | [JavaScript SDK](https://stormedo.com/docs/sdks/javascript/) |
| Python | [`stormedo`](https://pypi.org/project/stormedo/) | Python 3.10+ | [Python SDK](https://stormedo.com/docs/sdks/python/) |
| Go | [`github.com/stormedo/sdk/go`](https://pkg.go.dev/github.com/stormedo/sdk/go) | Go 1.26+ | [Go SDK README](go/README.md) |
| Rust | [`stormedo`](https://crates.io/crates/stormedo) | Rust 1.88+ | [Rust SDK README](rust/README.md) |

The [Stormedo CLI](cli/README.md) is a separate Rust tool for approving a project, configuring its API key and verifying a delivery.

## Install

```bash
npm install @stormedo/sdk
```

```bash
pip install stormedo
```

```bash
go get github.com/stormedo/sdk/go
```

```bash
cargo add stormedo@0.1.0
```

The [Rust example](rust/README.md#install) also uses Tokio and `serde_json`.
Other executors can use a
[custom transport](rust/README.md#other-executors).

## Send a request

Create a project API key in the [Stormedo dashboard](https://app.stormedo.com),
then schedule a request for five minutes from now with up to five delivery
attempts, including the first. Set `STORMEDO_TOKEN` in your environment.

```ts
import { Stormedo } from "@stormedo/sdk";

const stormedo = new Stormedo(process.env.STORMEDO_TOKEN!);

const request = await stormedo.send("https://example.com/webhook", {
  body: { message: "hello from Stormedo" },
  delay: { minutes: 5 },
  maxAttempts: 5,
});
```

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

```go
import stormedo "github.com/stormedo/sdk/go"

client, err := stormedo.New(os.Getenv("STORMEDO_TOKEN"))
if err != nil {
	return err
}
request, err := client.Send(ctx, "https://example.com/webhook", stormedo.SendOptions{
	Body:        map[string]any{"message": "hello from Stormedo"},
	Delay:       5 * time.Minute,
	MaxAttempts: 5,
})
```

```rust
use std::time::Duration;
use stormedo::{Client, SendOptions};

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let client = Client::new(&std::env::var("STORMEDO_TOKEN")?)?;
    let request = client.send("https://api.stormedo.com/ping", SendOptions {
        body: Some(serde_json::json!({ "message": "hello from Stormedo" })),
        delay: Some(Duration::from_secs(300)),
        max_attempts: Some(5),
        ..Default::default()
    }).await?;
    println!("Accepted {}", request.id);
    Ok(())
}
```

The SDKs also cover batches, recurring schedules (cron or fixed interval),
request history, cancel and replay. See the package READMEs:
[JavaScript](javascript/README.md), [Python](python/README.md),
[Go](go/README.md) and [Rust](rust/README.md).

## Verify deliveries

Every delivery carries a `Stormedo-Signature` header. Every SDK verifies it
against your project's public keys, so there is no shared secret to store:

- `verifyDelivery` (`verify_delivery` in Python and Rust, `VerifyDelivery` in Go)
  checks the signature, the request context and the exact raw body. In a Go
  `net/http` handler, `VerifyRequest` reads the headers and body for you.
- `authenticateDelivery` (`authenticate_delivery`, `AuthenticateDelivery`)
  checks the signature and request context when your framework cannot give
  you the raw body.

Receivers should still store the request ID with their side effect, because
delivery is at least once. See
[delivery verification](https://stormedo.com/docs/concepts/delivery-verification/).

## Repository layout

| Path | Contents |
| --- | --- |
| [`javascript/`](javascript/) | JavaScript and TypeScript package |
| [`python/`](python/) | Python package |
| [`go/`](go/) | Go module |
| [`rust/`](rust/) | Async Rust crate with a pluggable HTTP transport |
| [`fixtures/`](fixtures/) | Signing test vectors shared by all four languages |
| [`docs/`](docs/) | Architecture, development and release guides |

## Support and security

- Questions and bug reports: [open an issue](https://github.com/stormedo/sdk/issues)
  or email contact@stormedo.com.
- Security issues: see [SECURITY.md](SECURITY.md). Please do not open a public
  issue.

## License

[MIT](LICENSE)
