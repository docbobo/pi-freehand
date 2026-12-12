# Two extensions: the harness and the UI

Decision (2026-12-12): the rig ships FreeHand as two extensions. `freehand` is the harness — prompt, context block, bash tool and transcript. `freehand-ui` is everything the host draws — the thread, the footer, and the prompt gutter. They are separate Go modules in the same Piglet, and they know each other only through the transcript file and three channels on PiG's event bus (`freehand/hud`, `freehand/hud/request`, `freehand/note`).

The split was chosen because the two sides change for different reasons: harness changes alter what the model sees, UI changes alter what the person sees. The UI had already become the larger half of the extension and the hotter file, and it read the transcript file at startup anyway, so the seam existed. Keeping the UI in the same module forced every rendering test through the harness and every harness test through a UI fixture.

## Considered options

- **One extension.** Simpler to build and there is no cross-module contract to copy. Rejected because it fuses two change reasons and keeps a 75-method interface on one type.
- **Three extensions** (harness, thread, prompt gutter). The gutter is generic editor chrome and was once `prompt-arrow`. Rejected for this rig: the copy exists only for FreeHand, and a third module adds a build member without a second adapter.
- **A shared contract module** for transcript names, bus channels and the `cd`-prefix parser. Deferred: it adds a third Go module to the Piglet build for a few dozen lines. The parser copy carries a pointer to its source in the harness.

## Consequences

- The harness never references a UI type; the UI extension can be tested from a transcript fixture and host events.
- The transcript file is the real interface. Its names and JSON shapes live in both modules, so a change to the file format is a change to two places and both sides' tests.
- The UI owns the exit dump, the scroll shortcuts and the tree reset, because those are things the host draws.
