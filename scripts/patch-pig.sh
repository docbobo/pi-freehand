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
	echo "PiG already has the native selector prompt patch"
	exit 0
fi
git -C "$root" apply "$patch"
echo "applied native selector prompt patch to $root"
