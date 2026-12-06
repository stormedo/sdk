# SDK Maintainer Docs

These documents explain how the Stormedo SDKs are structured and how their
public contracts stay consistent across languages. Consumer usage belongs in
each package README and in the public documentation at
<https://stormedo.com/docs/>.

Read them in this order:

1. `01-architecture-and-contracts.md`
2. `02-development-and-packaging.md`
3. `03-releasing.md`

## Document map

- `01-architecture-and-contracts.md`
  - Package boundaries and cross-language API rules.
  - Sending, delivery verification, JWKS caching, and framework adapters.
- `02-development-and-packaging.md`
  - Supported runtimes, dependency management, focused verification, and
    package builds.
- `03-releasing.md`
  - Version tags, distribution checks, publishing workflows, registry setup
    still needed before enabling uploads, and Go module releases.

The backend API and delivery-signing protocol remain defined in the Stormedo
backend. Keep these SDK documents focused on how language packages
expose and implement those contracts without copying the full backend API
documentation.
