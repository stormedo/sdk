# Stormedo CLI

Set up a Stormedo project in a server application. This release candidate uses one Rust executable for the standalone CLI and the optional npm launcher. Git is required. The standalone executable does not require Node.js, npm or a Rust toolchain.

## Try the release candidate

From the Git directory of your server application, run the pinned version with Node.js 18 or newer.

```sh
npx -y @stormedo/cli@0.1.0-rc.1 init
```

Without Node.js, download `install.sh` for Linux or macOS, or `install.ps1` for Windows, from the [0.1.0-rc.1 release](https://github.com/stormedo/sdk/releases/tag/cli-v0.1.0-rc.1). Review the script before running it. It checks the binary's SHA-256 digest and installs under `~/.local/bin`. Use the path printed by the installer to run `init` in the server application.

## Try a local build

Run `cargo build --locked --release` in this directory with Rust 1.89 or newer. From the server application's Git directory, run `/absolute/path/to/cli/target/release/stormedo init`. The CLI uses the Stormedo API. An owner or admin must approve setup. Do not use a production account for automated tests.

## Commands

- `stormedo init` checks for an existing `STORMEDO_TOKEN`, then requests approval if none is configured. A workspace owner or admin can approve one project in the browser. Read the JSON result for SDK integration instructions.
- `stormedo init --device` works when the terminal cannot open your browser. Visit the displayed Stormedo address, compare the code and confirm the project. Only approve requests you started yourself.
- `stormedo check` verifies the configured key with a read-only request. It does not print request history.
- `stormedo test --confirm` uses one request from your project allowance. It delivers a fixed sample to Stormedo's own ping endpoint and checks the resulting request for up to 30 seconds. A timeout can mean delivery is still pending. Check the reported ID in the dashboard before sending another test.

## Configuration and recovery

Run from the server application's directory. An environment variable takes precedence. For new keys, use an untracked, Git-ignored `.env` file or `.env.local` for Next.js. Use `--env-path .env.local` or `--env-path .env` to choose explicitly. Configure the server to load the chosen file. If you use a secret manager, set the environment variable through it instead. Keep credentials out of browser bundles, version control, logs and chat. Any program with access to the local file can read the key.

A setup approval expires within ten minutes. The resulting project key remains usable until separately revoked under [API keys](https://app.stormedo.com/dashboard/api-keys). Setup never reveals an existing key. If the connection drops during creation, check the named key in the dashboard. Recover it directly into server configuration or revoke it. The CLI keeps the operation ID and project directory under `~/.stormedo` during provisioning. If you have confirmed there is no remaining key for that operation, run `stormedo init --reconciled` to request new approval. Never paste a credential into an agent conversation.

## Development and distribution

Run these commands in this directory. Node and npm are only needed for packaging.

```sh
cargo fmt --check
cargo clippy --locked --all-targets -- -D warnings
cargo nextest run --locked
cargo build --locked --release
npm run verify-package
```

The last command packages the host executable, verifies the contents of the archive after offline installation in a temporary consumer and checks the launcher version. The source manifest and this host-only package are private. Use the local files in `artifacts/local/` for testing only.

For a release, build and test the same tagged source on each target. Collect the reviewed binaries in `artifacts/native/` with these names.

- `stormedo-linux-x64` and `stormedo-linux-arm64`
- `stormedo-darwin-x64` and `stormedo-darwin-arm64`
- `stormedo-win32-x64.exe` and `stormedo-win32-arm64.exe`

Run `npm run pack-release` on Linux with the full set. It stages one npm archive containing the native executables, versioned installers with embedded SHA-256 digests and a checksum manifest in `artifacts/release/`. The npm launcher selects the bundled executable without downloading code at runtime. Test the finished archive and installers on each target before release. Release only approved artifacts, including any required platform signatures, and resolve antivirus detections before distributing a build.

The installer templates in `scripts/` require packaging. Only the generated installers and matching native assets belong on the GitHub release at `cli-v<version>`. They install under the user's local bin directory and refuse to replace an existing file. The [CLI release guide](https://github.com/stormedo/sdk/blob/main/docs/03-releasing.md#cli-releases) covers the separate publication step and npm setup. Release candidates use `next`. No SDK release tag publishes the CLI.
