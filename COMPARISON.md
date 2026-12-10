> **Historical comparison (pre-rewrite).** The findings below describe commit `992545b`,
> not the current rig. The extension now uses the upstream prompt text, provides its own
> FreeHand-style `bash` tool, and sends an editable JSONL transcript with image support
> and rollback for rejected edits. The main remaining architectural difference is that
> Pi owns the append-only session log and last-resort summarization. See [README.md](README.md)
> for current behavior and [FIXES.md](FIXES.md) for the changes since this comparison.

# FreeHand-on-Pi vs. microsoft/FreeHand

Comparison of this repository (`pi-freehand`, commit `992545b`) against
[microsoft/FreeHand](https://github.com/microsoft/FreeHand) at commit `c6cf586`
(2026-12-10), i.e. the `src/freehand/` harness: `prompt.md`, `runtime/agent.py`,
`runtime/compaction.py`, `meter.py`.

Scope: what the model sees and can do (the prompt, the tool loadout, timeouts,
context editing, compaction, the per-turn meter), not the human-facing TUI/web/
desktop layer, sessions, providers or auth, which the rig deliberately leaves to Pi.

## Verdict

At the **policy** level the rig reproduces FreeHand's four decisions: descriptive
prompt, one `bash` tool, model-set timeouts, model-managed context, compaction off
with a last-resort summarizer at the window edge. At the **mechanism** level it is a
different animal, because the memory loop is rebuilt on Pi's append-only,
branch-local `context_edit` model instead of FreeHand's single rewriteable
`transcript.json`. The README already calls most of this out; the comparison below
confirms it and adds several gaps the README does not mention.

## 1. Strategy — the prompt

The rig's `.pi/freehand/prompt.md` is **verbatim upstream except paragraph 3**
(`diff` shows a single changed line). Upstream is 202 words / 1152 chars; the rig is
243 words / 1376 chars.

| Aspect | FreeHand | FreeHand-on-Pi |
|---|---|---|
| Paragraphs 1, 2, 4 | runtime description, `Tool: bash.`, meter + "reply without a tool call" | identical, word for word |
| Paragraph 3 (memory) | "Your editable context is stored in … You can edit it … **To view an image, add it as `{image_part}` …**" | rewritten: explains entry lines, the diff step, and two limits; **image sentence dropped** |
| `{transcript_path}` | `session/transcript.json`, a single `{ "items": [...] }` JSON doc | Pi's session `.jsonl`, an append log of Pi entries |
| `{image_part}` | resolved per provider ("an input_image part", "an image block", …) | absent — no image-viewing path at all |
| Interactive addendum | `INTERACTIVE_NOTE` appended in interactive sessions ("This is an interactive session…") | not replicated |
| Display note | `DISPLAY_NOTE` appended in web/desktop only | not applicable |

So the rig's prompt is *more* prescriptive than upstream's (it spells out mechanics
and limits upstream leaves implicit), which cuts against FreeHand's "purely
descriptive, no rules" stance even though it is still descriptive of the harness.

## 2. Execution — one `bash` tool

Both expose exactly one tool named `bash`. The rig enforces this with
`defaultTools: ["bash"]` plus `pi.setActiveTools(["bash"])` on `session_start` and
again on every `before_agent_start` (Pi has no built-in single-tool mode).

The tools are not equivalent:

| | FreeHand `bash` | Pi `bash` (what the rig gets) |
|---|---|---|
| Description | names workdir, exit code, timeout default, detached jobs | "Execute a bash command… Output truncated to last 2000 lines or 50KB… Optionally provide a timeout" |
| Timeout arg | `timeout_s`, default 120 s from `config.json`, range 1–86400 | `timeout` seconds, **no default** |
| Detached-job hint | in the description (`nohup CMD > LOG 2>&1 &`) | absent |
| Kill | process group, `start_new_session` | process tree |
| Output cap | middle-truncated at `tool_output_max_chars` (40000) | tail-truncated at 2000 lines / 50KB, full output saved to a temp file |
| Result tail | `[exit N, T s]` / `[killed after Ns timeout]` | exit status added by Pi |
| Host guidance | — | the default `bashToolSystemPromptContribution` ("inspect `PI_*` env vars") is dropped because the rig replaces the whole system prompt |

## 3. Execution — timeouts

Upstream: a per-call `timeout_s` overrides a configured default (`bash_timeout_s`,
120 s); a command always has a deadline. The rig relies on Pi's `timeout` parameter,
which is optional with **no default**, so an unset timeout means the command may run
indefinitely. That is closer to "the model sets every timeout", but strictly
diverges from upstream's always-defaulted 120 s. The README's "Pi's bash takes a
per-call timeout with no default" is accurate.

## 4. Memory — the core divergence

| | FreeHand | FreeHand-on-Pi |
|---|---|---|
| Artifact the model edits | `transcript.json` — the *only* copy, in the provider's native item format | Pi's session `.jsonl` — Pi's own history, converted to messages by Pi's projection |
| Apply model | whole `items` array replaces the in-memory transcript; this turn's tail is appended after it | per-entry diff on `turn_end` → branch-local `context_edit` (omit or replace) |
| Add entries | allowed (the list is whatever the model writes) | ignored |
| Reorder entries | allowed | impossible (order is the branch) |
| Delete entry | allowed | allowed for user/assistant/toolResult/custom_message |
| Rewrite entry | allowed | allowed except assistant messages carrying tool calls |
| Tool-call pairing | model's problem; API rejection → revert | enforced in the diff (a call and all its results travel together) |
| Bad edit handling | validate → revert to `transcript.last_good.json`, tell the model | malformed rewrites skipped pre-flight; no automatic revert-to-last-good |
| Compaction / branch summaries | entries in the list, editable in principle | not offered |
| Undo | file is the only copy; no branch history | `context_edit` is append-only, so `/tree` back-navigation restores the original context |
| Images | add an image part to view it next turn (`viewed_images` detection) | none |

Consequences:

* The rig's model edits Pi's **internal** log, not a transcript. It must preserve
  `id`/`parentId`/entry-type structure; unparseable lines are silently left as Pi
  wrote them (`readTranscript`), which is a safety net upstream does not have.
* Deleting a prior `context_edit` **line** does nothing: the diff skips
  `context_edit` entries, so the projection keeps applying that edit. The only way
  to undo a rewrite is to edit the *target* entry's content back. The rig's prompt
  ("delete an entry's line to drop it from your context") does not warn about this.
* FreeHand's model can *shrink* and *reorder* freely; the rig's model can only omit
  or rewrite existing entries, and cannot add. So the rig measures a strictly weaker
  memory action space, and the "memory" decision is not the same treatment.

## 5. Compaction

| | FreeHand | FreeHand-on-Pi |
|---|---|---|
| Default | off (`DEFAULTS["enabled"] = False`) | off (`compaction.enabled: false`) |
| Opt-in | threshold-based rolling summary | Pi's threshold compaction |
| When off | last-resort summarize when the context would no longer fit the window, then continue | Pi's overflow recovery compacts once and retries at the window edge |
| Summarizer | `compaction.py`, adapted from pi-mono | Pi's own compaction code |

The policy matches; the code paths and prompts differ (both are pi-mono-derived).

## 6. Per-turn meter

| | FreeHand `status_line()` | FreeHand-on-Pi `meterLine()` |
|---|---|---|
| Format | `[harness] turn N \| context X / W tokens \| total in A (cached C) out O \| $c \| m.min elapsed` | `turn N · context X tok (P% of W) · cost $c.cccc · elapsed Ns` |
| Context figure | `last_context_tokens`, window only if configured | Pi `getContextUsage().tokens` + always a percent-of-window |
| Cache/totals | cached input share and in/out totals | omitted |
| Cost / time | 2-dp USD, minutes | 4-dp USD, seconds |
| Delivery | developer/system note appended every turn, including the last; part of the transcript | model-visible `custom_message` on continuing turns; display-only `custom` entry on the closing turn |
| Model can edit it | yes (it is in `transcript.json`) | yes on continuing turns (it is a `custom_message` entry) |

The rig keeps the intent (a self-meter the model sees each turn) but shows fewer
numbers than upstream, and the closing-turn handling is a Pi-specific workaround
(`pi -p` output) that FreeHand does not need.

> **Updated by the rewrite.** The rig's line now carries upstream's field set and precision, and
> the context figure follows upstream's two sources instead of Pi's: the prompt tokens of the last
> request, and, right after an adopted edit, `estimate_tokens`' size-scaled estimate of the edited
> transcript (`agent.py:409`, `1044-1046`). `getContextUsage()` supplies only the window — its token
> count measures Pi's session projection, which an edit of the transcript never changes, so it pinned
> the pre-edit size and showed no prune.

## 7. Accuracy of the README's own claims

Confirmed:

* request carries the FreeHand prompt with the real transcript path and only `bash`
  in `tools` — `renderSystemPrompt` substitutes `{transcript_path}` and returns
  `{ systemPrompt }`, which Pi documents as "Replace the complete system prompt";
  `enforceLoadout` pins the tool set.
* deleted tool result + assistant tool call both vanish from the next request — the
  group logic in `contextEdits` forces the pair.
* one meter line per turn — `turn_end` appends exactly one.
* compaction off, last-resort summarize kept — Pi's `shouldCompact` returns false
  when disabled but overflow recovery still runs.
* FreeHand's image sentence has no Pi equivalent and is left out — true.
* Pi owns the TUI/sessions/retries/truncation/models/caching — true.

Understated / missing:

* "lines you add are ignored" is true, but **deleting a `context_edit` line is also
  ignored** — the prompt does not say so.
* The README does not mention that the system prompt lacks upstream's interactive
  addendum, nor that the model loses Pi's `PI_*` guideline and the detached-job hint.
* It does not mention that the prompt is ~40 words longer than FreeHand's or that
  paragraph 3 was rewritten.
* No revert-to-last-good: upstream's reject-and-restore safety net has no equivalent.

## 8. Net assessment

* **Strategy** — same prompt, so close, with a slightly more prescriptive memory
  paragraph and no image viewing.
* **Execution (tools)** — same one-tool policy; materially different tool
  description, timeout default and output truncation.
* **Execution (timeouts)** — same idea, weaker default (none).
* **Memory** — same goal, weaker and differently-shaped action space (omit/rewrite
  only; no add/reorder/images); branch-local and reversible rather than
  file-is-the-only-copy; no automatic revert on rejection.
* **Compaction** — same policy, independent implementation.
* **Meter** — same intent, sparser content, Pi-specific delivery.

A benchmark run on this rig therefore measures FreeHand's four decisions filtered
through Pi's memory model and Pi's `bash`, not FreeHand itself; the README's
"Differences the harness imposes" section is the right caveat, and the items in
§7-§8 above are the ones to add.
