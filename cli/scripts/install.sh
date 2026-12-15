#!/bin/sh
set -eu
umask 077
case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) echo "Use the Windows installer or manual setup." >&2; exit 1 ;;
esac
case "$(uname -m)" in
    x86_64|amd64) arch=x64 ;;
    arm64|aarch64) arch=arm64 ;;
    *) echo "Unsupported CPU. Use manual setup." >&2; exit 1 ;;
esac
name="stormedo-$os-$arch"
base='https://github.com/stormedo/sdk/releases/download/cli-v@VERSION@'
dest="$HOME/.local/bin"
mkdir -p "$dest"
tmp=$(mktemp -d "$dest/.stormedo.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
curl --proto '=https' --proto-redir '=https' -fsSL "$base/$name" -o "$tmp/$name"
expected=$(awk -v name="$name" '$2 == name {print $1}' <<'SUMS'
@SHA256SUMS@
SUMS
)
if command -v sha256sum >/dev/null 2>&1; then
    hash=$(sha256sum < "$tmp/$name")
else
    hash=$(shasum -a 256 < "$tmp/$name")
fi
if [ -z "$expected" ] || [ "${hash%% *}" != "$expected" ]; then
    echo "Stormedo checksum mismatch. Installation stopped." >&2
    exit 1
fi
chmod 700 "$tmp/$name"
if [ -e "$dest/stormedo" ] || [ -L "$dest/stormedo" ] || ! ln "$tmp/$name" "$dest/stormedo"; then
    echo "Cannot install without replacing an existing file. Check ~/.local/bin/stormedo." >&2
    exit 1
fi
echo "Installed. Run \"$dest/stormedo\" init in your server application."
