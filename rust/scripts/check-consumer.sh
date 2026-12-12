#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
consumer="$(mktemp -d)"
trap 'rm -rf "$consumer"' EXIT
export CARGO_TARGET_DIR="${CARGO_TARGET_DIR:-$PWD/target}"
crate="$(cd "${1:-$PWD}" && pwd)"
for edition in 2021 2024; do
    app="$consumer/app$edition"
    cargo new --quiet --vcs none --edition "$edition" --name consumer "$app"
    cp tests/consumer.rs "$app/src/main.rs"
    (
        cd "$app"
        cargo add --quiet --path "$crate" --no-default-features
        cargo add --quiet futures-lite@2
        cargo tree --edges normal --prefix none > "$consumer/deps"
        if grep -E '^(tokio|reqwest|rustls|native-tls) ' "$consumer/deps"; then
            echo "Unexpected runtime or HTTP dependency" >&2
            exit 1
        fi
        cargo run --quiet --locked
        cargo add --quiet --path "$crate" --default-features
        cargo tree --locked --edges normal -i reqwest > /dev/null
        cargo build --quiet --locked
    )
done
