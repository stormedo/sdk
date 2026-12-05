# Releasing the SDKs

The SDKs use MIT licensing and independent versions. Their source and release
workflows live in the private repository <https://github.com/stormedo/sdk>.
Run commands in this guide from that repository, not the application root.
SDK CI builds and checks installed distributions. Separate tag-triggered
workflows publish the tested artifacts through registry trusted publishing.
Upload jobs stay disabled until the corresponding repository variable is set
after registry setup.

## Repository and public identity

The application checks out this repository as its `sdks/` submodule. SDK
commits and pushes happen here. After pushing an SDK commit, stage `sdks`
in the application repository to record its new revision there. Fresh
application checkouts skip this submodule by default because application
builds and deployments do not need it. When working on SDKs or running the
local receiver example checks, fetch it from the application root with:

```bash
git submodule update --init --checkout sdks
```

The explicit `--checkout` overrides the application's `update = none` setting.
Standalone SDK checkouts and their CI and release workflows are unaffected.

The SDK repository uses local Git identity `Stormedo <dev@stormedo.com>`.
Set it for each new checkout using the commands in the root README.
Keep brand commit attribution, package metadata, registry profiles, and
repository links consistent. Inspect actual package archives for personal
names, addresses, local paths, and links before uploading. Use accurate
project attribution in licenses and preserve third-party notices.

Keep GitHub organization membership private and this repository private.
PyPI attestations identify `stormedo/sdk`, including its publishing commit
and workflow, in public release metadata. Private source does not make the
repository's address private. Review history and account activity before
making this repository public.

## Release checks

For each release:

1. Update the affected package version and move its changelog entries into a
   versioned section. For Python, run `uv lock` after changing the version.
2. Merge the change after SDK CI passes. Keep the backend-generated signing
   fixtures passing in both languages when the delivery protocol changes.
3. Run `bun run verify-package` in `javascript` or
   `uv run --locked python scripts/verify_package.py` in `python`.
   These commands build and test the actual distributions outside the source
   checkout. They leave verified files in JavaScript `artifacts/` and Python
   `dist/`. Each directory contains `SHA256SUMS` for its verified archives.
4. For the first release, verify one real signed delivery through each SDK
   using a controlled project and receiver. Local fixtures do not replace
   this service integration check.
5. Create and push only the intended annotated tag on the reviewed SDK `main`
   commit: `sdk-js-v<version>` or `sdk-python-v<version>`. Release workflows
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

Use the brand account `stormedo-publisher` on both npm and PyPI. It must own
or have the required publishing access to npm's `@stormedo` scope and PyPI's
`stormedo` project. Keep personal accounts out of public package-maintainer
access and verify the logged-in account before the first npm upload.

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
The private source repository requires `--provenance=false` for npm; revisit
that flag if the SDK source becomes public. The PyPA action generates Python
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
