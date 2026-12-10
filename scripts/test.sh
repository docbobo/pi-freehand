#!/usr/bin/env bash
# Run Go tests for every extension that has tests, against the SDK staged by
# the running pig. The throwaway go.work is outside the checkout, so neither
# go.work nor go.sum is written into the modules.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd -P)"
SDK="${PIG_SDK_DIR:-$(pig reload --sdk-path)}"
GO="${GO:-go}"

mapfile -t MODS < <(find "$ROOT/.pig/extensions" -maxdepth 2 -name '*_test.go' -printf '%h\n' | sort -u)
if [ ${#MODS[@]} -eq 0 ]; then
  echo "no extension tests found" >&2
  exit 0
fi

W="$(mktemp -d)"
trap 'rm -rf "$W"' EXIT INT TERM HUP
(cd "$W" && GOTOOLCHAIN=local "$GO" work init "${MODS[@]}" "$SDK")

for M in "${MODS[@]}"; do
  echo "== $(basename "$M")"
  (cd "$M" && GOWORK="$W/go.work" GOTOOLCHAIN=local "$GO" test ./...)
done
