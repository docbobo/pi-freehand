# Vendored extensions

Everything under `vendor/extensions/` is a copy of an extension maintained in a
sibling rig. `make sync` (`scripts/sync-extensions.sh`) overwrites these
directories wholesale.

| Directory | Source |
|---|---|
| `tokyo-night/` | `../pig-extensions/tokyo-night` |
| `opencode-console/` | `../pig-extensions/opencode-console` |
| `gc-hooks/` | `../gc-hooks/.pig/extensions/gc-hooks` |

Edit the source rig and run `make sync`; edits made here are lost on the next
sync. The extensions authored in this rig live one level up, in
`extensions/` — `freehand` and `prompt-arrow`.
