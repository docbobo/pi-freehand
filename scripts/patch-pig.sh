#!/bin/sh
# Apply the PiG patches this rig needs, idempotently. The first reports native
# editor-slot selectors through ui_prompt_start/ui_prompt_end; the second lets
# a session replacement started from a delegated editor's key press (/new from
# the prompt gutter's editor) return the host call that runs it.
set -eu
here=$(cd "$(dirname "$0")/.." && pwd)
root=${PIG_SOURCE_ROOT:-/home/admin/src/PiG}

if [ ! -d "$root/.git" ]; then
	echo "no PiG source checkout at $root; set PIG_SOURCE_ROOT" >&2
	exit 1
fi

for name in pig-native-selector-prompts.patch pig-session-replacement-from-editor.patch; do
	patch="$here/patches/$name"
	if git -C "$root" apply --reverse --check "$patch" >/dev/null 2>&1; then
		echo "PiG already has $name"
		continue
	fi
	if ! git -C "$root" apply --check "$patch" >/dev/null 2>&1; then
		echo "cannot apply $name to $root:" >&2
		echo "  local changes touch files it edits; revert them or apply it by hand" >&2
		git -C "$root" apply --check "$patch" >&2 || true
		exit 1
	fi
	git -C "$root" apply "$patch"
	echo "applied $name to $root"
done
