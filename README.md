# Freehand-on-Pi

A test rig: [microsoft/FreeHand](https://github.com/microsoft/FreeHand)'s four decisions rebuilt on top of Pi, so the two can be compared on the same tasks.

## Run it

```sh
pi -ne -e .pi/extensions/freehand.ts
```

`-ne` keeps the globally configured extensions out of the run. The extension gives the model FreeHand's prompt, its `bash` tool and its editable transcript, and hides everything else.

Plain `pi` in this folder also picks up the project extension, but it loads the other installed extensions too — and one of them may register a tool named `bash`, which Pi reports as a conflict. Use `-ne` for a clean Freehand.

## Files

| File | What it does |
|---|---|
| `.pi/freehand/prompt.md` | Freehand's prompt, word for word, with its two runtime placeholders resolved |
| `.pi/extensions/freehand.ts` | system prompt override, editable transcript, `bash` tool, meter, revert |
| `.pi/settings.json` | `defaultTools: ["bash"]`, compaction off |
| `.pi/freehand/config.json` | optional: `bash_timeout_s` (default 120), `tool_output_max_chars` (default 40000) |
| `test/freehand.test.mjs` | the transcript, revert, pairing, image and `bash` cases, with a fake Pi |

## How it maps onto Freehand

| Freehand | Here |
|---|---|
| descriptive ~200-word prompt | `prompt.md`, byte-identical to upstream, forced onto the request by a `before_agent_start` handler |
| one `bash` tool, model-set timeouts | `defaultTools: ["bash"]`, `setActiveTools(["bash"])` before each run, and an extension `bash` that shadows Pi's built-in with upstream's description, `timeout_s` default 120 and 40000-char middle truncation |
| model edits its own transcript | the model edits a `freehand-transcript.jsonl` next to the session file; `context` sends that version, and `turn_end` adopts edits made during the turn |
| compaction off | `compaction.enabled: false`; Pi keeps its last-resort summarize |
| per-turn meter | a `[harness] turn N \| context … \| total in … (cached …) out … \| $… \| … min elapsed` line written into the transcript at `turn_end`; the context figure is the token count of the request that just ran, or — right after an edit is adopted — a size-scaled estimate of the edited transcript, as in upstream (`agent.py:409`, `1044`) |

## The transcript

The model's working copy is a JSONL file, one message per line:

```json
{"id":"m1","role":"user","content":[{"type":"text","text":"…"}]}
{"id":"m2","role":"assistant","content":[{"type":"text","text":"…"}]}
{"id":"m3","role":"toolResult","content":[{"type":"text","text":"[exit 0, 0.0s]"}],"toolCallId":"…","toolName":"bash","isError":false}
{"id":"m4","role":"custom","content":"[harness] turn 1 | …","customType":"freehand-meter"}
```

Its absolute path is what `{transcript_path}` resolves to in the prompt.

The loop follows FreeHand's `runtime/agent.py`:

1. Before every request, `context` returns the transcript as the model last wrote it, plus any message Pi appended since (the user's prompt).
2. During a turn the model edits the file with `bash`. At `turn_end` the file is re-read; this turn's assistant message and tool results are the tail that follows the edited items.
3. `turn_end` then writes the file again with those messages and the meter line.
4. If the provider rejects the edited transcript, `agent_before_settle` restores the last accepted version, appends a note, hides the failed reply and asks Pi for one more request.
5. The meter line's context figure is the prompt tokens of the request that just ran, or, right after an edit is adopted, a size-scaled estimate of the edited transcript that holds until the next request measures it:

```
[harness] turn 2 | context 9,018 / 1,048,576 tokens | total in …
[harness] turn 3 | context 9,761 → ≈2,510 (-74%) / 1,048,576 tokens | total in …
[harness] turn 4 | context 1,605 / 1,048,576 tokens | total in …
```

Pi's own session log is never edited. An edit is only in the file, which is also what a resumed session reads — so `pi -c` continues the transcript the model left behind, and `/tree` and `/fork` still work on Pi's log.

## What the model can and cannot do

- delete a line — that message leaves the context
- rewrite a line's content — the new content is what gets sent
- reorder lines — the send order is the file order
- add a line — sent as the role it names (`user`, `assistant`, `toolResult`, or `custom` when no role is given)
- add an image with `{"type":"image","path":"shot.png"}` — read from disk and sent as an image part
- the tool calls and results Pi produced in a turn stay adjacent: a call without its result gets an error result, a result without its call is dropped
- a file that does not parse, or a line that is neither text nor images, is rejected: the previous transcript stays in effect and the model gets a note

## Differences the harness imposes

- Pi keeps the session append-only and owns `/tree`, `/fork` and resume; the transcript is a working copy, not the only record (in Freehand the file is the only copy).
- Pi owns the TUI, retries, model catalog, prompt caching and the last-resort summarize at the window edge.
- The meter is written into the transcript rather than the branch, so `pi -p` does not print it. It is model-visible on the next request, as in Freehand.
- `turn` in the meter counts meter lines in the transcript; cost and token totals restart when a session is resumed.
- The meter's context figure is the extension's own, not Pi's footer number. `ctx.getContextUsage()` measures Pi's session projection, which an edit of the transcript never touches, and Pi only re-derives it when a `context_edit` or a compaction invalidates it — so the footer keeps showing the pre-edit size. The figure follows upstream's two sources instead: the last request's real prompt tokens, replaced after an edit by an estimate until the next request measures the edited transcript.
- The 120 s `bash` timeout and the 40000-char truncation are the extension's defaults, set in `config.json` as in Freehand's `config.json`.
- The extension registers `bash`, so two extensions that both define `bash` conflict (Pi reports one as failed). Freehand-on-Pi therefore wants `-ne`.

## Checked

`node test/freehand.test.mjs` (no model, no network) covers:

- the file is written before the first request and after every turn, with Freehand's meter format
- a deleted line disappears from the next request; an added line appears; reordering is honored
- a mid-turn edit is adopted at `turn_end`, after the turn's own messages
- the meter reports the last request's prompt tokens, then an estimate with the drop right after an adopted edit, then the next request's real figure
- a tool call without its result gets one, and an orphan result is dropped
- an added image line is read and sent as an image part
- a rejected edit is restored, the failed reply is hidden, and the run continues
- resume keeps edits, ids stay unique, and the new prompt is appended once
- `bash` reports its exit code and time, kills at `timeout_s`, rejects an out-of-range timeout, and truncates the middle
- the prompt is Freehand's four paragraphs with `{transcript_path}` and `{image_part}` resolved; the interactive note appears only in `tui`/`rpc`

Live runs against Claude Haiku through OpenRouter exercised: two turns with a tool call, resume, a model-deleted line, an empty transcript, and a rejected image edit (400 → restore → continue).
