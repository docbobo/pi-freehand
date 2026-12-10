#!/bin/sh
# Sync the sibling extensions, then build a signed Piglet Binary.
#
# usage: scripts/build.sh [piglet]        (default: freehand)
#
# Needs a PiG source checkout to compile against; this PiG build is not a
# tagged release. Defaults to /home/admin/src/PiG (clone v0.9.0 there).
set -eu
here=$(cd "$(dirname "$0")/.." && pwd)
piglet=${1:-freehand}
src=${PIG_SOURCE_ROOT:-/home/admin/src/PiG}
key=${PIGLET_KEY:-$HOME/.pig/freehand.key}
out=${PIGLET_OUT:-$here/pig-$piglet}
manifest="$here/$piglet.yaml"

if [ ! -f "$manifest" ]; then
  echo "no Piglet at $manifest" >&2
  echo "available: $(cd "$here" && ls *.yaml | sed 's/\.yaml$//' | tr '\n' ' ')" >&2
  exit 1
fi
if [ ! -d "$src" ]; then
  echo "no PiG checkout at $src; set PIG_SOURCE_ROOT" >&2
  exit 1
fi
if [ ! -f "$key" ]; then
  echo "no signing key at $key; run: pig piglet keygen $key" >&2
  exit 1
fi

"$here/scripts/sync-extensions.sh"

# pig piglet build refuses to overwrite an existing --out
rm -f "$out"

PIG_SOURCE_ROOT=$src pig piglet build "$manifest" \
  --format binary --out "$out" --sign-key "$key"

pig piglet verify "$out" --source "$manifest"

# Sidecar checksum: `sha256sum -c pig-<name>.sha256` re-checks the binary.
( cd "$(dirname "$out")" && sha256sum "$(basename "$out")" > "$(basename "$out").sha256" )
echo "checksum: $(cat "$out.sha256")"
echo "built $out"
