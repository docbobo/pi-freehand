#!/bin/sh
# Apply the PiG patch that reports native editor-slot selectors through
# ui_prompt_start/ui_prompt_end. Idempotent.
set -eu
here=$(cd "$(dirname "$0")/.." && pwd)
root=${PIG_SOURCE_ROOT:-/home/admin/src/PiG}
patch="$here/patches/pig-native-selector-prompts.patch"

if [ ! -d "$root/.git" ]; then
	echo "no PiG source checkout at $root; set PIG_SOURCE_ROOT" >&2
	exit 1
fi
if git -C "$root" apply --reverse --check "$patch" >/dev/null 2>&1; then
	echo "PiG already has the dock height patch"
	exit 0
fi
if ! git -C "$root" apply --check "$patch" >/dev/null 2>&1; then
	echo "cannot apply the dock height patch to $root:" >&2
	echo "  local changes touch files it edits; revert them or apply it by hand" >&2
	git -C "$root" apply --check "$patch" >&2 || true
	exit 1
fi
git -C "$root" apply "$patch"
echo "applied dock height patch to $root"
