# Closing the gaps to microsoft/FreeHand

**Status: implemented.** The rig now uses a FreeHand-style editable transcript (§6) as the
foundation, which also closed §2, §3, §4 and §5. Every item below except §10 is in
`.pi/extensions/freehand.ts`; `README.md` describes the result and `test/freehand.test.mjs`
checks it. What remains is Pi-inherent: the meter is written into the file rather than the
branch, so `pi -p` does not print it (§10), cost/token totals restart at resume, and an
extension `bash` conflicts with any other extension that registers `bash` (hence `-ne`).

| § | Difference | Where fixed |
|---|---|---|
| 1 | prompt longer and more prescriptive | `prompt.md` is upstream's, byte for byte |
| 2 | no image viewing | an added `{"type":"image","path":…}` line is read and sent |
| 3 | added lines ignored | any added line is adopted, in the role it names |
| 4 | reordering impossible | the file order is the send order |
| 5 | no revert on rejection | `agent_before_settle` restores, notes, hides the failed reply, continues |
| 6 | Pi JSONL vs `transcript.json` | `freehand-transcript.jsonl`, Pi's log untouched |
| 7 | bash tool differs | same-named `bash` with 120 s default, detached hint, middle truncation |
| 8 | interactive addendum missing | appended when `ctx.mode` is `tui`/`rpc` |
| 9 | meter shows fewer numbers, and its figure measured Pi's session instead of the request | FreeHand's fields and format; the figure is the last request's prompt tokens, or upstream's size-scaled estimate right after an edit (`agent.py:409`) |
| 10 | closing-turn meter | moved into the file, so print mode is unaffected |

The text below is the plan as it was written; the section numbers are what the table refers to.

## 1. Prompt is longer and more prescriptive — *extension, small*

