#!/bin/bash
set -euo pipefail
export assets
assets=$(cd "$1" && pwd)
export version
version=$(node -p "require('./package.json').version")
sandbox=$(mktemp -d)
trap 'rm -rf "$sandbox"' EXIT
export HOME="$sandbox" PATH="$sandbox:$PATH"
cat > "$sandbox/curl" <<'CURL'
#!/bin/sh
set -eu
name=${6##*/}
test "$6" = "https://github.com/stormedo/sdk/releases/download/cli-v$version/$name"
test "$7" = -o
cp "$assets/$name" "$8"
if [ -n "${corrupt:-}" ]; then printf 'corrupt' >> "$8"; fi
CURL
chmod +x "$sandbox/curl"
dest="$HOME/.local/bin/stormedo"
if corrupt=1 sh "$assets/install.sh" >"$sandbox/log" 2>&1; then exit 1; fi
grep -F 'checksum mismatch' "$sandbox/log"
test ! -e "$dest"
sh "$assets/install.sh"
test "$("$dest" --version)" = "stormedo $version"
printf 'existing' > "$dest"
if sh "$assets/install.sh" >"$sandbox/log" 2>&1; then exit 1; fi
grep -F 'existing file' "$sandbox/log"
test "$(cat "$dest")" = existing
