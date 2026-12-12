#!/bin/sh
# Refresh the vendored extension copies in this rig.
#
# `vendor/extensions/` holds ports of extensions maintained in sibling rigs.
# Piglet `local:` origins cannot resolve outside the rig, so these are copies.
# Never edit them here: run `make sync` and change the source rig instead.
#
# The authored extensions, `extensions/freehand` and `extensions/prompt-arrow`,
# are not touched.
set -eu
here=$(cd "$(dirname "$0")/.." && pwd)
src=$(cd "$here/../pig-extensions" && pwd)
dest_root="$here/vendor/extensions"

# tokyo-night and opencode-console come from ../pig-extensions.
for name in tokyo-night opencode-console; do
  dest="$dest_root/$name"
  rm -rf "$dest"
  cp -a "$src/$name" "$dest"
  rm -rf "$dest/.git"
  echo "synced $name"
done

# gc-hooks has its own rig; copy its extension in for freehand-gc.
gc_src="$here/../gc-hooks/.pig/extensions/gc-hooks"
if [ -d "$gc_src" ]; then
  rm -rf "$dest_root/gc-hooks"
  cp -a "$gc_src" "$dest_root/gc-hooks"
  rm -rf "$dest_root/gc-hooks/.git"
  echo "synced gc-hooks"
else
  echo "no gc-hooks extension at $gc_src; skipping" >&2
fi

for piglet in freehand.yaml freehand-gc.yaml freehand-opencode.yaml; do
  pig piglet validate "$here/$piglet"
done

# A vendored copy that differs from its source rig after a sync means the source
# is behind. Say so instead of letting the next sync drop the difference
# silently.
if git -C "$here" rev-parse --git-dir >/dev/null 2>&1; then
  drift=$(git -C "$here" status --porcelain -- "$dest_root")
  if [ -n "$drift" ]; then
    echo "vendored copies changed; review and commit them:" >&2
    printf '%s\n' "$drift" >&2
  fi
fi
