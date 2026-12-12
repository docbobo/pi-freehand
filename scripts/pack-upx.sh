#!/usr/bin/env bash
# Compress a signed Piglet Binary with UPX and re-sign the packed bytes.
#
# The Piglet signature is a trailer over the executable bytes, so it has to be
# applied after UPX: packing first makes UPX drop the stale signature overlay,
# and signing first covers bytes UPX is about to replace. This script reads the
# manifest from the signed original, strips that now-stale block, packs the
# executable, signs the packed file with the same key, and verifies the result.
#
# Usage: scripts/pack-upx.sh <signed-binary> [output] [key]
#
# Defaults: output = input (replaced atomically), key = $PIGLET_KEY or
# ~/.pig/freehand.key, PIG_SOURCE_ROOT = /home/admin/src/PiG, UPX_BIN = upx.
# The original must be signed, so build it with `pig piglet build --sign-key`.
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd -P)"
input="${1:-}"
output="${2:-$input}"
key="${3:-${PIGLET_KEY:-$HOME/.pig/freehand.key}}"
pig_source_root="${PIG_SOURCE_ROOT:-/home/admin/src/PiG}"
upx="${UPX_BIN:-${UPX:-upx}}"
# UPX itself reads a UPX environment variable as an option string; do not
# pass ours through to the packer.
unset UPX
pig="${PIG:-pig}"
go="${GO:-go}"

if [ -z "$input" ] || [ ! -f "$input" ]; then
  echo "usage: scripts/pack-upx.sh <signed-binary> [output] [key]" >&2
  exit 2
fi
test -f "$key" || { echo "no signing key at $key; build with --sign-key" >&2; exit 1; }
test -d "$pig_source_root/coding/piglet/signature" || {
  echo "no PiG checkout at $pig_source_root; set PIG_SOURCE_ROOT" >&2
  exit 1
}
command -v "$upx" >/dev/null || { echo "no UPX at $upx; set UPX_BIN" >&2; exit 1; }

go_version="$(sed -n 's/^go //p' "$pig_source_root/go.mod" | head -n 1)"
go_version="${go_version:-1.27.0}"

outdir="$(cd "$(dirname "$output")" && pwd -P)"
tmp="$(mktemp -d "$outdir/.pack-upx.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT INT TERM HUP

# Build the small re-signer against the same PiG checkout the build used.
cp "$root/scripts/upx-sign/main.go" "$tmp/main.go"
cat > "$tmp/go.mod" <<GOMOD
module upx-sign

go ${go_version}

require github.com/MichaelKinsy/PiG v0.0.0

replace github.com/MichaelKinsy/PiG => $pig_source_root
GOMOD
(cd "$tmp" && GOWORK=off GOFLAGS=-mod=mod GOTOOLCHAIN=local "$go" build -o upx-sign .)

# UPX copies a signed binary's stale signature as an overlay by default. Strip
# it: it describes the unpacked bytes, and the new block goes at EOF.
"$upx" --lzma --overlay=strip -9 -o "$tmp/packed" "$input" >/dev/null
"$tmp/upx-sign" "$input" "$tmp/packed" "$key"
"$pig" piglet verify "$tmp/packed" >/dev/null

before=$(wc -c < "$input")
chmod 0755 "$tmp/packed"
mv -f "$tmp/packed" "$output"
after=$(wc -c < "$output")
echo "$input: $before -> $after bytes ($((after * 100 / before))%)"
shasum=$(sha256sum "$output" | cut -d' ' -f1)
echo "sha256:$shasum"
