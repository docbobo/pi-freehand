package freehandui

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// benchThread builds a thread the size of a long working session: each turn
// has a prompt, two prose blocks, two shell runs and a codemode script, with
// their results folded into the runs.
func benchThread(turns int) *uiState {
	u := newUIState()
	for t := 0; t < turns; t++ {
		id := func(n int) string { return fmt.Sprintf("call-%d-%d", t, n) }
		command := func(n int) string {
			if n%2 == 0 {
				return "rg -n 'func Benchmark' --glob '*.go' ."
			}
			return "go test ./... 2>&1 | tail -20"
		}
		u.turns = append(u.turns, uiTurn{
			HasUser: true,
			Prompt:  fmt.Sprintf("Turn %d: run the checks and tell me what changed in the parser.", t),
			Messages: []uiMessage{
				{Role: "assistant", Blocks: []uiBlock{
					{Kind: "thinking", Text: "The parser fixture still expects the old token."},
					{Kind: "text", Text: benchProse},
					{Kind: "toolCall", ID: id(0), Name: "bash"},
					{Kind: "toolCall", ID: id(1), Name: "bash"},
					{Kind: "toolCall", ID: id(2), Name: "codemode"},
				}},
				{Role: "assistant", Blocks: []uiBlock{
					{Kind: "text", Text: benchMarkdown},
					{Kind: "toolCall", ID: id(3), Name: "bash"},
				}},
			},
			Done: true,
			Took: time.Duration(20+t) * time.Second,
		})
		for n := 0; n < 3; n++ {
			u.tools[id(n)] = commandRun{
				Name:     "bash",
				Command:  command(n),
				Result:   strings.Join(benchOutput, "\n") + "\n[exit 0, 0.2s]",
				Done:     true,
				Duration: 200 * time.Millisecond,
			}
		}
		u.tools[id(2)] = commandRun{
			Name:     "codemode",
			Command:  "const hits = await tools.bash({ command: \"rg -n parser\" }); return hits;",
			Result:   "Script completed in 1.2s\n\nOutput:\n{\"hits\":3}",
			Done:     true,
			Duration: 1200 * time.Millisecond,
		}
		u.tools[id(3)] = commandRun{
			Name:     "bash",
			Command:  "git diff --stat",
			Result:   " parser.go | 12 ++++++------\n[exit 0, 0.1s]",
			Done:     true,
			Duration: 100 * time.Millisecond,
		}
	}
	return u
}

const benchProse = "I'll run the suite and look at the failures. The fixture still expects the old token, so the two failing cases are in the parser rather than the lexer. I'll read the range first, then rewrite the expectation and re-run."

const benchMarkdown = `## Test results

Two tests fail in the parser; the fixture still expects the old token.

- ` + "`parser_test.go`" + ` expects ` + "`ident`" + ` for the new keyword
- ` + "`lexer_test.go`" + ` passes unchanged

> The token split is the only behavioural change.

| Case | Want | Got |
| --- | --- | --- |
| keyword | ident | keyword |
| symbol | ident | ident |
`

var benchOutput = []string{
	"ok  	example.com/parser	0.021s",
	"--- FAIL: TestKeyword (0.00s)",
	"    parser_test.go:42: got keyword, want ident",
	"FAIL",
}

func BenchmarkCommandKind(b *testing.B) {
	for _, tc := range []struct{ name, command string }{
		{"simple", "rg -n 'func Benchmark' --glob '*.go' ."},
		{"pipeline", "cd /tmp && cat a.go | head -20"},
		{"write", "sed -i 's/old/new/' parser.go"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = commandKind(tc.command)
			}
		})
	}
}

func BenchmarkSummaryTextWithTools(b *testing.B) {
	commands := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		switch i % 4 {
		case 0:
			commands = append(commands, "rg -n parser .")
		case 1:
			commands = append(commands, "cat parser.go")
		case 2:
			commands = append(commands, "ls -la")
		default:
			commands = append(commands, "go test ./...")
		}
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = summaryTextWithTools(commands, 2, 0, false)
	}
}

func BenchmarkWrapStyled(b *testing.B) {
	u := newUIState()
	text := strings.Repeat("The fixture still expects the old token, and the parser is the only place that names it. ", 8)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = u.md().wrapStyled(uiBranch, uiPipe, text, 100)
	}
}

func BenchmarkMarkdownBlock(b *testing.B) {
	u := newUIState()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = u.md().markdownBlock(uiBranch, uiPipe, benchMarkdown, 100, nil)
	}
}

func BenchmarkEditorRows(b *testing.B) {
	text := strings.Repeat("A prompt line that wraps at the terminal width and keeps going. ", 20)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = editorRows(text, 97, 20)
	}
}

func BenchmarkCompletionRows(b *testing.B) {
	// An @-token keeps the completion menu open while the user types.
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = completionRows("read extensions/freehand/ui.go and add @ui")
	}
}

func BenchmarkConversationLines(b *testing.B) {
	u := benchThread(20)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = u.conversationLines(100)
	}
}

func BenchmarkRenderBody(b *testing.B) {
	u := benchThread(20)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = u.renderBody(100, 40)
	}
}

// BenchmarkOverlayRender measures the frame Render builds from the live
// state. A content change re-renders every turn; a geometry-only change (the
// prompt wrapping to another row, a resize, a scroll) must reuse the cached
// transcript.
func BenchmarkOverlayRender(b *testing.B) {
	for _, tc := range []struct {
		name   string
		change func(u *uiState)
	}{
		{"content", func(u *uiState) { u.touch() }},
		{"live", func(u *uiState) { u.touchLive() }},
		{"dock", func(u *uiState) {
			u.mu.Lock()
			u.dock.rows++
			u.cache.invalidate(geometryChanged)
			u.mu.Unlock()
		}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			u := benchThread(100)
			u.mount = 1
			u.width, u.height = 120, 40
			u.running, u.phase, u.runStart = true, "thinking", time.Now()
			c := &overlayComponent{u: u, mount: 1}
			c.Render(120)
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				tc.change(u)
				_ = c.Render(120)
			}
		})
	}
}