Upstream paragraph 3 is 76 words; the rig's is 117 and spells out mechanics and
limits. The rewrite is partly honest (Pi's file is a JSONL log, not a JSON array),
but most of the extra text exists only to warn about limits that fixes 2–3 remove.

**Fix.** Once add/image support exists, replace the memory paragraph with upstream's
text, adapted only where the mechanism really differs:

```
Your editable context is stored in {transcript_path}. The framework writes it after every turn. You can edit it to remove, shorten or reorganize anything; if the file changes, your version is what gets sent next. To view an image, add it as {image_part} to {transcript_path}; you will see it on the next turn. Good context management should reduce overhead and remove irrelevant information from the context so you can stay more focused and do better work.
```

and resolve `{image_part}` the way Pi names it (see fix 2). Keep paragraphs 1, 2, 4
verbatim (they already are). This brings the prompt from 243 words back toward 202.

## 2. No way to view an image — *extension, medium*

Upstream's model writes an image part into `transcript.json` and sees it next turn
(`agent.py::viewed_images` detects exactly that edit). Pi's model can't attach
images with `bash` alone, and `context_edit` can't *add* a message.

**Fix.** Adopt a small sentinel protocol in the turn-end pass:
the model appends a JSONL line (or writes a sidecar) naming one or more image paths;
the extension reads and base64-encodes them and appends a `custom_message` draft
whose content is `[{ type: "image", data, mimeType }]` — Pi supports image content
on custom messages (`CustomMessageEntryDraft.content`).

Sketch (sidecar variant, avoids polluting Pi's log):

```ts
// $SESSION_DIR/.freehand/view.json  ->  {"paths": ["shot.png", "..."]}
function imageMessages(ctx: ExtensionContext): CustomMessageDraft[] {
  const path = join(dirname(sessionFile(ctx)), ".freehand", "view.json");
  if (!existsSync(path)) return [];
  const paths = JSON.parse(readFileSync(path, "utf8")).paths ?? [];
  const content = paths.flatMap((p: string) => {
    const buf = readFileSync(p);
    return [{ type: "image", data: buf.toString("base64"), mimeType: mimeOf(p) }];
  });
  unlinkSync(path);                       // consume once
  return content.length ? [{ type: "custom_message", customType: "freehand-view", content, display: true }] : [];
}
```

Then add upstream's sentence to the prompt, substituting Pi's word for an image part
("an image content block"). The JSONL-marker variant is more faithful ("edit the
transcript") but needs idempotency handling so the marker line is consumed once; the
sidecar is simpler and stays out of Pi's branch.

## 3. Lines the model adds are ignored — *extension, medium*

Upstream adopts the whole `items` array, so adding an item works (`items = items + tail`).
The rig only looks at entries already on Pi's branch.

**Fix.** In the turn-end pass, scan the file for lines whose `id` is *not* on the
branch, parse those that look like a model-visible message, and emit each as a
`custom_message` draft (this is the same adoption path as fix 2). Pi additions are
limited to role `custom`; FreeHand allows any role. That residual difference is
worth documenting rather than faking with `context_edit` tricks.

```ts
const onBranch = new Set(branch.map((e) => e.id));
for (const [id, line] of readFileRaw(sessionFile(ctx))) {
  if (onBranch.has(id) || consumed.has(id)) continue;
  if (line.type === "custom_message") drafts.push(asCustomMessage(line));
  consumed.add(id);   // persist `consumed` as a `custom` entry so resume is idempotent
}
```

## 4. Reordering is impossible — *Pi, not fixable*

Upstream can permute `items` because the file *is* the transcript. Pi's projection is
the branch, and the `context` event's `AgentMessage[]` carries no entry ids
(`types.d.ts`), so there is no reliable message→entry map to reorder through. Two
options:

* **Accept and document** (recommended). Adding (fix 3), omitting and rewriting cover
  the behaviour that matters; reordering is rarely load-bearing.
* **Replace the memory model**: stop using `context_edit` and drive the conversation
  from a FreeHand-style mirror file in the `context` event. Faithful, but it means
  maintaining a second artifact, losing Pi's branch-local undo, and a fragile
  mapping — see fix 6.

## 5. No revert-to-last-good when the API rejects an edited context — *extension, medium*

Upstream validates the edited transcript; on rejection it restores
`transcript.last_good.json` and tells the model (`agent.py:1753`), so a bad edit
costs one request.

**Fix.** A 400 is not retryable in Pi (`isRetryableAssistantError` only matches
429/5xx/network), so the run ends with an `stopReason: "error"` assistant message and
there is no later `context` event to revert into. Do the revert in
`agent_before_settle` instead:

1. On `turn_end`, remember which `context_edit` drafts this turn emitted and the
   content each target had before (from the projection) → `pendingEdits`.
2. On `turn_end` after a *successful* response, clear `pendingEdits` (accepted).
3. In `agent_before_settle` with `outcome === "error"` and `pendingEdits` non-empty,
   return drafts that (a) omit the error assistant entry, (b) re-issue each target's
   previous content as a new `context_edit` (the latest edit per target wins in
   `buildSessionProjection`, so this restores it; for a restored omission use the
   original content), (c) append a `custom_message` note ("the API rejected your edited
   transcript…; the last accepted version was restored: <error>"), and `continue: true`.
   The note is projected as a `user` message, so `canContinue` holds and Pi sends one
   more request.

Only revert when an edit is pending, so auth/parameter errors still surface normally.

## 6. `transcript.json` vs Pi's JSONL — *extension, large; required (see V1)* — **implemented**

The deepest difference: upstream edits one provider-native JSON doc; the rig edits
Pi's internal entry log with `id`/`parentId`/timestamps and `context_edit` diffing.

**Fix (optional).** Have the extension maintain a derived, FreeHand-style
`freehand-transcript.json` (array of role/content messages) as the model's working
copy, and on turn-end diff *that* back onto the branch (via `context_edit` for
omissions/rewrites, `custom_message` for additions). The model then gets upstream's
exact editing experience and the prompt can be verbatim, at the cost of a mapping
layer and a second file. This also removes the "deleting a `context_edit` line is a
no-op" gotcha, because the mirror would be the source of truth for what the model sees.

If this is not taken, at minimum document in the prompt that deleting a
`context_edit` line does nothing and the target entry must be edited instead.

## 7. Bash tool differs (description, default timeout, truncation) — *extension, medium*

Upstream's tool has a 120 s default `timeout_s` (configurable), a detached-job hint,
and middle-truncation at 40000 chars with an `[exit N, T s]` tail. Pi's has no
default timeout, tail-truncation at 2000 lines/50 KB, and a terser description.

**Fix.** Register a `bash` tool that shadows Pi's built-in — `_refreshToolRegistry()`
does `toolRegistry.set(tool.name, tool)` for custom tools *after* built-ins, so a
same-named extension tool wins. Give it upstream's schema and behaviour:

```ts
pi.registerTool({
  name: "bash",
  label: "bash",
  description: "Run a bash command (bash -lc) in the working directory. Returns combined "
    + "stdout+stderr and the exit code; the process group is killed after timeout_s seconds "
    + "(default 120). For a job that should keep running, start it detached and log to a file: "
    + "nohup CMD > LOG 2>&1 &  then read LOG later.",
  parameters: Type.Object({
    command: Type.String(),
    timeout_s: Type.Optional(Type.Number()),
  }),
  async execute(id, { command, timeout_s }, signal, onUpdate, ctx) {
    const timeout = Math.min(86400, Math.max(1, timeout_s ?? 120));
    // spawn `bash -lc command` in ctx.cwd, detached/new session, kill the group on
    // timeout or `signal`, middle-truncate stdout+stderr at 40000 chars, append `[exit N, T s]`
    ...
  },
}); 
```

Keeping the default in code (or reading a `.pi/settings.json` `bash_timeout_s`) closes
both the "no default" and the "no detached hint" gaps; the middle truncation and tail
close the output gaps. Note this re-implements what Pi's built-in already does well
(process-tree kill, abort, full-output file); only do it if exact tool parity matters.

## 8. Interactive addendum missing — *extension, trivial*

Upstream appends `INTERACTIVE_NOTE` ("This is an interactive session with a person…")
in interactive sessions only. Pi exposes the run mode as `ctx.mode`.

**Fix.**

```ts
const INTERACTIVE_NOTE =
  "\nThis is an interactive session with a person. A reply without a tool call ends your "
  + "turn and is shown to them; their next message continues the session.\n";
// in renderSystemPrompt:
return template.replaceAll("{transcript_path}", transcript)
             + (ctx.mode === "tui" ? INTERACTIVE_NOTE : "");
```

(`DISPLAY_NOTE` has no Pi equivalent — Pi has no Markdown-image web/desktop surface —
so it stays out; that part of the README is right.)

## 9. Meter shows fewer numbers — *extension, trivial*

Upstream: `[harness] turn N | context X / W tokens | total in A (cached C) out O | $c.cc | m.m min elapsed`.
The rig: `turn N · context X tok (P% of W) · cost $c.cccc · elapsed Ns`.

**Fix.** Accumulate `input`, `cacheRead`, `cacheWrite`, `output` and `cost.total` from
`event.message.usage`, and format to upstream's field set and precision:

```ts
const u = event.message?.usage;
in += u?.input ?? 0; cached += u?.cacheRead ?? 0; out += u?.output ?? 0;
const win = ctx.getContextUsage();
const context = win?.tokens != null ? `${win.tokens.toLocaleString()} / ${win.contextWindow.toLocaleString()} tokens` : "context unknown";
return `[harness] turn ${event.turnIndex + 1} | ${context} | total in ${in.toLocaleString()} `
     + `(cached ${cached.toLocaleString()}) out ${out.toLocaleString()} | $${cost.toFixed(2)} | `
     + `${((Date.now() - startedAt) / 60000).toFixed(1)} min elapsed`;
```

As implemented, `context` takes the request's own prompt tokens (`input + cacheRead + cacheWrite`),
not `getContextUsage().tokens`: that counts Pi's session projection, which a transcript edit never
changes, so it kept reporting the pre-edit size and no prune could show. Only the window comes from
`getContextUsage()`. An adopted edit replaces the figure with upstream's size-scaled estimate until
the next request measures the edited transcript (see `estimateTokens`).

## 10. Meter delivery on the closing turn — *Pi, minor*

Upstream appends the status line on every turn *including the last* (it is a developer
message in the transcript); the rig must fall back to a display-only `custom` entry
on the closing turn or a trailing message swallows `pi -p` output. This is a Pi
print-mode quirk, not a policy difference. Leave it, and state it in the README; at
most, print the line to stderr in print mode so the human still sees it.

## Verification against Pi 1.7.0 source

Each claim was checked against `pi-coding-agent-1.7.0/dist`.

| § | Claim | Result |
|---|---|---|
| 1 | Paragraphs 1, 2, 4 already verbatim; para 3 is 76 vs 117 words | **holds** (`diff`, `wc`) |
| 2 | `custom_message` can carry image content and reaches the model | **holds**: `CustomMessageEntryDraft.content` accepts `ImageContent[]`; `messages.js` converts `custom` to a `user` message, keeping images |
| 3 | Model-added lines can be adopted as `custom_message` | **holds, with a caveat** (V2) |
| 4 | Reordering not possible through `context` | **holds**: the handler gets `AgentMessage[]` with no entry ids |
| 5 | Revert via `after_provider_response` + `context` | **wrong as first written**: a 400 is not retried, the run ends; rewritten above to use `agent_before_settle` + `continue: true`, which `_handlePostAgentRun` honours when the last projected message is not `assistant` |
| 6 | Mirror is optional | **wrong**: needed to fix V1 |
| 7 | An extension `bash` shadows the built-in | **holds**: `_refreshToolRegistry` sets built-ins first, then `toolRegistry.set(name, …)` for extension tools; `defaultTools: ["bash"]` still matches by name. Between two extensions, the first registered wins (`getAllRegisteredTools`) |
| 8 | `ctx.mode` distinguishes interactive runs | **holds**: `"tui" \| "rpc" \| "json" \| "print"` |
| 9 | Usage carries input/cacheRead/output/cost.total | **holds** (`pi-ai` `Usage`) |
| 10 | Trailing custom message is a print-mode problem | not re-tested; unchanged |

New problems found while verifying:

- **V1 — editing Pi's session file breaks resume (existing bug).** On load,
  `_loadEntries` sets `leafId` to the *last line* and `buildSessionPath` walks
  `parentId` back. If the model deleted a line in the middle of the chain, the walk
  stops there on the next `pi -c`: everything before the deleted entry, including the
  first user prompt, silently vanishes, and later `context_edit`s target missing ids.
  In-process this does not show because Pi keeps its own entries in memory. This is
  the strongest reason to do §6: the model edits a mirror, and Pi's JSONL is never
  touched. Without §6, the extension must at least write deleted lines back after
  converting them to `context_edit`, which defeats the point of deleting them.
- **V2 — added lines would also corrupt resume.** A line the model appends at the end
  of the file becomes the leaf on load. §3 only works safely on the mirror (§6);
  on Pi's file the adopted line has to be removed after adoption.
- **V3 — mirror path and prompt.** With §6, `{transcript_path}` points to the mirror,
  so the §1 prompt can be upstream's text nearly verbatim, and the "lines you add are
  ignored" and "delete a `context_edit` line" caveats disappear.

## Suggested order

1. Meter fields/format (§9) and interactive note (§8) — independent, minutes.
2. Bash shadow tool (§7) — independent, self-contained.
3. Transcript mirror (§6) — fixes V1/V2; everything memory-related builds on it.
4. Add-adoption (§3) and image viewing (§2) on the mirror; then the prompt (§1).
5. Revert-to-last-good (§5).
6. Document reordering (§4) and the closing-turn meter (§10) as Pi-inherent.

Each step should be validated by re-running the README's "Checked" cases and by
inspecting the next provider request (the rig already has the prompt/tool/pair
assertions to extend).
