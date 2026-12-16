# Releasing the SDKs

The SDKs use MIT licensing and independent versions. Their source and release
workflows live in <https://github.com/stormedo/sdk>. Run commands in this
guide from the repository root.
SDK CI builds and checks installed distributions. Separate tag-triggered
workflows publish the tested JavaScript and Python artifacts through registry
trusted publishing. Upload jobs stay disabled until the corresponding
repository variable is set after registry setup. The Go module has no upload:
pushing its tag publishes it, so read [Go releases](#go-releases) before
tagging one.

## Repository

Source, CI and release workflows live in this repository. Maintainer commits
use the project identity `Stormedo <dev@stormedo.com>`. Set it in each new
checkout:

```bash
git config --local user.name Stormedo
git config --local user.email dev@stormedo.com
```

Keep package metadata, registry profiles and repository links consistent.
Inspect the actual package archives before uploading, and preserve
third-party notices. npm provenance and PyPI attestations identify this
repository, the publishing commit and the workflow in public release
metadata.

## Release checks

For each release:

1. Update the affected package version and move its changelog entries into a
   versioned section. For Python, run `uv lock` after changing the version.
2. Merge the change after SDK CI passes. Keep the backend-generated signing
   fixtures passing in every language when the delivery protocol changes.
3. Run `bun run verify-package` in `javascript` or
   `uv run --locked python scripts/verify_package.py` in `python`.
   These commands build and test the actual distributions outside the source
   checkout. They leave verified files in JavaScript `artifacts/` and Python
   `dist/`. Each directory contains `SHA256SUMS` for its verified archives.
4. For the first release, verify one real signed delivery through each SDK
   using a controlled project and receiver. Local fixtures do not replace
   this service integration check.
5. Create and push only the intended annotated tag on the reviewed SDK `main`
   commit: `sdk-js-v<version>` or `sdk-python-v<version>`. Go releases use
   `go/v<version>` and follow [Go releases](#go-releases) instead. Release workflows
   check the tag against package metadata and require the commit to be on
   `main`. They rerun SDK CI, verify downloaded artifact checksums, and
   publish only the exact verified distribution for the selected version.
   JavaScript prereleases use npm's `next` tag; stable versions use `latest`.
   A stable publish does not move `next`, so afterward run
   `npm dist-tag add @stormedo/sdk@VERSION next` as `stormedo-publisher` to
   keep `next` from installing an older prerelease.
   Python prereleases use the appropriate PEP 440 version. Avoid wildcard
   uploads that could include an older local build.
6. Install the registry version in a fresh consumer and verify its imports
   and version. Record the source commit, artifact checksum, and release notes.

## Registry setup

Use the `stormedo-publisher` account on both npm and PyPI. It must own
or have the required publishing access to npm's `@stormedo` scope and PyPI's
`stormedo` project. Verify the logged-in account before any manual npm
upload.

Configure trusted publishing with these exact values:

| Field | npm | PyPI |
| --- | --- | --- |
| Package or project | `@stormedo/sdk` | `stormedo` |
| GitHub owner | `stormedo` | `stormedo` |
| Repository | `sdk` | `sdk` |
| Workflow filename | `sdk-javascript-release.yml` | `sdk-python-release.yml` |
| Environment | Leave blank | Leave blank |

The workflows do not use GitHub environments. npm trust must permit direct
`npm publish`; stage-only permission does not authorize the release workflow.
npm publishes with provenance, which links each version to this repository
and the workflow run that built it. The PyPA action generates Python
attestations.

Create the npm trusted publisher when the next version is ready. Its first
successful automated publish must complete within two days of creation or
the configuration expires. If it expires, delete it and create it again
before publishing. Saving the configuration does not validate it; the first
successful publish does.

Add publishing controls under `stormedo/sdk` Settings, Secrets and variables,
Actions, Variables. These are repository variables, not secrets. Keep both
unset or `false` while preparing the first release. No release workflow uses
a persistent registry token.

## First npm release

1. Keep `SDK_NPM_PUBLISH_ENABLED` unset or `false`.
2. Complete the release checks, push the JavaScript version tag, and wait for
   the `Release JavaScript SDK` run to pass. Its publish job is skipped.
3. Download the `sdk-javascript-<commit>` artifact from that run and extract
   its ZIP. Check `SHA256SUMS` with `sha256sum --check --strict SHA256SUMS`.
4. Enable two-factor authentication on `stormedo-publisher`, then run
   `npm login --auth-type=web`. Confirm `npm whoami` reports
   `stormedo-publisher`. The manual upload requires account 2FA.
5. Publish only the verified tarball with `npm publish ./stormedo-sdk-VERSION.tgz
   --access public --tag next --provenance=false`, replacing `VERSION` with
   the actual prerelease version. This step makes the package public.
6. When the next version is ready, add the trusted publisher from the table
   above in the package's settings and allow direct `npm publish`.
7. Set `SDK_NPM_PUBLISH_ENABLED=true` in the SDK repository for later versions.
   Do not rerun the upload for the version already published manually.
8. Push the next version's tag and complete its automated publish within
   two days of creating the npm trusted publisher. Confirm both the upload
   and registry installation check pass.

## First Python release

1. Sign into PyPI as `stormedo-publisher` and open
   <https://pypi.org/manage/account/publishing/>.
2. Configure a pending trusted publisher for `stormedo` using the table above.
   A pending publisher does not reserve the project name. Confirm project
   ownership or availability before upload.
3. Complete the release checks and set `SDK_PYPI_PUBLISH_ENABLED=true` in the
   SDK repository.
4. Push the matching Python version tag and wait for the complete
   `Release Python SDK` run, including the registry installation check.

A missing or false variable leaves the workflow's build and checks active and
skips only the upload. See the
[npm trusted-publishing instructions](https://docs.npmjs.com/trusted-publishers/)
and [PyPI pending-publisher instructions](https://docs.pypi.org/trusted-publishers/creating-a-project-through-oidc/).

## Subsequent releases and recovery

Both release workflows serialize uploads per package and perform a
registry-installation smoke check afterward. Run release checks, push the
matching version tag, and let its workflow publish the verified package.
Registry verification runs in a separate job for each language and retries
installation while the registry makes the upload available. It can also run
without uploading through `Verify JavaScript SDK release` or
`Verify Python SDK release` in Actions, using the published version as input:

```bash
gh workflow run sdk-javascript-verify.yml --repo stormedo/sdk --ref main -f version=VERSION
gh workflow run sdk-python-verify.yml --repo stormedo/sdk --ref main -f version=VERSION
```

If publication succeeds but that smoke check fails, verify the existing
registry version before retrying anything. Rerun only the verification job or
use the matching verification workflow above. Older tags combine upload and
verification in one job; use the separate verification workflows to recover
those releases if their upload succeeded. A rerun must not attempt to upload
the same version again.

Never reuse a published version. For a bad release, publish a corrected
version, document the impact, and deprecate or yank the affected version when
appropriate.

## Go releases

The Go module has no registry account, upload or publish switch. A version
exists as soon as its tag is on GitHub: the first request through
`proxy.golang.org` caches the tagged `go/` directory, and `sum.golang.org`
records its hash permanently. Anyone can make that request, so treat the tag
push itself as the publish.

Go tags are `go/v<version>`, such as `go/v0.1.0-rc.1` or `go/v0.1.0`. The
`go/` prefix is required by the go command for a module in a subdirectory, so
they do not follow the `sdk-<lang>-v*` pattern. The tag ruleset protects
`refs/tags/go/v*` against deletion and moves.

Release a Go version:

1. Set `Version` in `go/version.go` to the exact version, prerelease suffix
   included, and rename the `Unreleased` heading in `go/CHANGELOG.md` to it.
   Merge after SDK CI passes. Everything must already pass on `main`: the
   workflow below cannot stop a published version.
2. For the first release, verify one real signed delivery through the Go SDK
   with a controlled project and receiver, as for the other languages.
3. Create and push one annotated tag on the reviewed `main` commit:
   `git tag -a go/v<version> -m "Go SDK <version>"`.
4. The `Release Go SDK` workflow (`sdk-go-release.yml`) then checks that the
   tagged commit is on `main` and that the tag equals `go/v` plus `Version`,
   reruns SDK CI, and runs `Verify Go SDK release`. That job requests the
   version through `proxy.golang.org` until it is served, with checksums
   checked against `sum.golang.org`, then builds a fresh consumer module that
   imports `stormedo "github.com/stormedo/sdk/go"` at that version, passes
   `go vet`, and prints the expected `stormedo.Version`.
5. pkg.go.dev lists the version after the proxy has fetched it; it can take a
   few minutes to appear.

Prerelease versions such as `0.1.0-rc.1` are never chosen by `@latest` while
a stable version exists. After the release candidate is approved, set
`Version` to `0.1.0` in its own commit and repeat the steps.

Recovery is different from npm and PyPI:

- Never move, delete or re-push a `go/` tag, even if the release workflow
  fails. The checksum database keeps the first copy it saw, so a changed tag
  breaks every user with a checksum mismatch.
- If only verification failed, for example because the proxy was slow, rerun
  `Verify Go SDK release` with the version:

  ```bash
  gh workflow run sdk-go-verify.yml --repo stormedo/sdk --ref main -f version=VERSION
  ```

- If the release itself is bad, publish a new patch version whose `go/go.mod`
  adds a `retract` directive for the bad version with a short reason, such as
  `retract v0.1.1 // Sends an empty body for raw sends.` The go command then
  skips the retracted version and warns users who already depend on it.
- From `v2` onward the module path must end in `/v2`. That only matters after
  a `v1` release and a breaking change.

## Rust releases

Use `sdk-rust-v<version>` on a reviewed main commit. The version must
match `rust/Cargo.toml`. Update the lockfile, run the Rust distribution
checks and inspect the crate contents before tagging. Keep
`SDK_CRATES_IO_PUBLISH_ENABLED` disabled for the first release.

For a new crate, verify the name is available and publish the reviewed
version from `rust/` with `cargo publish --locked` using a short-lived
token from the stormedo-team crates.io account. Verify the owner and
published contents before announcing availability. Never use a personal
registry account.

For subsequent releases, configure crates.io trusted publishing for
`stormedo/sdk` and `sdk-rust-release.yml`. Enable the repository variable
`SDK_CRATES_IO_PUBLISH_ENABLED` with value `true` only after configuring
trust. The workflow checks tag and ancestry, reruns SDK CI, performs a
dry run, and obtains a short-lived publishing token through GitHub OIDC.
Confirm the published version builds in a fresh application.

## CLI releases

Branch and tag pushes only build and test the CLI. Manually starting
**Release CLI** publishes the reviewed GitHub release. Publishing to npm
is optional for each run. No repository variables are required for the CLI.

1. Match the versions in `cli/Cargo.toml`, `cli/Cargo.lock` and
   `cli/package.json`. Prepare the changelog and merge after CLI CI passes.
   Push the annotated `cli-v<version>` tag on the reviewed commit on main.
2. Wait for **CLI CI** on the tag. It tests the Rust code on Linux, builds
   six native executables, scans both Windows builds with Microsoft Defender
   and installs the same npm archive and generated installer on each platform.
   Installers use local copies of the exact assets during CI. Missing Defender
   on a tag, a detection or a failed installer check blocks release.
3. Download the tag run's `cli-release-<commit>` artifact within 14 days.
   Extract it and run `sha256sum --check --strict SHA256SUMS`, then
   `sha256sum SHA256SUMS`. Compare the latter with the run summary. Inspect
   the npm archive and check both Windows hashes against the scan summaries.
   Resolve outstanding antivirus findings on those exact files before release.
   A clean result from one scanner cannot clear another scanner's detection.
4. Dispatch **Release CLI** from `main` with the successful tag run ID and the
   reviewed SHA-256 of `SHA256SUMS`. Run
   `gh workflow run cli-release.yml --ref main -f run_id=RUN_ID -f manifest_sha256=DIGEST`
   with the maintainer account, or use the Actions page. The run ID selects
   the tag and artifact. The workflow verifies the tag still points to the
   tested commit on main and checks the package version in that commit.
   It publishes those exact assets without rebuilding. CLI releases leave
   the repository's default GitHub release alone.
5. For the first npm release leave **Also publish to npm** unchecked. Follow the
   [first npm release](#first-npm-release) account and 2FA checks. From the
   verified artifact directory, run
   `npm publish ./stormedo-cli-0.1.0-rc.1.tgz --access public --tag next --provenance=false`.
   Check `npx -y @stormedo/cli@0.1.0-rc.1 --version` in a fresh directory.
   Substitute the actual version for a different release candidate.
6. For subsequent versions configure npm trusted publishing on
   `@stormedo/cli` for `stormedo/sdk`, workflow `cli-release.yml`, no
   environment, direct publish permission. Select **Also publish to npm**
   or add `-f publish_npm=true` to the command. The workflow publishes the
   verified tarball with provenance after the GitHub release and checks a
   fresh npm install. Prereleases use `next` and stable versions use `latest`.
   The `verify` job tries the exact version immediately and retries failed
   installs every 30 seconds for up to 20 minutes while npm processes the upload.
   If verification alone fails, rerun only that job. Never republish an
   existing version or move a published tag.
