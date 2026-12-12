# Finding things in code

Prefer structural search over text search. Pick the tool by the shape of the
question, not by habit. Never use `grep`/`fgrep`; use `rg` for text.

| Question | Tool |
| --- | --- |
| "Which extension owns this behaviour?" | the extensions table below |
| "Where does this word/string/file live?" | `rg` |
| "What is this file called?" | `fd` |
| "What is the tree shape to depth N?" | `fd -d N -E .git`, not `find` |
| "What is in this directory, with sizes and modes?" | `ls -la` (or `fd -d 1 -x ls -ld`) |
| "Every place this field is read or written?" | `semgrep` |
| "Which branches/guards touch this condition?" | `semgrep` |
| "Only inside this function/type, and not in tests?" | `semgrep` |
| "Every assignment, call, or declaration of this shape?" | `ast-grep` |
| "Where is this type/function/field declared?" | `ast-grep` |
| "When did this behaviour change, and why?" | `git log -S`, `git show` |
| "What is in this binary?" | `strings -a` |
| "How does this 80-line function work?" | `sed -n 'A,Bp'` after locating it |

## The extensions

Five Go extensions live in this rig, each its own module with the conventional
`func Extension() *sdk.Extension` factory. Two are authored here, under
`extensions/`; three are vendored copies under `vendor/extensions/`. Start here
before searching the tree.

| Extension | Where | What it provides | Loaded by |
| --- | --- | --- | --- |
| `freehand` | `extensions/freehand` | The rig's purpose: forced FreeHand prompt, `bash` tool, editable transcript, footer, and the full-screen tree UI. `ui.go` is the large one (~3,000 lines); the README's Files table maps the rest. | every Piglet, and plain `pig` |
| `prompt-arrow` | `extensions/prompt-arrow` | The `› ` prompt gutter with aligned continuation lines, the empty-prompt placeholder, and `@` file completion. | all Piglets, via `freehand-base` |
| `tokyo-night` | `vendor/extensions/tokyo-night` | Embeds the four Tokyo Night theme JSONs, installs missing ones under `<config>/agent/themes/`, restores the selected variant, and adds `/tokyo-night`. The four themes are also declared as resources in `freehand-base.yaml`. | all Piglets, via `freehand-base` |
| `gc-hooks` | `vendor/extensions/gc-hooks` | Native port of Gas City's `gc-hooks.js`, hook for hook: prime, handoff, injected nudges and unread mail, plus transcript mirroring. | `freehand-gc`, `freehand-opencode` |
| `opencode-console` | `vendor/extensions/opencode-console` | Connects an OpenCode workspace: model catalogs, instructions, skills, remote MCP servers, policy checks, console watches, and `/opencode-console`. | `freehand-opencode` |

`codemode` also appears in `freehand-base.yaml`, but it ships with PiG and has
no directory here.

`freehand` and `prompt-arrow` are authored in this rig. The other three are
copies: `tokyo-night` and `opencode-console` from `../pig-extensions/`, and
`gc-hooks` from `../gc-hooks/.pig/extensions/gc-hooks`. Edit a copy in its
source rig and run `make sync`; anything under `vendor/extensions/` is
overwritten wholesale. `make test` runs every module's tests against the SDK
of the PiG checkout at `PIG_SOURCE_ROOT`, falling back to the staged SDK of the
running `pig`.

The FreeHand prompt exists twice: `.pig/freehand/prompt.md` (what a Piglet
reads at runtime) and `extensions/freehand/assets/prompt.md` (embedded so
a standalone Binary still has it). Keep the two byte-identical.

## `rg` — discovery and free text

Use it when you do not yet know the syntax you are looking for, and for
material with no AST: Markdown, YAML, JSON, README tables, error strings,
generated files, `.git` history via `git log -S`.

- Exclude tests early: `--glob '!*_test.go'`.
- `rg` skips hidden and git-ignored paths during traversal. The code lives in
  the visible `extensions/` and `vendor/` trees, so a plain `rg` finds it. What
  `rg` misses is the rig's configuration under `.pig/`. Naming that path
  explicitly works (`rg pattern .pig`), and so does `--hidden` — not
  `--no-ignore`, since `.pig/` is hidden but tracked (`git check-ignore
  .pig/settings.json` exits 1, so `.pig/sessions/` is ignored on its own). In
  this tree `rg -l freehand .` finds 22 files and `rg -l --hidden freehand .`
  finds 27; the five extra are `.pig/` config and docs.

## `fd` — names and tree shape

`fd` is the default for "what is this called" and "what is the shape of this
tree". It hides hidden paths by default, as `rg` does, so an unqualified
`fd -e go` finds all 24 extension Go files and skips only the config under
`.pig/`. Add `-H` when the config matters.

- `fd -d 2 -E .git` replaces `find . -maxdepth 2 -not -path './.git*'`.
- `fd` prints names only, never metadata. For sizes, modes and mtimes use
  `ls -la`; for a whole level in one shot, `fd -d 1 -x ls -ld`.
- Keep `find` for expressions `fd` cannot express: `-newer`, `-perm`,
  `-empty`, and compound `-and`/`-or` predicates.

## `ast-grep` — fast, exact node shapes

Best for declarations and statement-level shapes; roughly 10x faster than
semgrep on this tree.

