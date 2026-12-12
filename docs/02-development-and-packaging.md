# SDK Development and Packaging

## JavaScript and TypeScript

Run the commands in this guide from the root of the SDK repository.

The JavaScript package lives under `javascript/`, targets Node.js 22 or
newer, and publishes as `@stormedo/sdk`.

Use Bun for dependency management:

```bash
cd javascript
bun add <package>
```

Available package checks are:

```bash
bun run check
bun run test
bun run build
```

The TypeScript source under `src/` compiles into `dist/`. The published package
contains the compiled output and package README. Do not hand-edit generated
files in `dist/`.

`npm pack` runs a clean build through `prepack`. The archive includes the MIT
license and TypeScript sources used by its source and declaration maps.
Run `bun run verify-package` to pack, inspect the contents, install the tarball
in a temporary consumer, compile a TypeScript consumer, and run the SDK tests
against the installed public exports. The verified tarball is in `artifacts/`.

## Python

The Python package lives under `python/`, supports Python 3.10 and newer,
and publishes as `stormedo`.

Use uv for environments, dependencies, locking, and builds:

```bash
cd python
uv add <package>
uv sync --locked
uv run pytest
uv build
```

Runtime code lives under `src/stormedo/`. Public symbols are exported from the
package `__init__.py`, and `py.typed` marks the installed package as typed.

Run `uv run --locked python scripts/verify_package.py` to build the source
distribution and wheel, inspect the wheel's license and typing metadata, and
run the tests against an isolated wheel installation. Verified distributions
are copied to `dist/`. All four packages use the MIT license.

## Go

The Go module lives under `go/`, supports Go 1.26 and newer, and is published
as `github.com/stormedo/sdk/go` by `go/v*` tags. Its package name is
`stormedo`; since the import path ends in `go`, which is a keyword, examples
always import it as `stormedo "github.com/stormedo/sdk/go"`.

The module uses only the standard library, in code and in tests, so `go.mod`
has no `require` block. Do not add a dependency or a `tool` directive; lint and
vulnerability tools run with `go run tool@version` instead. Run the checks from
`go/`:

```bash
test -z "$(gofmt -l .)"
go mod tidy -diff
go vet ./...
go test -race -count=1 ./...
go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...
go run golang.org/x/vuln/cmd/govulncheck@v1.10.0 ./...
```

There is no build artifact. The module proxy serves the `go/` directory of the
tagged commit as the module zip, so the `LICENSE`, `README.md` and
`CHANGELOG.md` inside `go/` are what users and pkg.go.dev see. The zip does not
contain `../fixtures`; the fixture test skips when the file is missing.

## Change rules

- Keep the production constructor path small and use optional parameters only
  for advanced deployment configuration.
- Preserve the behavioral contract across languages while using idiomatic
  language APIs.
- Update the package README when public usage changes.
- Update the public documentation at <https://stormedo.com/docs/> when the
  user-facing contract changes.
- Add or update tests for security boundaries, retry and idempotency behavior,
  data mapping, caching, error contracts, and regressions with meaningful risk.
- Avoid tests that only mirror types, constants, formatting, or straightforward
  pass-through code.
- Use the smallest relevant check during development. Run wider checks when a
  package-level change makes them necessary.

## Package release checks

Before publishing a language package, confirm that its version, runtime
requirement, lockfile, README, public exports, build artifact, and package
contents agree. Build the package using its declared package manager and
inspect the resulting archive before upload.

The SDK CI workflow runs the distribution checks on Node 22, 24, and 26, and
Python 3.10 through 3.14, and the Go checks on Go 1.26 and 1.27, with
staticcheck and govulncheck on the newest Go only. Every SDK pull request and
push to `main` checks all four languages. Backend signing changes need a fixture update in this repository
and a passing SDK CI run before release. CI uploads verified artifacts
from Node 24 and Python 3.14. It does not upload packages to npm or PyPI, and nothing in CI publishes the Go
module; only a `go/v*` tag does.
Separate release workflows consume the same checks and upload the verified
archives when publishing is enabled. See `03-releasing.md` for setup.

## Shared protocol fixtures

All four test suites read `fixtures/delivery-signature-fixtures.json` from this
repository. The application backend generates the canonical public fixture.
When the signing contract changes, copy the regenerated fixture into this
repository without editing its contents, run the JavaScript and Python
distribution checks and the Go and Rust tests, and
commit the fixture update with the SDK changes. See `fixtures/README.md`.

## Rust

The crate in `rust/` targets Rust 1.88 and stable. Use `cargo add` for
dependencies and check in the resulting lockfile. Install cargo-nextest
and cargo-audit. Run the following from the SDK repository root.

```bash
cd rust
cargo fmt --check
cargo audit
for features in --all-features --no-default-features; do
    cargo clippy --locked --all-targets "$features" -- -D warnings
    cargo nextest run --locked "$features"
    cargo test --locked --doc "$features"
done
cargo package --locked
export CARGO_TARGET_DIR="$PWD/target"
crate="$PWD/target/package/stormedo-0.1.0"
cargo nextest run --locked --manifest-path "$crate/Cargo.toml"
scripts/check-consumer.sh "$crate"
```

Use the package directory for the version being checked. The script builds
fresh Rust 2021 and 2024 consumers with and without the default transport.
Without default features it also checks the dependency tree and exercises a
send and a public key fetch. The crate uses Tokio for loopback tests. The
shared signature vectors run in the checkout because they live outside the
published crate.
