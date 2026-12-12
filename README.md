# Freehand-on-PiG

A test rig: [microsoft/FreeHand](https://github.com/microsoft/FreeHand)'s four
decisions rebuilt as a native [PiG](https://github.com/MichaelKinsy/PiG)
extension, so the two can be compared on the same tasks.

## Run it

As a Piglet (from this folder):

```sh
pig --piglet ./freehand-gc.yaml --approve       # Gas City hooks
pig --piglet ./freehand-opencode.yaml --approve # OpenCode Console + Gas City
pig --piglet ./freehand.yaml --approve          # neither
```

Without the Piglet, load only the extension:

```sh
pig -ne --approve -e extensions/freehand
```

`-ne` keeps the globally configured extensions out of the run. The extension
gives the model FreeHand's prompt, its `bash` tool, `codemode` over that tool,
its editable transcript and FreeHand's full-screen tree UI, and hides everything
else.

PiG only discovers extensions under `.pig/extensions/` by itself, and that
directory is reserved for config here, so a plain `pig` in this folder gets
none of them. Naming `-e extensions/freehand` is the way in. Without `-ne` the
globally installed extensions load too, and one of them may register a tool
named `bash`, which PiG reports as a conflict. Use `-ne` for a clean FreeHand.

For a non-interactive run:

```sh
pig -ne --approve -e extensions/freehand -p "Your prompt"
```

## Layout

The extensions authored in this rig live in the visible `extensions/` tree, so
ordinary `rg` and `fd` find them. Three extensions are vendored copies kept in
`vendor/extensions/`; `make sync` overwrites them from their source rigs. The
hidden `.pig/` directory holds only the rig's configuration: `settings.json`,
the theme, and the runtime prompt.

## Files

| File | What it does |
|---|---|
| `.pig/freehand/prompt.md` | FreeHand's prompt, word for word, with its two runtime placeholders resolved |
| `extensions/freehand/extension.go` | system prompt override, context/turn events, meter, revert |
| `extensions/freehand/transcript.go` | the editable JSONL transcript, message construction, repair |
| `extensions/freehand/bash_tool.go` | FreeHand's `bash`: 120 s default, a `cwd` instead of a `cd` prefix, detached-job hint, middle truncation |
| `extensions/freehand/footer.go` | FreeHand's one-line footer: model and effort, busy hint, context bar, cost; the context figure matches the meter and carries `≈` after an edit estimate |
| `extensions/freehand/ui.go` | the full-screen FreeHand UI: shaded messages, Markdown replies, folded shell runs with failure tails, a non-default working directory after each command's status, turn receipts and the live activity line; it leaves PiG's editor and footer in place and takes PageUp/PageDown, Ctrl+O and Ctrl+T |
| `extensions/freehand/ui_test.go` | tests for command classification, summaries, wrapping, scrolling and transcript loading |
| `extensions/freehand/ui_bench_test.go` | micro benchmarks for the per-frame thread, Markdown, wrapping and command classification |
| `extensions/prompt-arrow/bench_test.go` | micro benchmarks for the `@` completion scan and list drawing |
| `.pig/settings.json` | `defaultTools: ["bash"]`, compaction off, theme `freehand` |
| `.pig/themes/freehand.json` | the rig theme: Tokyo Night's hues with brighter ink, a readable dim, and a wider gap between text and accent |
| `.pig/freehand/config.json` | optional: `bash_timeout_s` (default 120), `tool_output_max_chars` (default 40000) |
| `scripts/test.sh` | runs the Go tests of every extension that has them against the PiG checkout's SDK, falling back to the SDK staged by `pig` |
| `scripts/bench.sh` | runs the Go micro benchmarks against the same SDK; `make bench` |
| `scripts/sync-extensions.sh` | re-copies `../pig-extensions/{tokyo-night,opencode-console}` and `../gc-hooks/.pig/extensions/gc-hooks` into `vendor/extensions/`, then validates the Piglets |
| `vendor/README.md` | which vendored extension comes from which source rig, and why edits there are lost |
| `scripts/patch-pig.sh` | applies the two PiG patches below to `PIG_SOURCE_ROOT` idempotently |
| `patches/pig-native-selector-prompts.patch` | makes PiG native editor-slot selectors report `ui_prompt_start`/`ui_prompt_end` |
| `patches/pig-session-replacement-from-editor.patch` | lets `/new`, `/resume`, `/fork` and `/clone` typed into the delegated prompt return the editor host call that runs them |
| `vendor/extensions/gc-hooks/` | native port of Gas City's `.pi/extensions/gc-hooks.js` |
| `vendor/extensions/opencode-console/` | native port of OpenCode Console |
| `freehand-base.yaml` | shared source: prompt, `bash` plus a `codemode` scope entry over it, no discovery, Tokyo Night themes |
| `freehand.yaml` | `freehand-base` with no provider hook; the plain FreeHand binary |
| `freehand-gc.yaml` | `freehand-base` plus `gc-hooks`; the Gas City binary |
| `freehand-opencode.yaml` | `freehand-base` plus `gc-hooks` and `opencode-console`; the OpenCode binary, also hooked into Gas City |
| `Makefile` | builds, verifies and checksums signed binaries for all three Piglets; also `make sync`, `make test` and `make clean` |

## How it maps onto Freehand

| Freehand | Here |
|---|---|
| descriptive ~200-word prompt | `prompt.md`, byte-identical to upstream, forced onto the request by a `before_agent_start` handler; the handler re-adds the project's `AGENTS.md`/`CLAUDE.md` files as a `<project_context>` section and PiG's `<cwd>` section, because a forced prompt replaces PiG's section-built one and the model would otherwise have to guess where commands start |
| one `bash` tool, model-set timeouts | `defaultTools: ["bash"]`, `SetActiveTools(["bash", "codemode"])` before each run, and an extension `bash` that shadows PiG's built-in with upstream's description, `timeout_s` default 120, an optional `cwd` (so a command needs no `cd` prefix) and 40000-char middle truncation |
| model edits its own transcript | the model edits a `freehand-transcript.jsonl` next to the session file; `context` sends that version, and `turn_end` adopts edits made during the turn |
| compaction off | `compaction.enabled: false`; PiG keeps its last-resort summarize |
| per-turn meter | a `[harness] turn N \| context … \| total in … (cached …) out … \| $… \| … min elapsed` line written into the transcript at `turn_end`; the context figure is the token count of the request that just ran, or — right after an edit is adopted — a size-scaled estimate of the edited transcript, as in upstream (`agent.py:409`, `1044`) |
| one-line footer | `footer.go` installs PiG's `setFooter` renderer: model · effort on the left, then the context bar and cost on the right |
| full-screen tree UI | `ui.go` opens a non-capturing `ui.custom` overlay that draws the thread with `›`, `├─`, `│` and `╰─`, shades and truncates your messages, renders Markdown for both your prompt and the model's replies, folds a run of shell commands into `Ran N shell commands` (with the tail of a failed command), and closes each user turn with `✓ Worked for Ns` |

## The UI

In a TUI session the extension opens a full-screen `ui.custom` overlay and draws
the conversation the way FreeHand does:

```text
 › Run the tests
 │
 ├─ I'll run the suite and look at the failures.
 │
 ├─ Read 2 files, listed 1 directory, ran 3 shell commands · 1 failed
 ├─ Two tests fail in the parser; the fixture still expects the old token.
 │
 ╰─ ✓ Worked for 58s
```

Your message is a bold, shaded band across the width, rendered as the same
Markdown as the model's prose, so a prompt that is a whole document keeps its
headings, lists and fenced code instead of showing their source. A prompt over
12 lines is cut to its first six, a count, and its last three. A harness-injected
message that is one whole `<system-reminder>` block (such as Gas City's deferred
mail notice) is not yours, so it renders instead as a dim `◇ system reminder`
note in the thread. A harness note about a transcript edit is drawn as
`◆ The model edited its own context · 48.2K → ≈9.6K tokens (-80%)`, as
FreeHand draws it, instead of the raw `[harness]` line. Before a request has
reported usage, the note falls back to `861 → 1111 items`. The model's prose is indented under `│` and
rendered as Markdown (headings, fenced code, lists, quotes, rules, and inline
bold, italic, code, strikethrough and links). A nested list keeps its levels,
four columns each as PiG draws them and cut back in a narrow thread, and a
wrapped item's text hangs past its marker.
Consecutive `bash` calls and `codemode` scripts are folded into one summary by
what they ran (`Searched for`, `Read`, `Listed`, `Ran`), in the present tense
while one still runs and dim once the run is done; a script counts as a script,
so a search and a script read `Searched for 1 pattern, ran 1 script`. A script
is drawn like a command, with its code square (`󴬰`) in place of the console,
its first line and a `+N lines` count, and its wall time as the status. A search keeps Nerd Font's magnifier (`󰍉`) where another
shell command keeps its console (`󰆍`), so the glyph matches the summary's
wording. A git command carries a Devicon: diff (``), commit (``),
branch (``) and merge (``), the plain git mark (``) for any
other subcommand, and `git grep` stays a search. The GitHub CLI (`gh`) takes
the GitHub mark (``). Ordinary command and script
output stays out of the transcript. Thinking blocks follow PiG's
`hideThinkingBlock` setting: shown in the thread's italic thinking tone when it
is false, hidden when it is true, and Ctrl+T flips both together. A failed
command adds `· N failed` and shows the command, how it ended, and the last
eight lines of its output; a failed script does the same, with its `Script
error:` tail. Ctrl+O walks four modes — the folded summary, the first line of
each command, every command and script whole without its output, then every
command and script whole with its output — and shift+Ctrl+O walks them back;
each step flashes what it shows. A terminal that cannot tell shift+Ctrl+O from
Ctrl+O (no Kitty keyboard protocol) sends the same byte, so back becomes
forward there. The
first mode gives each command one row: its first line, a `+N lines` count, and
glyph-first metadata — a timer for how long it ran, a stopped timer for its
timeout, a door for its exit code and a folder tree for a cwd outside the
session — and holds back a script's later lines and a here-document's body for
the next mode. The count and those four stay on that row while it fits; when it
does not, they move to an indented row underneath and wrap rather than being
cut off. Every command line is
highlighted too — a shell command as bash, a codemode script as JavaScript —
and so is a response whose language we can name: a JSON value (what most
codemode scripts return, console block and all), a unified diff, a file a tool
read, typed by its path, or a file a shell command printed whole (`cat`, `head`,
`tail`). Everything else stays dim.

While a request is in flight the thread's live end says what the model is doing
(`● Thinking…`, `● Writing…` or `● Running…`), how long the turn has taken and
`esc to interrupt`. The dot breathes between dim and accent on a 2.6 s cycle,
and a band of light sweeps along the doing word about nine letters a second. Under it sits the command under way with its own clock, as
in FreeHand's input area; while there is no command yet the row stays blank, so
the label does not move up and down between thinking and running. The old braille `Working…` placeholder is gone; this
is FreeHand's activity line, hung off the thread by a `┆` connector and moved
from the input area to the last transcript row because PiG owns the dock.

The overlay does not capture the keyboard. PiG's editor keeps the rows at the
bottom and owns typing, Enter, history, paste and slash commands, so a paste
travels the ordinary input path instead of the overlay's focused-input queue.
When a slash command opens a host dialog (`/thinking`, `/model`, …), the overlay
steps aside so the dialog and its list are visible. Extension dialogs report
their start and end; a native selector is detected from the submitted
`/thinking`, `/model`, `/settings`, `/resume`, `/tree`, `/fork`, `/scoped-models`,
`/theme` or `/login` command, and the next key that reaches the overlay means
the selector has closed.
If PiG still closes the overlay because that queue fills, the extension mounts
it again on a fresh queue with its state intact instead of dropping back to
PiG's transcript.
The overlay ends above the editor's top border, re-measures the prompt as it
wraps, and reserves the rows of an open `/` or `@` completion list, so the
editor's frame, its menu and the footer keep the rows they draw. It takes
PageUp/PageDown for scrolling, Ctrl+O / shift+Ctrl+O for the command detail
modes and Ctrl+T for thinking visibility, and otherwise stays out of the way.

On quit, FreeHand writes its own thread to the restored terminal from
`session_shutdown`, through `/dev/tty` (or `CONOUT$`) so it precedes PiG's
resume line instead of racing the host's stdout copy. With PiG's default
`fullscreenExitOutput: transcript`, the dump starts by clearing the screen and
scrollback PiG just filled; with `resume-hint`, which dumps no transcript, it
prints without clearing. Either way the console ends with the tree the overlay
drew, not the host UI that was underneath it.

The overlay is skipped in `-p`, JSON and RPC modes, where there is no terminal
UI. `ui.go` keeps the rendered frame until the conversation, editor or width
changes, so the host's invalidation and resize frames do not rebuild the whole
transcript. Three generations keep that cache useful: the transcript rows are
kept until a message, stream, tool state, detail mode, theme or width changes;
the frame is redrawn for an activity tick, a flash or a resize; and a change
that only moves the viewport — a resized dock, a prompt that wraps to another
row, a scroll — re-slices the cached rows instead of re-rendering every turn.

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

1. Before every request, `context` returns the transcript as the model last wrote it,
   plus any message PiG appended since (the user's prompt).
2. During a turn the model edits the file with `bash`. At `turn_end` the file is
   re-read; this turn's assistant message and tool results are the tail that follows
   the edited items.
3. `turn_end` then writes the file again with those messages and the meter line.
4. If the provider rejects the edited transcript, `agent_before_settle` restores the
   last accepted version, appends a note, hides the failed reply and asks PiG for one
   more request.
5. The meter line's context figure is the prompt tokens of the request that just ran,
   or, right after an edit is adopted, a size-scaled estimate of the edited transcript
   that holds until the next request measures it:

```
[harness] turn 2 | context 9,018 / 1,048,576 tokens | total in …
[harness] turn 3 | context 9,761 → ≈2,510 (-74%) / 1,048,576 tokens | total in …
[harness] turn 4 | context 1,605 / 1,048,576 tokens | total in …
```

PiG's own session log is never edited. An edit is only in the file, which is also what
a resumed session reads — so `pig -c` continues the transcript the model left behind,
and `/tree` and `/fork` still work on PiG's log.

## What the model can and cannot do

- delete a line — that message leaves the context
- rewrite a line's content — the new content is what gets sent
- reorder lines — the send order is the file order
- add a line — sent as the role it names (`user`, `assistant`, `toolResult`, or `custom` when no role is given)
- add an image with `{"type":"image","path":"shot.png"}` — read from disk and sent as an image part
- the tool calls and results PiG produced in a turn stay adjacent: a call without its
  result gets an error result, a result without its call is dropped
- a file that does not parse, or a line that is neither text nor images, is rejected:
  the previous transcript stays in effect and the model gets a note

## Differences the harness imposes

- PiG keeps the session append-only and owns `/tree`, `/fork` and resume; the
  transcript is a working copy, not the only record (in Freehand the file is the only copy).
- PiG owns the TUI, retries, model catalog, prompt caching and the last-resort
  summarize at the window edge.
- The meter is written into the transcript rather than the branch, so `pig -p` does
  not print it. It is model-visible on the next request, as in Freehand.
- The meter and footer context figures are the extension's own, not PiG's session
  projection: `GetContextUsage()` measures PiG's session, which an edit of the transcript
  never touches. Both follow upstream's two sources instead: the last request's real
  prompt tokens, replaced after an edit by an estimate until the next request measures
  the edited transcript. This includes edits adopted at the next request, so the footer
  bar shrinks as soon as the edited transcript is sent. A resumed session starts from
  the last request in the session log instead of 0%. The footer marks the estimated
  percentage with `≈`.
- `turn` in the meter counts meter lines in the transcript. Cost and token totals
  are restored from the session log on resume; the footer's context percentage
  comes from PiG and reads 0% until the next request.
- The 120 s `bash` timeout and the 40000-char truncation are the extension's defaults,
  set in `config.json` as in Freehand's `config.json`.
- The extension registers `bash`, so two extensions that both define `bash` conflict
  (PiG reports one as failed). Freehand-on-PiG therefore wants `-ne`.

## Checked

`scripts/test.sh` (no model, no network) covers:

- an edit is adopted from the file, including a delete, a rewrite, an added line and a reorder; all ids stay unique
- a tool call without its result gets one, and an orphan result is dropped
- restoring the last accepted transcript keeps the prompt that triggered the failed request
- resuming sums the session log's assistant usage, so the footer starts at the previous cost
- an added image line is read from disk and becomes an image content block
- `bash` reports its exit code and time, kills at `timeout_s`, truncates the middle, runs in the session directory, and takes a `cwd` (absolute, relative to the session, or `~`) for another one
- the prompt resolves `{transcript_path}` and `{image_part}`; the interactive note appears only in `tui`/`rpc`
- the forced prompt carries PiG's `<cwd>` section once (from the built sections, or from the options' `cwd`), so the model knows the directory commands start in
- the meter uses Freehand's fields and format, reporting the last request's prompt tokens
  and the size-scaled estimate with its percentage drop right after an adopted edit
- the footer drops the bar, cost and hint in Freehand's order as the terminal narrows,
  uses the meter's context figure, marks an edit estimate with `≈`, shrinks when an edit
  is adopted at the next request, and starts a resumed session at the previous context
- the thread renders FreeHand's Markdown subset, strips terminal escapes, keeps the start
  and end of a prompt over 12 lines, renders a whole `<system-reminder>` message as a dim
  note rather than a prompt, and shows a failed command with its status and output
- a harness transcript-edit note renders as a `◆` context-edit line, not the raw harness text
- the activity line breathes its dot and sweeps a light band along thinking, writing and
  running, with the turn's clock and
  `esc to interrupt`; the command under way sits below it with its own clock, and its row
  is reserved while empty so the label does not jump
- a full overlay input queue remounts the UI on a fresh queue rather than leaving the session
  on PiG's transcript
- quitting prints FreeHand's whole thread into the scrollback in place of PiG's
  transcript, including turns that had scrolled out of the overlay; the dump
  clears the host transcript unless `fullscreenExitOutput` is already
  `resume-hint`
- a key that cannot start an `@` token skips the completion refresh, while one that can — `@`,
  a control key, a paste, or any key while the text already holds `@` — still refreshes; a
  skipped key still clears the empty-prompt placeholder
- a frame that only moved the viewport reuses the cached transcript rows; a changed
  transcript still redraws them

### Benchmarks

`make bench` (or `scripts/bench.sh`) runs the micro benchmarks with no model
and no network. They split the work the prompt and the thread do on the way to
a frame, so a regression shows up in the part that caused it rather than in the
whole session:

- `BenchmarkCommandKind`, `BenchmarkSummaryTextWithTools` — the folded run
  summary classifies every command on every frame. Compiling the separator
  regexp inside `commandKind` cost about 3.7 µs and 36 allocations per command
  on this machine; hoisting it to a package variable leaves 2.5 µs and 2, and
  a 20-command summary drops from 45 µs to 18 µs.
- `BenchmarkOverlayRender` — one overlay frame rebuilt for a content change, a
  live activity tick and a dock change, over a 100-turn thread: about 3.5 ms
  when the conversation changed, and well under 0.2 ms when only the activity
  line moved or the prompt wrapped to another row. Before the transcript cache,
  the last two paid the full 3.5 ms.
- `BenchmarkConversationLines`, `BenchmarkRenderBody` — a 20-turn thread with
  commands, scripts, Markdown and a table, measured as the thread rows and as
  the final frame.
- `BenchmarkMarkdownBlock`, `BenchmarkWrapStyled` — the per-message prose path.
- `BenchmarkEditorRows`, `BenchmarkCompletionRows` — the dock measurement run
  after a key, which decides whether the overlay has to redraw at all.
- `BenchmarkFindCompletion`, `BenchmarkListPaths` — the `@` completion scan,
  which runs on every key while the menu is open. On a 500-entry directory it
  reads the whole directory and allocates about 86 KB per key, so a keypress
  inside an `@` token is the most expensive local work in the prompt.

The prompt path has one host round trip less too: while the known editor text
has no `@`, a single printable key cannot open the completion token, so
`prompt-arrow` skips `GetText` and the path scan for it.

`scripts/bench.sh -bench CommandKind` narrows the run; `BENCH=RenderBody make
bench` does the same through the Makefile.

A live non-interactive run against Claude Haiku through OpenRouter exercised a
tool call: the transcript held the user prompt, the assistant `bash` call, its
`[exit 0, 0.0s]` result, the `[harness] turn 1 | …` meter, the closing reply and
the second meter line. Resuming that session read the transcript back, appended
the new prompt, continued with unique ids (`m7`–`m10`), and started the footer at
the previous `$0.0002` instead of zero.

## Build a binary

`make` builds from the checked-in extension copies, fuses them into a Piglet
Binary, signs it, and verifies it. Run `make sync` first when you want to
refresh those copies from the sibling rigs:

```sh
make                  # -> ./pig-freehand-gc
make all              # -> pig-freehand, pig-freehand-gc, pig-freehand-opencode
make freehand-opencode
make PIGLET_OUT=/tmp/fh freehand-gc
make PIG_SOURCE_ROOT=~/src/PiG PIGLET_KEY=~/.pig/freehand.key freehand-gc
```

The target names the Piglet (`<name>.yaml` in this folder); it defaults to
`freehand-gc`, and the output and checksum follow it (`pig-<name>`,
`pig-<name>.sha256`). `freehand-base.yaml` is shared source and is not built as
a shipped Binary. The Makefile also drives the other scripts: `make sync`,
`make test`, and `make clean`.

A native build compiles against the PiG source, so it needs a checkout of the
PiG tag this binary reports (`pig version`; currently v0.9.0):

```sh
git clone --depth 1 --branch v0.9.0 https://github.com/MichaelKinsy/PiG /home/admin/src/PiG
pig piglet keygen ~/.pig/freehand.key
```

The Makefile defaults to `/home/admin/src/PiG` and `~/.pig/freehand.key`, and
exits with a hint if either is missing. It removes an existing output first,
because `pig piglet build` refuses to overwrite. `--format script` needs no
source checkout and writes a launcher that runs the selected Piglet by path
(`freehand-gc.yaml`, `freehand-opencode.yaml`, or `freehand.yaml`);
`--format image` needs `pig setup container`.

### Dock height patch

PiG 0.9.0 draws its native editor-slot selectors (`/model`, `/thinking`,
`/settings`, `/tree`, `/login`, …) in the input dock, below the transcript, and
never tells an extension how tall that dock is. A full-screen overlay has to
leave those rows free; without a report it estimated the dock from the editor
text, which is still the prompt's text while a selector owns the slot, and so it
painted over the selector — or stepped aside, uncovering PiG's transcript.

`patches/pig-native-selector-prompts.patch` gives the host a `ui.getDockHeight`
call (terminal rows minus the transcript viewport) and also reports native
selectors through `ui_prompt_start`/`ui_prompt_end`. `make` applies it to
`PIG_SOURCE_ROOT` (idempotently, via `scripts/patch-pig.sh`), and the release
workflow applies it to its PiG checkout before building. The `freehand`
extension polls the dock height and always ends its frame above it, so it never
hides — not for `/tree`, not for a cancelled selector, not for a paste.

### Session replacement patch

A delegated editor component (prompt-arrow's) runs every key inside a host
call: the component calls its base editor's `handleInput`, the host handles the
key, and the reply waits until that returns. When the key submits `/new`,
`/resume`, `/fork` or `/clone`, the host starts a session replacement, whose
teardown cancels that same host call and then waits for the extension process to
exit. The process is still waiting for the call, so `/new` stops there: the
session never replaces and the UI keeps the old one.

`patches/pig-session-replacement-from-editor.patch` makes a delegated editor's
base call return on that cancellation instead of waiting for the owner loop that
is running the replacement. The work the loop already started still finishes;
only the host call that must release the extension process returns. `make`
applies it after the dock height patch, and the release workflow applies it to
its PiG checkout as well.

### Checksums

Each build also writes `<out>.sha256` beside the binary, and the script prints
the digest. The binary digest changes on every rebuild (Go links in build
metadata), so the sidecar, not the README, is the current value:

```sh
sha256sum -c pig-freehand-gc.sha256
```

For a digest that only changes when the Piglet's inputs change, use the
`piglet definition:` line that `pig piglet verify` prints (currently
`sha256:ccbcb4ff…`). That digest covers the Piglet, its base and the resolved
extensions, and is recorded inside the binary. `pig piglet verify` also prints
the per-extension component hashes.

### Publish 0.1.11

`freehand.yaml`, `freehand-gc.yaml` and `freehand-opencode.yaml` each set
`release.version: 0.1.11` and extend `freehand-base.yaml`. The checked-in release
workflow builds `linux/amd64`, `linux/arm64` and `darwin/arm64` binaries for all
three on native runners, attests them, and publishes three prefixed releases at
the same commit when the umbrella tag `v0.1.11` is pushed:

```text
freehand/v0.1.11
freehand-gc/v0.1.11
freehand-opencode/v0.1.11
```

The signing key's public half is `freehand-signing-key.pub`; the private half is
the `PIGLET_SIGNING_KEY` repository secret (and `~/.pig/freehand.key` locally).

```sh
gh secret set PIGLET_SIGNING_KEY -R docbobo/pi-freehand < ~/.pig/freehand.key
git tag v0.1.11
git push origin v0.1.11
```

A local dry run plans one release without uploading anything:

```sh
PIG_SOURCE_ROOT=/home/admin/src/PiG pig piglet publish ./freehand-gc.yaml \
  --to github --repo docbobo/pi-freehand --tag-prefix freehand-gc/ \
  --sign-key ~/.pig/freehand.key
```

Install one of them on another machine with PiG 0.9.0:

```sh
curl -fsSLO https://raw.githubusercontent.com/docbobo/pi-freehand/v0.1.11/freehand-signing-key.pub
pig piglet trust add ./freehand-signing-key.pub
pig piglet pull github:docbobo/pi-freehand/freehand-gc@0.1.8
```

Use `freehand` or `freehand-opencode` in place of `freehand-gc` for the other
variants. `pull` selects the host's target; pass `--target linux/amd64` or
`--target darwin/arm64` for another one. It prints the installed Binary's path
on its `binary:` line, and that file is what you run — `pig --piglet` does not
launch a pulled Binary. `pig piglet update freehand-gc` moves to a later release
of that Piglet.

## gc-hooks

The port is maintained in the sibling `../gc-hooks` rig and copied into
`vendor/extensions/gc-hooks` by `scripts/sync-extensions.sh`. It is a native port of
Gas City's Pi extension
`../../.pi/extensions/gc-hooks.js` (ported from sha256
`33ff458e218c91d259d7f3d9f4be579df7b22803491daf0df9b85dd621ff6f61`,
`GC_PI_HOOK_VERSION` 10). It keeps the JavaScript hook contract:

| JS event | Port | What it does |
|---|---|---|
| `session_start` | `OnSessionStart` | `gc prime --hook` with `GC_MANAGED_SESSION_HOOK=1`, `GC_HOOK_EVENT_NAME=SessionStart`; parks the output for the next agent start; mirrors the transcript |
| `session_compact` | `EventSessionCompact` | `gc prime --hook` (`PreCompact`), `gc handoff --auto "context cycle"`, mirror |
| `before_agent_start` | `EventBeforeAgentStart` | `gc hook --inject`, `gc nudge drain --inject`, `gc mail check --inject`, appended to the prompt and returned as `forceSystemPrompt` |
| `message_end`, `agent_end`, `session_shutdown` | same names | mirror the transcript |

The gc output reaches the model as the `gas_city` prompt section, set through
`systemPromptOptions.sections`. Freehand forces its own full prompt, which
discards sections, so `freehand` carries every non-base extension section into
the forced prompt, and `gc-hooks` also re-asserts its text on the final system
message in `context_with_system`. That way the priming survives whichever
extension writes the prompt last.

The transcript mirror copies the session JSONL when `GC_PI_TRANSCRIPT_DIR` is
set, or writes a header plus `ctx.GetEntries()` when the file does not exist.
Writes are atomic (temp file plus rename), and the filename uses the same
`safePiSessionID` sanitizing as `internal/sessionlog/pi_reader.go`.
`GC_BIN`, `GC_PROVIDER_SESSION_ID(_REQUIRED)` and the 30s timeout match the JS.
Failures are logged to stderr and never fail the hook.

Run it with the `freehand-gc` Piglet, or alongside anything else with `-e`:

```sh
pig -ne --approve -e vendor/extensions/gc-hooks   # hooks only
pig --piglet ./freehand-gc.yaml --approve       # Freehand rig + hooks
pig -ne --approve -e vendor/extensions/gc-hooks -p "..."
```

Unlike the JS file it is not managed by `gc hooks install`, so a `gc` upgrade
cannot overwrite it; port future hook changes by hand.

## The colors

The rig ships its own PiG theme, `.pig/themes/freehand.json`, and
`.pig/settings.json` selects it. It is Tokyo Night's hue set with the parts the
FreeHand transcript leans on re-tuned: brighter body ink, a `dim` that clears
4.5:1 on the background, and an accent that is lighter and more chromatic than
the body text, so headings and the "working…" line read as a different voice
rather than a different shade. The tree's pipes and branches are painted with
`borderMuted` and the prompt arrow with `accent`, so structure recedes and the
words lead.

To go back to the stock Tokyo Night palette, set `"theme": "tokyo-night"` in
`.pig/settings.json` (or delete the key), or run with `--theme tokyo-night`.

`freehand-base.yaml` also bundles the four Tokyo Night themes and sets the
Piglet's `settings.theme` to `tokyo-night`, so a built binary uses Tokyo Night
when no global or project setting overrides it. A source run from this folder
still uses `.pig/settings.json`'s `freehand` theme, which outranks the Piglet
default.

## The Piglet, and ignoring global settings

`freehand-base.yaml` declares the shared rig (prompt, the `freehand` extension
plus `codemode`, `prompt-arrow` and `tokyo-night` copied in by
`scripts/sync-extensions.sh`, `tools: [bash]`, no ambient discovery, and the
Tokyo Night themes). `freehand.yaml`, `freehand-gc.yaml` and
`freehand-opencode.yaml` extend it and add their provider hooks. None of
them sets a model; the model comes from global settings, project settings, or
`--model`. Run one by path:

```sh
pig --piglet ./freehand-gc.yaml --approve
```

A Piglet cannot ignore the global `~/.pig/agent/settings.json`. PiG merges that
file under the project file and the Piglet, so keys such as `enabledModels`,
`defaultModel` and global-only options still apply. The Piglet's `settings:`
block only carries UI defaults (`quietStartup`, `tuiMode`, `theme`, `markdown`).

The `freehand` extension resolves its project files (`.pig/freehand/prompt.md`
and `config.json`) from the working directory first, then from the package
directory the Piglet Binary was built from. That fallback is what lets the
binary run as a Gas City agent from the city root: without it the cwd-only
lookup misses the rig, and the harness stays inactive (PiG's default footer,
no transcript, all tools) even though the Piglet's system prompt loaded.

To run against an isolated config, point `--agent-dir` at `.agent/`. That
directory holds a minimal `settings.json` (compaction off, `defaultTools:
["bash"]`) and symlinks to the real `auth.json` and `models-store.json`, so the
isolated run keeps the logins:

```sh
pig --agent-dir ./.agent --piglet ./freehand-gc.yaml --approve
```
