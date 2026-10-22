# SDK agent instructions

- Keep changes simple and read the relevant `docs/` file before changing a
  contract or release process.
- Use `bun add` for JavaScript dependencies and `uv add` for Python dependencies.
- Add tests for meaningful security, reliability, protocol, or data-integrity
  behavior. Do not add tests for copy, layout, or trivial configuration changes.
- Run the smallest relevant existing check during development. Before release,
  run the distribution checks in `docs/02-development-and-packaging.md`.
- Keep this repository independent of the application checkout. Shared signing
  fixtures live under `fixtures/`.
- Use Stormedo project attribution and `dev@stormedo.com` for new SDK commits.
  Inspect archives and metadata for personal details before publication.
- Do not use em dashes.
