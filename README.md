# Freehand-on-PiG

A test rig: [microsoft/FreeHand](https://github.com/microsoft/FreeHand)'s four
decisions rebuilt as a native [PiG](https://github.com/MichaelKinsy/PiG)
extension, so the two can be compared on the same tasks.

## Run it

```sh
pig -ne --approve -e .pig/extensions/freehand
```

`-ne` keeps the globally configured extensions out of the run, so `bash` is the
only tool the model gets. `--approve` trusts this project's `.pig/settings.json`
and `.pig/freehand/prompt.md`. Plain `pig` in this folder also picks up the
project settings and discovers the extension, but PiG appends the harness
compression tools (`compress`, `decompress`, …) on top, so it is not a clean
Freehand.

For a non-interactive run:

```sh
pig -ne --approve -e .pig/extensions/freehand -p "Your prompt"
```

## Files

| File | What it does |
|---|---|
| `.pig/freehand/prompt.md` | Freehand's prompt, with its runtime placeholder resolved |
| `.pig/extensions/freehand/extension.go` | native Go factory: system prompt override, per-run tool loadout, per-turn meter |
| `.pig/extensions/freehand/context_edits.go` | transcript sync and branch-local `context_edit` drafts |
| `.pig/extensions/freehand/*_test.go` | unit tests for the transcript diff |
| `.pig/settings.json` | `defaultTools: ["bash"]`, compaction off |
| `scripts/test.sh` | runs the Go tests against the SDK staged by `pig` |

## How it maps onto Freehand

| Freehand | Here |
|---|---|
| descriptive ~200-word prompt | `prompt.md`, forced onto each request from a `before_agent_start` handler |
| one `bash` tool, model-set timeouts | `defaultTools: ["bash"]` plus `SetActiveTools(["bash"])` before each run; PiG's bash takes a per-call `timeout` with no default |
| model edits its own transcript | the model edits the session JSONL; on `turn_end` the file is diffed against the session projection PiG would send, and the differences become `context_edit` entries |
| compaction off | `compaction.enabled: false`; PiG keeps its last-resort summarize |
| per-turn meter line | appended on `turn_end` |

The diff runs on `turn_end`, so the model's edits land on the next request. An
entry the model deleted becomes `context_edit` with `replacement: null`; an
entry whose content it rewrote carries the new content.

## What the model can and cannot do to its context

- delete a line – that entry leaves the context
- rewrite an entry's content – the new content is what gets sent
- add a line – ignored
- delete an assistant message that carries tool calls – its tool results go with
  it, and the other way round, because a call without its result is rejected by
  the provider
- edit a compaction or branch summary – not offered

## Differences the harness imposes

- PiG keeps the session append-only: an edit is stored as a `context_edit` entry
  on the branch, so navigating back to an earlier point restores the original
  context. In Freehand the file is the only copy.
- Entries the model deletes are gone from the file itself. The model edits PiG's
  own history, not a separate copy of it.
- PiG still owns the TUI, sessions and forks, retries, tool-output truncation,
  the model catalog and prompt caching. None of that is Freehand, so a benchmark
  comparison measures PiG's plumbing too.
- The extension is a Go subprocess. It asks the host for the session projection
  and branch on each `turn_end`; it does not run inside the agent process.
- The meter line is a model-visible message on turns that continue, and a
  display-only entry on the closing turn; a trailing custom message otherwise
  swallows `pig -p` output.
- PiG records the base system sections in the stored system message even when a
  `before_agent_start` handler force-replaces the prompt; the provider request
  carries the Freehand prompt. Benchmark checks should read the request, not
  only the session's system message.
- Freehand's prompt sentence about adding an image as an image part has no PiG
  equivalent, so it is left out of `prompt.md`.

## Test

```sh
PATH="$HOME/.pig/toolchains/go/bin:$PATH" scripts/test.sh
```

The script builds a throwaway `go.work` against `pig reload --sdk-path`, so it
never writes `go.work` or `go.sum` into the extension. Validation through the
real resolver is:

```sh
pig install ./.pig/extensions/freehand --validate-only --json
```

## Checked

- the provider request carries the Freehand prompt, with the real transcript
  path, and only `bash` in `tools`
- deleting the first user message from the session file produces a
  `context_edit` with `replacement: null`, and the next request omits it
- a deleted tool result takes its assistant tool call and sibling results with
  it (unit test)
- meter lines appear once per turn
