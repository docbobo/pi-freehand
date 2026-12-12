# A shared transcript format module

Decision (2026-12-12): the transcript's JSONL format lives in its own Go module, `extensions/freehand-transcript`, imported by both `freehand` and `freehand-ui`. It owns the line encoder and decoder. The harness writes through `Encode`; the thread validates each line with `Decode` and shows a note for a line it cannot read.

This supersedes the deferral in ADR-0001 of a shared contract module. The deferral estimated "a few dozen lines". The copied vocabulary in `freehand-ui/contract.go` had grown to about 255 lines, and its reader had no tests, so the copy-and-keep-in-step approach stopped being cheaper than a module.

## Consequences

- A change to the file format is a change to one module and its fixture test.
- The decoder reports the line it cannot read. The thread shows that as a note instead of dropping the turn. Nothing is written back to the file, so the model's view is unchanged.
- `Encode` sorts keys alphabetically, as the harness's `marshalJS` did, so existing transcripts round-trip byte for byte.
- A third Go module joins the Piglet build. `go.mod` files reach it through a `replace` directive; the Piglet build itself has not yet been run against that layout.
