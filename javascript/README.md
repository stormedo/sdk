# Stormedo JavaScript and TypeScript SDK

This package sends durable HTTP requests through Stormedo and authenticates or
verifies signed deliveries from Stormedo. It is intended for server runtimes
and requires Node.js 22 or newer.

## Install

```bash
npm install @stormedo/sdk
```

## Send a request

Create one client with a project API key and reuse it:

```ts
import { Stormedo } from "@stormedo/sdk";

const stormedo = new Stormedo(process.env.STORMEDO_TOKEN!);

const request = await stormedo.send("https://example.com/webhook", {
  body: { message: "hello from Stormedo" },
  delay: { minutes: 5 },
  maxAttempts: 5,
});

console.log(request.id, request.status);
```

Use `rawBody` when bytes must be sent unchanged. Headers supplied in `headers`
are sent to the destination. Stormedo never forwards the project API key.

```ts
await stormedo.send("https://example.com/events", {
  rawBody: new TextEncoder().encode("event=created"),
  contentType: "application/x-www-form-urlencoded",
  headers: { Authorization: "Bearer destination-token" },
});
```

Batch submissions and request lifecycle operations use the same client:

```ts
const requests = await stormedo.sendBatch([
  { url: "https://example.com/first", body: { sequence: 1 } },
  {
    url: "https://example.com/second",
    body: { sequence: 2 },
    delay: { hours: 1 },
  },
]);

const detail = await stormedo.getRequest(requests[0].id);
await stormedo.cancelRequest(detail.id);
await stormedo.replayRequest(detail.id);
```

`delay` and `timeout` accept duration objects with `days`, `hours`, `minutes`,
and `seconds`. `deliverAt` accepts a `Date`.

Request history supports filtering and cursor pagination. Attempt history can
also be loaded independently from request detail:

```ts
const page = await stormedo.listRequests({
  status: "failed",
  method: "POST",
  limit: 25,
});

const attempts = await stormedo.listRequestAttempts(page.items[0].id);
```

Create a recurring schedule with cron or fixed-interval timing:

```ts
import { cronTiming, intervalTiming } from "@stormedo/sdk";

const schedule = await stormedo.createSchedule({
  name: "sync-inventory",
  timing: cronTiming("0 */6 * * *", "Asia/Kolkata"),
  url: "https://example.com/inventory/sync",
  method: "PUT",
  body: { fullSync: true },
  timeout: { minutes: 2 },
  maxAttempts: 4,
});

const schedules = await stormedo.listSchedules();
const definition = await stormedo.getSchedule(schedule.id);

await stormedo.updateSchedule(definition.id, {
  name: "sync-inventory-every-four-hours",
  timing: intervalTiming({ hours: 4 }),
});

await stormedo.pauseSchedule(schedule.id);
await stormedo.resumeSchedule(schedule.id);
await stormedo.deleteSchedule(schedule.id);
```

`cronTiming` accepts a five-field cron expression and an IANA timezone.
`intervalTiming` accepts `days`, `hours`, and `minutes`; the combined duration
must be a whole number of minutes from one minute through 30 days. Pass a future
`Date` as `startsAt` to choose the first run time.

Schedule `method` and `timeout` follow the same rules as `send`. `method`
defaults to `POST`. `timeout` is the per-attempt timeout as a duration object
from 1 second through 5 minutes and defaults to 50 seconds. Schedule responses
include `method` and `timeoutSeconds`. `updateSchedule` with `request` replaces
the whole request definition, so an omitted `method` or `timeout` resets to its
default.

## Configure delivery verification

Create one verifier with the project ID and reuse it across requests:

```ts
import { DeliveryVerifier } from "@stormedo/sdk";

const verifier = new DeliveryVerifier(process.env.STORMEDO_PROJECT_ID!);
```

## Authenticate a delivery without checking its body

Use `authenticateDelivery` when the platform cannot provide the raw body. This
authenticates Stormedo and the request context but does not prove payload
integrity.

```ts
const delivery = await verifier.authenticateDelivery({
  signature,
  requestId,
  expectedUrl: "https://example.com/webhooks/stormedo",
  method: "POST",
});

delivery.payloadIntegrity; // "unchecked"
```

## Verify a delivery and its exact body

Use `verifyDelivery` when the receiver can capture the exact raw bytes before a
JSON or form parser changes them:

```ts
const delivery = await verifier.verifyDelivery({
  signature,
  requestId,
  expectedUrl: "https://example.com/webhooks/stormedo",
  method: "POST",
  rawBody,
});

delivery.payloadIntegrity; // "verified"
```

## Receiver responsibilities

- Reject missing or duplicated `Stormedo-Signature` and
  `Stormedo-Request-Id` headers before calling the core verifier.
- Treat `Stormedo-Attempt` and `Stormedo-Max-Attempts` as unsigned hints.
  The signature does not cover them, so do not rely on them for security
  decisions.
- Supply the complete public destination URL from trusted configuration. Do not
  trust forwarded request headers unless the application has an explicit proxy
  trust boundary.
- Authenticate or verify at ingress while the delivery token is current.
- Parse the application body only after `verifyDelivery` succeeds when payload
  integrity is required.

## Errors

Stormedo API and network failures throw `StormedoError`. Use `code` for program
logic and `requestId` when contacting Stormedo support. A response that does not
match the expected shape throws `StormedoError` with code `invalid_response`.

New values may appear in enum fields such as `status`, `method`, and
`retry.reason`. Their types list the known values, but handle unknown values,
for example with a `default` branch.
A schedule timing type that this SDK version does not know is returned as
`{ type: "unknown", rawType }`.

Verification failures throw `DeliveryVerificationError`. Use its `code` to
handle the failure.
