# Stormedo SDKs

Stormedo SDKs provide language-native APIs for sending durable HTTP requests
through Stormedo and receiving signed deliveries securely.

This is the standalone SDK repository at <https://github.com/stormedo/sdk>.
It can also be checked out as the `sdks/` submodule of the private application
repository. Commit and push SDK changes from this directory; the application
repository records only the SDK commit it uses.

For each new SDK checkout, set its local commit identity before committing:

```bash
git config --local user.name Stormedo
git config --local user.email dev@stormedo.com
```

Run these commands inside the SDK directory. Local Git settings are not
copied when cloning a repository. Authentication for pushes is separate from
the author and committer recorded in Git history.

Each language SDK exposes the same core Stormedo concepts using idiomatic
language types. Framework integrations remain thin examples built on the core
language SDK instead of separate packages.

## Sending requests

Sender APIs let applications submit HTTP requests to Stormedo for durable
delivery. They handle Stormedo API authentication and represent request and
delivery options using language-native types.

## Receiver contract

Receiver APIs expose two distinct operations:

- `authenticateDelivery` authenticates the sender and request context without
  inspecting the body. It returns `payloadIntegrity: "unchecked"`.
- `verifyDelivery` also verifies the SHA-256 digest of the exact raw body bytes.
  It returns `payloadIntegrity: "verified"`.

Neither operation provides durable request-ID idempotency. Applications must
commit the validated request ID atomically with their business side effect.

## Trust boundary

Applications create and reuse a verifier with their project ID. The production
issuer and project JWKS URL are derived automatically, with direct overrides
available for local or self-hosted deployments. Each verification call also
receives the expected public destination URL and HTTP method from trusted
application configuration. JWKS caches are shared by trusted URL across
compatible verifier instances, with asynchronous caches scoped to their event
loop.

The SDK resolves signing keys only from the configured project JWKS. It never
trusts a token-selected key location, parses application payloads, performs
business side effects, or supplies an in-memory substitute for durable
idempotency.

## Package organization

Each language lives in its own directory with its own package manifest,
documentation, tests, and release lifecycle. Shared protocol fixtures belong
under `fixtures/` and must be consumed by every language implementation.

Maintainer documentation for SDK architecture, contracts, development, and
packaging lives under `docs/`.
