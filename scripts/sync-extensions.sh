#!/bin/sh
# Copy the sibling pig-extensions into this rig's .pig/extensions.
# Piglet `local:` origins cannot resolve outside the rig, so these are copies.
set -eu
here=$(cd "$(dirname "$0")/.." && pwd)
src=$(cd "$here/../pig-extensions" && pwd)

# prompt-arrow, tokyo-night and opencode-console come from ../pig-extensions.
for name in prompt-arrow tokyo-night opencode-console; do
  dest="$here/.pig/extensions/$name"
  rm -rf "$dest"
  cp -a "$src/$name" "$dest"
  rm -rf "$dest/.git"
  echo "synced $name"
done

# gc-hooks has its own rig; copy its extension in for freehand-gc.
gc_src="$here/../gc-hooks/.pig/extensions/gc-hooks"
if [ -d "$gc_src" ]; then
  rm -rf "$here/.pig/extensions/gc-hooks"
  cp -a "$gc_src" "$here/.pig/extensions/gc-hooks"
  rm -rf "$here/.pig/extensions/gc-hooks/.git"
  echo "synced gc-hooks"
else
  echo "no gc-hooks extension at $gc_src; skipping" >&2
fi

for piglet in freehand.yaml freehand-gc.yaml freehand-opencode.yaml; do
  pig piglet validate "$here/$piglet"
done
