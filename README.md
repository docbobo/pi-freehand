# Freehand-on-Pi

A test rig: [microsoft/FreeHand](https://github.com/microsoft/FreeHand)'s four decisions rebuilt on top of Pi, so the two can be compared on the same tasks.

## Run it

```sh
pi -ne -e .pi/extensions/freehand.ts
```

`-ne` keeps the globally configured extensions out of the run, so `bash` is the only tool the model gets. Plain `pi` in this folder also picks up the project settings and this extension, but Pi appends the harness compression tools (`compress`, `decompress`, …) on top, so it is not a clean Freehand.

## Files

| File | What it does |
|---|---|
| `.pi/freehand/prompt.md` | Freehand's prompt, with its two runtime placeholders resolved |
| `.pi/extensions/freehand.ts` | system prompt override, transcript sync, per-turn meter |
| `.pi/settings.json` | `defaultTools: ["bash"]`, compaction off |

## How it maps onto Freehand

| Freehand | Here |
|---|---|
| descriptive ~200-word prompt | `prompt.md`, forced onto the request by a `before_agent_start` handler |
| one `bash` tool, model-set timeouts | `defaultTools: ["bash"]` plus `setActiveTools(["bash"])` before each run; Pi's bash takes a per-call `timeout` with no default |
| model edits its own transcript | the model edits the session JSONL; on `turn_end` the file is diffed against the context Pi would send, and the differences become `context_edit` entries |
| compaction off | `compaction.enabled: false`; Pi keeps its last-resort summarize |
| per-turn meter line | appended on `turn_end` |

The diff runs on `turn_end`, so the model's edits land on the next request. An entry the model deleted becomes `context_edit` with `replacement: null`; an entry whose content it rewrote carries the new content.

## What the model can and cannot do to its context

- delete a line – that entry leaves the context
- rewrite an entry's content – the new content is what gets sent
- add a line – ignored
- delete an assistant message that carries tool calls – its tool results go with it, and the other way round, because a call without its result is rejected by the provider
- edit a compaction or branch summary – not offered

## Differences the harness imposes

- Pi keeps the session append-only: an edit is stored as a `context_edit` entry on the branch, so navigating back to an earlier point restores the original context. In Freehand the file is the only copy.
- Entries the model deletes are gone from the file itself. The model edits Pi's own history, not a separate copy of it.
- Pi still owns the TUI, sessions and forks, retries, tool-output truncation, the model catalog and prompt caching. None of that is Freehand, so a benchmark comparison measures Pi's plumbing too.
- The meter line is a model-visible message on turns that continue, and a display-only entry on the closing turn; a trailing custom message otherwise swallows `pi -p` output.
- Freehand's prompt sentence about adding an image as an image part has no Pi equivalent, so it is left out of `prompt.md`.

## Checked

- the request carries the Freehand prompt, with the real transcript path, and only `bash` in `tools`
- a deleted tool result and its assistant tool call are both absent from the next request
- meter lines appear once per turn