```sh
ast-grep run -p '$X.Sections = $Y' -l go --globs '!*_test.go' .
ast-grep run -p 'type $T struct { $$$F }' -l go .
ast-grep run -p 'func ($R *$T) $N($$$A) { $$$B }' -l go .
ast-grep run -p 'func $N($$$A) $R { $$$B }' -l go .   # with a return value
```

Limits, all of which fail silently with zero matches:

- Patterns are parsed as statements. Bare expressions (`$S.field`,
  `Key: $V`) are ERROR nodes; match the enclosing statement or use a rule
  file with `kind:`.
- Signatures need the shape: a pattern without `$R` misses every function
  that returns something, and one with `$R` misses void functions.
- Calls need their receiver: `$X.$M($$$A)`, not `$M($$$A)`.
- Field access is `field_identifier`, not `identifier`; a rule on
  `kind: identifier` will not see `s.field`.
- `--globs`, not `--glob`. `-A/-B/-C` give surrounding lines; `--json`
  gives exact ranges for a follow-up `sed`.

## `semgrep` — use sites and scoping

Best for "everywhere this field appears" and for multi-clause questions;
it matches expressions anywhere, including inside `else if`, call arguments
and assignments.

```sh
semgrep scan -e '$S.defaultSystemPrompt' --lang go --exclude '*_test.go' coding
semgrep scan -e '$X.EmitBeforeAgentStart(...)' --lang go --exclude '*_test.go' coding
```

Scope with rule files:

```yaml
rules:
  - id: setter
    languages: [go]
    message: sets the prompt mode
    severity: INFO
    patterns:
      - pattern-inside: |
          func ($R *$T) $N(...) { ... }
      - pattern: $S.defaultSystemPrompt = $V
```

Limits:

- `metavariable-regex` is a **full match**: use `.*name.*`, not `name`.
- Rule files require `message:` and `severity:`.
- Function patterns need the right variant: `func $N(...) $R { ... }` for
  plain functions, `func ($R *$T) $N(...) { ... }` for methods.
- It cannot match struct field declarations with `-e`; use `ast-grep`.
- It obeys `.semgrepignore` and skips files >1 MB — check the scan summary
  before trusting a zero result.
- Slower (1–2 s here, much more for broad patterns) and can report the same
  line twice; dedupe.
- No docs, YAML or binaries.

## Reading code

Locate first, then read only the range: `semgrep`/`ast-grep` for the line
number, `sed -n 'A,Bp'` for the body, `-A/-B/-C` when a few lines suffice.
Do not `cat` a 2000-line file to find one function.

## Cross-check

Both structural tools return success with zero findings when a pattern is
subtly wrong. Treat an empty or surprisingly small result as a bug in the
query: rerun with `rg` or a looser pattern before believing it.

## Parallel tool execution

When the questions are independent, ask them at once. One tool call per
`rg`/`fd`/`semgrep` invocation spends a whole turn per query; a single
`codemode` script runs them together and hands the model one filtered result.

Use `codemode` for this, not repeated direct calls:

```js
const queries = [
  "rg -n 'func Extension\\(' --glob 'extensions/**/*.go'",
  "rg -n 'func Extension\\(' --glob 'vendor/extensions/**/*.go'",
  "rg -n 'func Extension\\(' --glob 'extensions/**/*_test.go'",
];
const results = await Promise.all(queries.map((command) => tools.bash({ command })));
return results.map((text, i) => ({
  query: queries[i],
  hits: text.replace(/(?:^|\n)\[(?:exit \d+|killed after)[^\n]*\]$/, "").trim().split("\n").filter(Boolean).slice(0, 5),
}));
```

- Keep the `queries` array and the results in one order, so result `i` belongs
  to query `i`; zip them back together instead of returning bare output.
- Here `bash` resolves to the command's text, ending in a `[exit N, Xs]` line
  (or `[killed after Ns timeout]`). A command that fails still resolves with
  the error text and a non-zero exit: strip the tail before splitting lines,
  and read it to tell "no matches" from "the command broke". PiG's own `bash`
  tool instead resolves to `{ output, exit_code, ... }`; adapt if this rig
  ever drops its own.
- Filter inside the script. Trim, dedupe, or keep only the first few matches,
  so the model sees a summary rather than every hit. `max_output_tokens` trims
  long output but does not make it useful.
- `Promise.all` rejects on the first call that fails, and the rest are
  cancelled. For tools that reject rather than return an error — `read` on a
  missing file, MCP calls with `isError` — use `Promise.allSettled` and report
  each rejection's `message`.
- Parallelize only independent work. A pattern chosen from an earlier result
  stays sequential; follow-up `sed -n 'A,Bp'` reads over ranges you already
  have can go together in a second script.

The saving is turns: five searches in one script cost one turn and one result,
where five separate calls cost five.

## No ad-hoc Python

A turn's own data wrangling — parsing `gh` or `gc` JSON, filtering a tool's
output, joining results from several calls — belongs in a `codemode` script,
not a `python3 -c` one-liner or a `python3 - <<'PY'` heredoc inside `bash`.

- A single field is `jq -r '.field'`.
- A loop, a join, or a filter across results is one `codemode` script that
  calls the tools and returns only what it prints.
- Python belongs only in checked-in scripts and tests where it is already the
  language. Do not add a new Python file or heredoc for work that runs once.
