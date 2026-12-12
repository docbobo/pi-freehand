#!/usr/bin/env bash
# Run the Go micro benchmarks of every extension that has tests, against the
# same SDK the tests use. Pass a -bench pattern through BENCH or the args.
#
#   scripts/bench.sh                     # every benchmark
#   scripts/bench.sh -bench CommandKind  # one family
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd -P)"
if [ -n "${PIG_SDK_DIR:-}" ]; then
  SDK="$PIG_SDK_DIR"
elif [ -n "${PIG_SOURCE_ROOT:-}" ] && [ -d "$PIG_SOURCE_ROOT/extensions/sdk" ]; then
  SDK="$PIG_SOURCE_ROOT/extensions/sdk"
else
  SDK="$(pig reload --sdk-path)"
fi
GO="${GO:-go}"

mapfile -t MODS < <(find "$ROOT/extensions" "$ROOT/vendor/extensions" -maxdepth 2 -name '*_test.go' -printf '%h\n' | sort -u)
if [ ${#MODS[@]} -eq 0 ]; then
  echo "no extension tests found" >&2
  exit 0
fi

W="$(mktemp -d)"
trap 'rm -rf "$W"' EXIT INT TERM HUP
(cd "$W" && GOWORK=off GOTOOLCHAIN=local "$GO" work init "${MODS[@]}" "$SDK")

for M in "${MODS[@]}"; do
  echo "== $(basename "$M")"
  (cd "$M" && GOWORK="$W/go.work" GOTOOLCHAIN=local "$GO" test ./... -run '^$' -bench "${BENCH:-.}" -benchmem "$@")
done
