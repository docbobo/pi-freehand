# pig-freehand

FreeHand's harness and its terminal face, rebuilt as a PiG Piglet.

## Language

**Harness**:
FreeHand's non-visual behavior: the forced prompt, the bash tool, the context block and the transcript. It runs headless as well as under the terminal face.
_Avoid_: backend, core, engine

**Transcript**:
The editable conversation file the model may rewrite, and the in-memory version of it that is sent to the provider.
_Avoid_: history, log, session file

**Transcript format**:
The JSONL shape of one **Transcript** line: its id, role, content and the custom or tool-result fields the thread reads. It lives in one module, shared by the harness writer and the thread reader.
_Avoid_: schema, file format, wire format

**Thread**:
The conversation as it is drawn: turns of prompts and replies, streamed text, command runs and their folded output.
_Avoid_: transcript (when the drawn form is meant), conversation view

**Overlay**:
The full-screen region the thread occupies above the host's editor and footer.
_Avoid_: screen, viewport, window

**Dock**:
The rows the host's editor and footer occupy below the **Overlay**: the editor's borders and visible content, an open completion list, and the footer.
_Avoid_: editor area, input area

**Command run**:
One shell command or codemode script as the thread shows it: its glyph, working directory, timing, ending and output.
_Avoid_: tool call (a command run is the drawn subset), execution

**Prompt input**:
The editable prompt line: its buffer, cursor, history and the quit arming. The host editor displays it; the thread does not.
_Avoid_: editor (the host owns that), input box

**Prompt gutter**:
The `› ` mark and the placeholder around the host editor, including `@` file completion.
_Avoid_: prompt arrow, prompt chrome

**Skill activation**:
One prompt band that names a loaded skill: the book glyph, the skill's name and the words the person added, whether it arrived as the typed command or as the expanded message.
_Avoid_: skill prompt, skill block
