#!/usr/bin/env bash
# Run the extension's Go tests against the SDK staged by the running pig.
# The throwaway go.work is outside the checkout, so neither go.work nor go.sum
# is written into the module.
set -euo pipefail

M="$(cd "$(dirname "$0")/.." && pwd -P)/.pig/extensions/freehand"
SDK="${PIG_SDK_DIR:-$(pig reload --sdk-path)}"
GO="${GO:-go}"

W="$(mktemp -d)"
trap 'rm -rf "$W"' EXIT INT TERM HUP
(cd "$W" && GOTOOLCHAIN=local "$GO" work init "$M" "$SDK")
cd "$M"
GOWORK="$W/go.work" GOTOOLCHAIN=local "$GO" test ./...
