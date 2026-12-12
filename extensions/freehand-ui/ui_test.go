package freehandui

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
	sdktui "github.com/Pi-in-Go/PiG/extensions/sdk/tui"
)

func TestCommandKind(t *testing.T) {
	cases := map[string]string{
		"grep -n freehand README.md":  "search",
		"git grep foo":                "search",
		"cat README.md":               "read",
		"head -20 ui.go":              "read",
		"ls -la":                      "list",
		"tree .":                      "list",
		"echo hi":                     "run",
		"cat > out.txt <<EOF":         "run",
		"cd /tmp && ls":               "list",
		"cd /tmp; rg foo":             "search",
		`printf "one\ntwo\n" | wc -l`: "run",
		"git status":                  "run",
	}
	for command, want := range cases {
		if got := commandKind(command); got != want {
			t.Errorf("commandKind(%q) = %q, want %q", command, got, want)
		}
	}
}

func TestSummaryText(t *testing.T) {
	cases := []struct {
		commands []string
		active   bool
		want     string
	}{
		{[]string{"grep -n x README.md", "cat README.md", "ls"}, false, "Searched for 1 pattern, read 1 file, listed 1 directory"},
		{[]string{"echo one", "echo two", "echo three"}, false, "Ran 3 shell commands"},
		{[]string{"echo one"}, true, "Running 1 shell command…"},
		{[]string{"ls", "cat a", "rg b", "echo c"}, true, "Searching for 1 pattern, reading 1 file, listing 1 directory, running 1 shell command…"},
		{[]string{"echo one", "echo two"}, false, "Ran 2 shell commands"},
	}
	for _, tc := range cases {
		if got := summaryText(tc.commands, tc.active); got != tc.want {
			t.Errorf("summaryText(%v, %v) = %q, want %q", tc.commands, tc.active, got, tc.want)
		}
	}
}

func TestFormatTook(t *testing.T) {
	cases := map[time.Duration]string{
		0:                      "0s",
		400 * time.Millisecond: "0s",
		600 * time.Millisecond: "0s",
		58 * time.Second:       "58s",
		60 * time.Second:       "1m 00s",
		63 * time.Second:       "1m 03s",
		3600 * time.Second:     "1h 00m",
	}
	for took, want := range cases {
		if got := formatTook(took); got != want {
			t.Errorf("formatTook(%v) = %q, want %q", took, got, want)
		}
	}
}

func TestCommandStatusParts(t *testing.T) {
	cases := []struct{ status, took, ending string }{
		{"2.0s", "2.0s", ""},
		{"exit 1 · 2.0s", "2.0s", "1"},
		{"failed · 0.1s", "0.1s", "failed"},
		{"killed after 120s timeout", "", "killed after 120s timeout"},
		{"", "", ""},
	}
	for _, c := range cases {
		if took, ending := commandStatusParts(c.status); took != c.took || ending != c.ending {
			t.Errorf("commandStatusParts(%q) = %q, %q; want %q, %q", c.status, took, ending, c.took, c.ending)
		}
	}
}

func TestMeterSeconds(t *testing.T) {
	if got, ok := meterSeconds("[harness] turn 2 | context 1,817 / 1,048,576 tokens | total in 1,732 (cached 1,280) out 198 | $0.00 | 0.1 min elapsed"); !ok || got != 6*time.Second {
		t.Fatalf("meterSeconds = %v, %v, want 6s, true", got, ok)
	}
	if _, ok := meterSeconds("no meter here"); ok {
		t.Fatal("meterSeconds accepted text without a meter")
	}
}

func TestConversationRendering(t *testing.T) {
	u := newUIState()
	u.hideThinking = true
	u.turns = []uiTurn{{
		HasUser: true,
		Prompt:  "Run echo hi with bash, then say done.",
		Messages: []uiMessage{
			{Role: "assistant", Blocks: []uiBlock{
				{Kind: "thinking", Text: "hidden"},
				{Kind: "text", Text: "I'll run the command."},
				{Kind: "toolCall", ID: "call-1", Name: "bash", Args: map[string]any{"command": "echo hi"}},
			}},
			{Role: "toolResult", ToolCall: "call-1", Blocks: []uiBlock{{Kind: "text", Text: "hi\n[exit 0, 0.0s]"}}},
			{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: "done"}}},
		},
		Done: true,
		Took: time.Second,
	}}
	u.tools["call-1"] = commandRun{Done: true}

	lines := stripANSI(strings.Join(u.conversationLines(80), "\n"))
	joined := lines
	for _, want := range []string{
		" › Run echo hi with bash, then say done.",
		" ├─ I'll run the command.",
		" ├─ Ran 1 shell command",
		" ├─ done",
		" ╰─ ✓ Worked for 1s",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("conversation missing %q:\n%s", want, joined)
		}
	}
	for _, unwanted := range []string{"hidden", "hi\n[exit", "toolResult"} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("conversation shows %q:\n%s", unwanted, joined)
		}
	}
}

func TestThinkingBlocksFollowSetting(t *testing.T) {
	render := func(hide, streaming bool) string {
		u := newUIState()
		u.hideThinking = hide
		u.turns = []uiTurn{{HasUser: true, Prompt: "explain"}}
		blocks := []uiBlock{
			{Kind: "thinking", Text: "reasoning about the fixture"},
			{Kind: "text", Text: "answer"},
		}
		if streaming {
			u.streaming = &uiMessage{Role: "assistant", Blocks: blocks}
		} else {
			u.turns[0].Messages = []uiMessage{{Role: "assistant", Blocks: blocks}}
		}
		return stripANSI(strings.Join(u.snapshot().conversationLines(80), "\n"))
	}
	for _, streaming := range []bool{false, true} {
		if got := render(true, streaming); strings.Contains(got, "reasoning about the fixture") {
			t.Errorf("hidden thinking is shown (streaming %v):\n%s", streaming, got)
		}
		got := render(false, streaming)
		if !strings.Contains(got, "reasoning about the fixture") {
			t.Errorf("visible thinking is missing (streaming %v):\n%s", streaming, got)
		}
		if !strings.Contains(got, "answer") {
			t.Errorf("thinking hides the reply (streaming %v):\n%s", streaming, got)
		}
	}
}

func TestLoadedTranscriptShowsThinking(t *testing.T) {
	path := t.TempDir() + "/transcript.jsonl"
	entry := `{"role":"assistant","content":[{"type":"thinking","thinking":"loaded thought"},{"type":"text","text":"answer"}]}` + "\n"
	if err := os.WriteFile(path, []byte(entry), 0o644); err != nil {
		t.Fatal(err)
	}
	u := newUIState()
	u.hideThinking = false
	u.loadTranscript(path)
	got := stripANSI(strings.Join(u.conversationLines(80), "\n"))
	if !strings.Contains(got, "loaded thought") || !strings.Contains(got, "answer") {
		t.Fatalf("loaded transcript lost its thinking or reply:\n%s", got)
	}
}

func TestExitDumpRendersTheWholeThread(t *testing.T) {
	u := newUIState()
	u.width = 60
	u.scroll = 20
	u.turns = []uiTurn{
		{HasUser: true, Prompt: "the first prompt", Done: true, Took: time.Second},
		{HasUser: true, Prompt: "the last prompt", Done: true, Took: time.Second},
	}
	var out bytes.Buffer
	if err := u.writeExitDump(&out, true); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "\x1b[3J\x1b[H\x1b[2J") {
		t.Fatalf("replacing exit dump did not clear the host transcript: %q", out.String())
	}
	got := stripANSI(out.String())
	for _, want := range []string{"the first prompt", "the last prompt"} {
		if !strings.Contains(got, want) {
			t.Errorf("exit dump lost %q:\n%s", want, got)
		}
	}
	for _, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
		if width := sdktui.VisibleWidth(line); width > 60 {
			t.Errorf("exit dump line is %d cells wide, want at most 60: %q", width, line)
		}
	}
}

func TestExitDumpWithoutReplacementKeepsTheScreen(t *testing.T) {
	u := newUIState()
	u.width = 60
	u.turns = []uiTurn{{HasUser: true, Prompt: "kept prompt", Done: true, Took: time.Second}}
	var out bytes.Buffer
	if err := u.writeExitDump(&out, false); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(out.String(), "\x1b[3J") {
		t.Fatalf("an exit dump that should not replace the transcript cleared it: %q", out.String())
	}
	if !strings.Contains(stripANSI(out.String()), "kept prompt") {
		t.Fatalf("exit dump lost the thread: %q", out.String())
	}
}

func TestConversationRendersActiveRun(t *testing.T) {
	u := newUIState()
	u.running = true
	u.turns = []uiTurn{{
		HasUser: true,
		Prompt:  "list the files",
		Messages: []uiMessage{
			{Role: "assistant", Blocks: []uiBlock{{Kind: "toolCall", ID: "call-2", Name: "bash", Args: map[string]any{"command": "ls"}}}},
		},
	}}
	u.tools["call-2"] = commandRun{}
	joined := strings.Join(u.conversationLines(80), "\n")
	if !strings.Contains(joined, " ├─ Listing 1 directory…") {
		t.Fatalf("active run summary missing:\n%s", joined)
	}
	if strings.Contains(joined, "Worked for") {
		t.Fatalf("active run has a receipt:\n%s", joined)
	}
}

func TestActivityLineWhileWaiting(t *testing.T) {
	u := newUIState()
	u.running = true
	u.phase = "thinking"
	u.runStart = time.Now()
	u.turns = []uiTurn{{HasUser: true, Prompt: "list the files"}}

	joined := stripANSI(strings.Join(u.conversationLines(80), "\n"))
	if !strings.Contains(joined, "● Thinking…") || !strings.Contains(joined, "esc to interrupt") {
		t.Fatalf("waiting request shows no FreeHand activity line:\n%s", joined)
	}

	// The line stays while text streams: in FreeHand it lives in the input
	// area, so it reports what the model is doing and for how long.
	u.phase = "writing"
	u.streaming = &uiMessage{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: "Looking"}}}
	joined = stripANSI(strings.Join(u.conversationLines(80), "\n"))
	if !strings.Contains(joined, "● Writing…") {
		t.Fatalf("activity line does not say the model is writing:\n%s", joined)
	}

	// A running tool names it in the activity line and shows the command.
	u.streaming = nil
	u.phase = "tool"
	u.activeTool = "call-9"
	u.tools["call-9"] = commandRun{Name: "bash", Command: "go test ./...", Started: time.Now()}
	joined = stripANSI(strings.Join(u.conversationLines(80), "\n"))
	if !strings.Contains(joined, "● Running…") || !strings.Contains(joined, "󰆍  go test ./...") {
		t.Fatalf("activity line does not show the running command:\n%s", joined)
	}
	connector, activity, command := strings.Index(joined, "\n ┆\n"),
		strings.Index(joined, "● Running…"), strings.Index(joined, "󰆍  go test ./...")
	if !(connector < activity && activity < command) {
		t.Fatalf("running command is not under the activity line:\n%s", joined)
	}
}

func TestInputEditing(t *testing.T) {
	u := newUIState()
	u.handleInput("a")
	u.handleInput("b")
	u.handleInput("c")
	if got := string(u.input); got != "abc" {
		t.Fatalf("input = %q, want abc", got)
	}
	u.handleInput("\x1b[D") // left
	u.handleInput("X")
	if got := string(u.input); got != "abXc" {
		t.Fatalf("after left insert = %q, want abXc", got)
	}
	u.handleInput("\x7f") // backspace
	if got := string(u.input); got != "abc" {
		t.Fatalf("after backspace = %q, want abc", got)
	}
	u.handleInput("\x1b[D")
	u.handleInput("\x1b[3~") // delete
	if got := string(u.input); got != "ac" {
		t.Fatalf("after delete = %q, want ac", got)
	}
}

func TestLongInputWraps(t *testing.T) {
	u := newUIState()
	u.input = []rune(strings.Repeat("0123456789", 10))
	u.cursor = 50
	lines := u.inputLines(60, 24)
	if len(lines) != 2 {
		t.Fatalf("100-char prompt drew %d rows, want 2", len(lines))
	}
	for i, line := range lines {
		if got := sdktui.VisibleWidth(line); i == 0 && got != 60 {
			t.Fatalf("first row uses %d cells, want 60", got)
		}
	}
	if !strings.Contains(lines[0], "\x1b[7m") {
		t.Fatalf("cursor row is not the first: %q", lines)
	}
	if held := sdktui.VisibleWidth(lines[0]) - sdktui.VisibleWidth(uiInputMark) + sdktui.VisibleWidth(lines[1]) - 3; held != 100 {
		t.Fatalf("wrapped rows hold %d cells of text, want 100", held)
	}
}

func TestMultiLineInput(t *testing.T) {
	u := newUIState()
	for _, key := range []string{"a", "\n", "b", "\x1b[200~c\nd\x1b[201~"} {
		u.handleInput(key)
	}
	if got := string(u.input); got != "a\nbc\nd" {
		t.Fatalf("input = %q, want %q", got, "a\nbc\nd")
	}
	u.mu.Lock()
	u.width = 60
	lines := u.inputLines(60, 24)
	u.mu.Unlock()
	if len(lines) != 3 {
		t.Fatalf("editor drew %d rows for 3 lines", len(lines))
	}
	if strings.Contains(lines[0], "\x1b[7m") || !strings.Contains(lines[2], "\x1b[7m") {
		t.Fatalf("cursor is not on the last line: %q", lines)
	}
	if !strings.HasPrefix(lines[2], "   d") {
		t.Fatalf("last row = %q", lines[2])
	}
}

func TestCursorMovesBetweenLines(t *testing.T) {
	u := newUIState()
	u.input = []rune("abcdef\nghij")
	u.cursor = len(u.input)
	u.width = 60
	u.moveCursorVertical(-1)
	if u.cursor != 4 {
		t.Fatalf("up from line 2 col 4 put the cursor at %d, want 4", u.cursor)
	}
	u.moveCursorVertical(1)
	if u.cursor != len(u.input) {
		t.Fatalf("down put the cursor at %d, want %d", u.cursor, len(u.input))
	}
	u.cursor = 0
	u.handleInput("\x1b[H") // Home
	if u.cursor != 0 {
		t.Fatalf("home = %d", u.cursor)
	}
}

func TestScrollingReachesEarlierLines(t *testing.T) {
	u := newUIState()
	for i := 0; i < 30; i++ {
		u.turns = append(u.turns, uiTurn{HasUser: true, Prompt: "turn " + itoa(i), Done: true})
	}
	bottom := strings.Join(u.render(80, 10), "\n")
	if !strings.Contains(bottom, "turn 29") || strings.Contains(bottom, "turn 20") {
		t.Fatalf("bottom viewport did not show the latest turn:\n%s", bottom)
	}
	u.scrollUp(21)
	older := strings.Join(u.render(80, 10), "\n")
	if strings.Contains(older, "turn 29") || !strings.Contains(older, "turn 23") {
		t.Fatalf("scrolled viewport did not show an earlier turn:\n%s", older)
	}
}

func TestFailedCommandAddsCount(t *testing.T) {
	u := newUIState()
	u.turns = []uiTurn{{
		HasUser: true,
		Prompt:  "run a failing command",
		Messages: []uiMessage{
			{Role: "assistant", Blocks: []uiBlock{{Kind: "toolCall", ID: "bad", Name: "bash", Args: map[string]any{"command": "false"}}}},
			{Role: "toolResult", ToolCall: "bad", Failed: true},
			{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: "It failed."}}},
		},
	}}
	u.tools["bad"] = commandRun{Done: true, Error: true}
	joined := strings.Join(u.conversationLines(80), "\n")
	if !strings.Contains(joined, " ├─ Ran 1 shell command · 1 failed") {
		t.Fatalf("failed count missing:\n%s", joined)
	}
}

func TestSummaryCountsOtherTools(t *testing.T) {
	if got := summaryTextWithTools([]string{"ls"}, 0, 1, false); got != "Listed 1 directory, used 1 tool" {
		t.Fatalf("summary = %q", got)
	}
}

func TestCtrlCTwiceQuits(t *testing.T) {
	u := newUIState()
	if quit := u.handleInput("\x03"); quit {
		t.Fatal("first ctrl+c quit")
	}
	if quit := u.handleInput("\x03"); !quit {
		t.Fatal("second ctrl+c did not quit")
	}
	if !u.quit {
		t.Fatal("quit flag not set")
	}
}

func TestQuitCommand(t *testing.T) {
	u := newUIState()
	u.input = []rune("/quit")
	u.cursor = len(u.input)
	if done := u.handleInput("\r"); !done {
		t.Fatal("/quit did not close the overlay")
	}
	if !u.quit {
		t.Fatal("quit flag not set")
	}
	if len(u.turns) != 0 {
		t.Fatal("/quit was recorded as a user turn")
	}
}

func TestOverlayBodyLeavesHostDockRows(t *testing.T) {
	u := newUIState()
	u.height = 20
	// Default dock: the editor's top border, one content row, its bottom
	// border and the footer.
	if got := len(u.renderBody(80, 20)); got != 16 {
		t.Fatalf("overlay body rows = %d, want 16: the host dock owns the last 4", got)
	}
	u.dock.rows = 6 // a three-line prompt: two more content rows
	if got := len(u.renderBody(80, 20)); got != 14 {
		t.Fatalf("overlay body rows = %d, want 14", got)
	}
}

func TestEditorRowsFollowsWrappingAndTheVisibleWindow(t *testing.T) {
	if got := editorRows("", 60, 5); got != 1 {
		t.Fatalf("empty editor rows = %d, want 1", got)
	}
	if got := editorRows("a\nb\nc", 60, 5); got != 3 {
		t.Fatalf("three lines = %d, want 3", got)
	}
	if got := editorRows(strings.Repeat("x", 120), 60, 5); got != 2 {
		t.Fatalf("120 cells at width 60 = %d rows, want 2", got)
	}
	if got := editorRows(strings.Repeat("x", 60*20), 60, 9); got != 9 {
		t.Fatalf("long prompt = %d rows, want the 9-row window", got)
	}
}

func TestScrollClampsWhenContentShrinks(t *testing.T) {
	u := newUIState()
	u.mount = 1
	u.width, u.height = 80, 20
	u.turns = []uiTurn{{
		HasUser:  true,
		Messages: []uiMessage{{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: strings.Repeat("line\n", 100)}}}},
	}}
	c := &overlayComponent{u: u, mount: 1}
	u.scroll = 500 // the expanded transcript was scrolled far up
	first := c.Render(80)
	if u.scroll >= 500 {
		t.Fatalf("scroll stayed outside the shorter transcript: %d", u.scroll)
	}
	// The old bug: the stored offset stayed out of range, so scrolling down
	// drew the same clamped frame and the view appeared frozen.
	u.scrollDown(1)
	second := c.Render(80)
	if slices.Equal(first, second) {
		t.Fatal("scrolling after the transcript shrank did not redraw")
	}
}

func TestFenceAt(t *testing.T) {
	cases := []struct {
		line, marker, lang string
		ok                 bool
	}{
		{"```yaml", "```", "yaml", true},
		{"  ~~~ go", "~~~", "go", true},
		{"````", "````", "", true},
		{"```go title=\"x\"", "```", "go", true},
		{"``", "", "", false},
		{"plain", "", "", false},
	}
	for _, tc := range cases {
		marker, lang, ok := fenceAt(tc.line)
		if marker != tc.marker || lang != tc.lang || ok != tc.ok {
			t.Errorf("fenceAt(%q) = %q, %q, %v; want %q, %q, %v", tc.line, marker, lang, ok, tc.marker, tc.lang, tc.ok)
		}
	}
}

func TestPlainCodeDetection(t *testing.T) {
	var theme sdk.UITheme
	code := "settings:\n  theme: tokyo-night"
	plain := []string{theme.Fg("mdCodeBlock", "settings:"), theme.Fg("mdCodeBlock", "  theme: tokyo-night")}
	if !isPlainCode(plain, code, theme) {
		t.Fatal("mdCodeBlock lines were not recognized as the fallback")
	}
	colored := []string{"\x1b[38;2;247;118;142msettings:\x1b[39m", "\x1b[38;2;158;206;106m  theme:\x1b[39m"}
	if isPlainCode(colored, code, theme) {
		t.Fatal("highlighted lines were mistaken for the fallback")
	}
}

func TestMarkdownRendering(t *testing.T) {
	withHyperlinks(t, false)
	u := newUIState()
	text := "## Plan\n\nUse `go test` and **bold** and [docs](https://example.com).\n\n```go\nfmt.Println(\"hi\")\n```\n\n- one\n- two"
	lines := stripANSI(strings.Join(u.md().markdown(uiBranch, uiPipe, text, 80), "\n"))
	for _, want := range []string{"├─ Plan", "Use go test and bold and docs (https://example.com).", "fmt.Println(\"hi\")", "- one", "- two"} {
		if !strings.Contains(lines, want) {
			t.Errorf("markdown missing %q:\n%s", want, lines)
		}
	}
	for _, unwanted := range []string{"##", "```", "`go test`", "**bold**"} {
		if strings.Contains(lines, unwanted) {
			t.Errorf("markdown shows %q:\n%s", unwanted, lines)
		}
	}
}

func TestLongUserPromptKeepsItsEnds(t *testing.T) {
	u := newUIState()
	var rows []string
	for i := 0; i < 20; i++ {
		rows = append(rows, "line "+itoa(i))
	}
	lines := stripANSI(strings.Join(u.userLines(strings.Join(rows, "\n"), 80), "\n"))
	if !strings.Contains(lines, "line 0") || !strings.Contains(lines, "line 5") {
		t.Fatalf("long prompt lost its start:\n%s", lines)
	}
	if !strings.Contains(lines, "line 17") || !strings.Contains(lines, "line 19") {
		t.Fatalf("long prompt lost its end:\n%s", lines)
	}
	if strings.Contains(lines, "line 6") || !strings.Contains(lines, "… 11 more lines") {
		t.Fatalf("long prompt was not cut in the middle:\n%s", lines)
	}
}

func TestExpandedUserPromptShowsEveryLine(t *testing.T) {
	var rows []string
	for i := 0; i < 20; i++ {
		rows = append(rows, "line "+itoa(i))
	}
	prompt := strings.Join(rows, "\n")
	for _, detail := range []uiDetail{detailFirst, detailCommands, detailOutput} {
		u := newUIState()
		u.detail = detail
		lines := stripANSI(strings.Join(u.userLines(prompt, 80), "\n"))
		if strings.Contains(lines, "more lines") {
			t.Errorf("detail %d still cut the prompt:\n%s", detail, lines)
		}
		for i := 0; i < 20; i++ {
			if !strings.Contains(lines, "line "+itoa(i)) {
				t.Errorf("detail %d lost %q:\n%s", detail, "line "+itoa(i), lines)
			}
		}
	}
}

func TestWrappedUserPromptContinuesOnThread(t *testing.T) {
	u := newUIState()
	lines := u.userLines(strings.Repeat("word ", 20), 40)
	if len(lines) < 2 {
		t.Fatalf("prompt did not wrap: %d rows", len(lines))
	}
	if got := stripANSI(lines[0]); !strings.HasPrefix(got, uiUserMark) {
		t.Errorf("first row = %q, want the prompt mark", got)
	}
	for i, line := range lines[1:] {
		got := stripANSI(line)
		if !strings.HasPrefix(got, uiUserRest) {
			t.Errorf("row %d = %q, want continuation %q", i+1, got, uiUserRest)
		}
	}
}

func TestUserPromptRendersMarkdown(t *testing.T) {
	u := newUIState()
	text := "# GC Role Worker\n\nYou are `rex-gascity/gc.worker`, a **worker**.\n\n- latch beads\n- scope work\n\n```sh\ngc claim\n```"
	rows := u.userLines(text, 60)
	lines := stripANSI(strings.Join(rows, "\n"))
	for _, want := range []string{"GC Role Worker", "You are rex-gascity/gc.worker, a worker.", "- latch beads", "- scope work", "gc claim"} {
		if !strings.Contains(lines, want) {
			t.Errorf("user prompt missing %q:\n%s", want, lines)
		}
	}
	for _, unwanted := range []string{"# GC", "`rex-gascity", "**worker**", "```"} {
		if strings.Contains(lines, unwanted) {
			t.Errorf("user prompt shows raw Markdown %q:\n%s", unwanted, lines)
		}
	}
	// The band is still the whole width, every row shaded and marked.
	for i, row := range rows {
		want := uiUserRest
		if i == 0 {
			want = uiUserMark
		}
		if got := stripANSI(row); !strings.HasPrefix(got, want) {
			t.Errorf("row %d = %q, want the %q mark", i, got, want)
		}
		if got := sdktui.VisibleWidth(stripANSI(row)); got != 60 {
			t.Errorf("row %d width = %d, want the full 60: %q", i, got, stripANSI(row))
		}
	}
}

func TestSkillActivationShowsTheSkillAndTheWords(t *testing.T) {
	const skill = "\U000f09d1 "
	block := "<skill name=\"improve-codebase-architecture\" location=\"/repo/.agents/skills/improve-codebase-architecture/SKILL.md\">\n" +
		"# Codebase Design\n\nLong guidance the person did not write.\n</skill>\n\nSome text I guess"
	for _, prompt := range []string{
		block,
		"/skill:improve-codebase-architecture Some text I guess",
	} {
		u := newUIState()
		u.addUser(prompt)
		if got := stripANSI(strings.Join(u.userLines(u.turns[0].Prompt, 100), "\n")); !strings.Contains(got, skill+"improve-codebase-architecture Some text I guess") {
			t.Errorf("prompt %q rendered as:\n%s", prompt, got)
		} else {
			for _, unwanted := range []string{"Codebase Design", "Long guidance", "<skill", "/skill:"} {
				if strings.Contains(got, unwanted) {
					t.Errorf("prompt %q still shows %q:\n%s", prompt, unwanted, got)
				}
			}
		}
	}

	// The typed command and the expanded message the session echoes back are
	// the same activation: one turn, not two bands.
	u := newUIState()
	u.addUser("/skill:improve-codebase-architecture Some text I guess")
	u.addUser(block)
	if len(u.turns) != 1 {
		t.Errorf("typed and expanded activation made %d turns", len(u.turns))
	}

	// A skill with no words after it is the name alone, and a prompt that
	// merely mentions the tag is left exactly as typed.
	u = newUIState()
	u.addUser(block[:strings.Index(block, "\n\nSome text I guess")])
	if got := stripANSI(strings.Join(u.userLines(u.turns[0].Prompt, 100), "\n")); !strings.Contains(got, skill+"improve-codebase-architecture") {
		t.Errorf("wordless activation rendered as:\n%s", got)
	}

	u = newUIState()
	u.addUser("explain the <skill> tag")
	if u.turns[0].Prompt != "explain the <skill> tag" {
		t.Errorf("an ordinary prompt changed: %q", u.turns[0].Prompt)
	}
}

func TestLongPromptCutCannotOpenAFence(t *testing.T) {
	u := newUIState()
	raw := []string{"line 0", "line 1", "line 2", "line 3", "line 4", "line 5",
		"```go", "x := 1", "```", "", "table row", "another row", "```", "Some **bold** text.", "end"}
	lines := stripANSI(strings.Join(u.userLines(strings.Join(raw, "\n"), 60), "\n"))
	if !strings.Contains(lines, "… 6 more lines") {
		t.Fatalf("long prompt was not cut:\n%s", lines)
	}
	if !strings.Contains(lines, "Some bold text.") {
		t.Errorf("the kept tail lost its Markdown, or a fence swallowed it:\n%s", lines)
	}
	if strings.Contains(lines, "```") || strings.Contains(lines, "**bold**") {
		t.Errorf("the cut left a fence marker or raw Markdown:\n%s", lines)
	}
}

func TestUserPromptProseKeepsTheBandWeight(t *testing.T) {
	u := newUIState()
	rows := u.userLines("plain words", 40)
	if !strings.Contains(rows[0], "\x1b[1m") {
		t.Fatalf("user prose is no longer bold: %q", rows[0])
	}
}

func TestFailedCommandShowsItsTail(t *testing.T) {
	u := newUIState()
	u.turns = []uiTurn{{
		HasUser: true,
		Prompt:  "run the tests",
		Messages: []uiMessage{
			{Role: "assistant", Blocks: []uiBlock{{Kind: "toolCall", ID: "t", Name: "bash", Args: map[string]any{"command": "go test ./..."}}}},
			{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: "It failed."}}},
		},
		Done: true, Took: time.Second,
	}}
	u.tools["t"] = commandRun{Name: "bash", Command: "go test ./...", Done: true, Error: true,
		Result: "ok one\nFAIL package\n[exit 1, 2.3s]"}
	lines := stripANSI(strings.Join(u.conversationLines(100), "\n"))
	for _, want := range []string{"Ran 1 shell command · 1 failed", "󰆍  go test ./... · 󰔛 2.3s · 󰈆  1", "FAIL package", "Worked for 1s"} {
		if !strings.Contains(lines, want) {
			t.Errorf("failed run missing %q:\n%s", want, lines)
		}
	}
}

func TestActivityLineShowsTheRunningScript(t *testing.T) {
	u := newUIState()
	u.running = true
	u.activeTool = "s"
	u.runStart = time.Now()
	u.tools["s"] = commandRun{Name: "codemode", Command: "const files = await tools.bash({command: \"fd\"});", Started: time.Now()}
	joined := stripANSI(strings.Join(u.conversationLines(100), "\n"))
	if !strings.Contains(joined, "● Running…") || !strings.Contains(joined, "  const files = await tools.bash") {
		t.Fatalf("activity line does not show the running script:\n%s", joined)
	}
	if strings.Contains(joined, "󰆍  ") {
		t.Fatalf("the script is drawn as a shell command:\n%s", joined)
	}
}

func TestCtrlOCyclesDetailModes(t *testing.T) {
	u := newUIState()
	u.scroll = 40
	u.cycleDetail(false)
	if u.detail != detailFirst || !strings.Contains(u.flash, "first line of each command") {
		t.Fatalf("first ctrl+o = mode %d, flash %q", u.detail, u.flash)
	}
	if u.scroll != 40 {
		t.Fatalf("showing the first command lost the scroll offset")
	}
	u.cycleDetail(false)
	if u.detail != detailCommands || !strings.Contains(u.flash, "Showing every command") {
		t.Fatalf("second ctrl+o = mode %d, flash %q", u.detail, u.flash)
	}
	u.cycleDetail(false)
	if u.detail != detailOutput || !strings.Contains(u.flash, "and its output") {
		t.Fatalf("third ctrl+o = mode %d, flash %q", u.detail, u.flash)
	}
	u.cycleDetail(false)
	if u.detail != detailFolded || !strings.Contains(u.flash, "Folded") {
		t.Fatalf("fourth ctrl+o = mode %d, flash %q", u.detail, u.flash)
	}
	if u.scroll != 0 {
		t.Fatalf("folding left the view scrolled")
	}

	// shift+ctrl+o walks the same ladder backwards, and only landing on the
	// folded summary resets the scroll.
	u.scroll = 12
	u.cycleDetail(true)
	if u.detail != detailOutput || u.scroll != 12 {
		t.Fatalf("shift+ctrl+o from folded = mode %d, scroll %d", u.detail, u.scroll)
	}
	for i := 0; i < 4; i++ {
		u.cycleDetail(true)
	}
	if u.detail != detailOutput {
		t.Fatalf("four steps back from output wrapped to mode %d", u.detail)
	}
	u.detail = detailFirst
	u.cycleDetail(true)
	if u.detail != detailFolded || u.scroll != 0 {
		t.Fatalf("back to folded = mode %d, scroll %d", u.detail, u.scroll)
	}
}

func TestFirstModeShowsOneLinePerCommand(t *testing.T) {
	u := newUIState()
	u.turns = []uiTurn{{
		HasUser: true,
		Prompt:  "two commands",
		Messages: []uiMessage{{Role: "assistant", Blocks: []uiBlock{
			{Kind: "toolCall", ID: "a", Name: "bash", Args: map[string]any{"command": "echo one\necho uno"}},
			{Kind: "toolCall", ID: "b", Name: "bash", Args: map[string]any{"command": "echo two"}},
		}}},
	}}
	u.tools["a"] = commandRun{Name: "bash", Command: "echo one\necho uno", Done: true, Result: "OUTPUT-UNO\n[exit 0, 0.0s]"}
	u.tools["b"] = commandRun{Name: "bash", Command: "echo two", Done: true, Result: "OUTPUT-TWO\n[exit 0, 0.0s]"}

	u.detail = detailFirst
	joined := stripANSI(strings.Join(u.conversationLines(100), "\n"))
	for _, want := range []string{"󰆍  echo one +1 line", "󰆍  echo two"} {
		if !strings.Contains(joined, want) {
			t.Errorf("first mode missing %q:\n%s", want, joined)
		}
	}
	for _, unwanted := range []string{"echo uno", "OUTPUT-UNO"} {
		if strings.Contains(joined, unwanted) {
			t.Fatalf("first mode shows more than each command's first line (%q):\n%s", unwanted, joined)
		}
	}

	// The commands mode unfolds the rest of a multi-line command but still
	// keeps the output back.
	u.detail = detailCommands
	commands := stripANSI(strings.Join(u.conversationLines(100), "\n"))
	if !strings.Contains(commands, "echo uno") || strings.Contains(commands, "OUTPUT-UNO") {
		t.Fatalf("commands mode should unfold the command but not its output:\n%s", commands)
	}
}

func TestGlyphsFollowTheCommandKind(t *testing.T) {
	cases := []struct{ command, want string }{
		{"rg -n freehand .", "󰍉  "},
		{"cat main.go", "󰈙  "},
		{"head -20 ui.go", "󰈙  "},
		{"ls -la", "  "},
		{"tree .", "  "},
		{"go test ./...", "󰆍  "},
	}
	for _, tc := range cases {
		if got := promptGlyph("bash", tc.command); got != tc.want {
			t.Errorf("promptGlyph(%q) = %q, want %q", tc.command, got, tc.want)
		}
	}
	if got := promptGlyph("codemode", "const x = 1;"); got != "  " {
		t.Errorf("promptGlyph(codemode) = %q, want %q", got, "  ")
	}

	u := newUIState()
	u.turns = []uiTurn{{
		HasUser: true,
		Prompt:  "look and run",
		Messages: []uiMessage{{Role: "assistant", Blocks: []uiBlock{
			{Kind: "toolCall", ID: "s", Name: "bash", Args: map[string]any{"command": "rg -n freehand ."}},
			{Kind: "toolCall", ID: "r", Name: "bash", Args: map[string]any{"command": "go test ./..."}},
		}}},
	}}
	u.tools["s"] = commandRun{Name: "bash", Command: "rg -n freehand .", Done: true, Result: "[exit 0, 0.1s]"}
	u.tools["r"] = commandRun{Name: "bash", Command: "go test ./...", Done: true, Result: "[exit 0, 0.2s]"}
	u.detail = detailFirst
	joined := stripANSI(strings.Join(u.conversationLines(100), "\n"))
	if !strings.Contains(joined, "󰍉  rg -n freehand .") || !strings.Contains(joined, "󰆍  go test ./...") {
		t.Fatalf("search and shell commands share or lose their glyph:\n%s", joined)
	}
}

func TestPromptGlyphForGit(t *testing.T) {
	cases := []struct{ command, want string }{
		{"git diff", "\ue728  "},
		{"git diff --stat HEAD", "\ue728  "},
		{"git commit -m 'Add icons'", "\ue729  "},
		{"git branch --show-current", "\ue725  "},
		{"git merge main", "\ue727  "},
		{"git status", "\ue702  "},
		{"git log --oneline", "\ue702  "},
		{"git -C /tmp diff", "\ue728  "},
		{"git --no-pager log", "\ue702  "},
		{"cd /tmp && git commit -m x", "\ue729  "},
		{"git grep foo", "\U000f0349  "},
		{"gh pr create", "\ue709  "},
		{"gh release create v0.1.12", "\ue709  "},
		{"cd /tmp && gh run list", "\ue709  "},
		{"go test ./...", "\U000f018d  "},
	}
	for _, tc := range cases {
		if got := promptGlyph("bash", tc.command); got != tc.want {
			t.Errorf("promptGlyph(%q) = %q, want %q", tc.command, got, tc.want)
		}
	}
}

func TestPromptGlyphForSkillLoads(t *testing.T) {
	const skill = "\U000f09d1  "
	cases := []struct{ command, want string }{
		{"cat /repo/.agents/skills/codebase-design/SKILL.md", skill},
		{"sed -n '1,120p' .agents/skills/codebase-design/SKILL.md", skill},
		{"cat ~/.freehand/skills/release-notes/SKILL.md", skill},
		{`rg -n 'read' .agents/skills/codebase-design/SKILL.md`, skill},
		{"cd .agents/skills/codebase-design && cat SKILL.md", "\U000f0219  "},
		{"cat .agents/skills/*/SKILL.md", "\U000f0219  "},
		{"rg -n SKILL.md .agents/skills", "\U000f0349  "},
		{"echo x >> .agents/skills/codebase-design/SKILL.md", "\U000f018d  "},
		{"git diff .agents/skills/codebase-design/SKILL.md", "\ue728  "},
	}
	for _, tc := range cases {
		if got := promptGlyph("bash", tc.command); got != tc.want {
			t.Errorf("promptGlyph(%q) = %q, want %q", tc.command, got, tc.want)
		}
	}
}

func TestCommandsModeOmitsTheOutput(t *testing.T) {
	u := newUIState()
	u.turns = []uiTurn{{
		HasUser: true,
		Prompt:  "say hi",
		Messages: []uiMessage{
			{Role: "assistant", Blocks: []uiBlock{{Kind: "toolCall", ID: "t", Name: "bash", Args: map[string]any{"command": "echo hi\necho there"}}}},
		},
	}}
	u.tools["t"] = commandRun{Name: "bash", Command: "echo hi\necho there", Done: true, Result: "hi there\n[exit 0, 0.0s]"}

	u.detail = detailCommands
	commands := stripANSI(strings.Join(u.conversationLines(100), "\n"))
	if !strings.Contains(commands, "󰆍  echo hi · 󰔛 0.0s") || !strings.Contains(commands, "echo there") {
		t.Fatalf("commands mode hides the command or its later lines:\n%s", commands)
	}
	if strings.Contains(commands, "+1 line") {
		t.Fatalf("commands mode counts lines it already shows:\n%s", commands)
	}
	if strings.Contains(commands, "hi there") {
		t.Fatalf("commands mode shows the output:\n%s", commands)
	}

	u.detail = detailOutput
	output := stripANSI(strings.Join(u.conversationLines(100), "\n"))
	if !strings.Contains(output, "hi there") || !strings.Contains(output, "echo there") {
		t.Fatalf("output mode hides the output or the rest of the command:\n%s", output)
	}
}

func TestResponseLanguage(t *testing.T) {
	cases := []struct {
		body string
		call uiBlock
		want string
	}{
		{`{"a":3,"b":2}`, uiBlock{Name: "codemode"}, "json"},
		{"[1, 2, 3]", uiBlock{Name: "codemode"}, "json"},
		{"Script error:\nTypeError: nope", uiBlock{Name: "codemode"}, ""},
		{"diff --git a/x.go b/x.go\n-index", uiBlock{Name: "bash"}, "diff"},
		{"package main\n", uiBlock{Name: "read", Args: map[string]any{"path": "x.go"}}, "go"},
		{"package main\n", uiBlock{Name: "bash", Args: map[string]any{"command": "cd x && cat main.go"}}, "go"},
		{"fn main() {}\n", uiBlock{Name: "bash", Args: map[string]any{"command": "rg main src/lib.rs"}}, ""},
		{"just words", uiBlock{Name: "bash"}, ""},
	}
	for _, c := range cases {
		if got := responseLanguage(c.body, c.call); got != c.want {
			t.Errorf("responseLanguage(%q, %s) = %q, want %q", c.body, c.call.Name, got, c.want)
		}
	}
}

func TestCommandLinesCarryTheirLanguage(t *testing.T) {
	u := newUIState()
	// With no host highlighter the lines come back plain, but the whole
	// command is still passed as code: a multi-line command keeps its lines.
	call := uiBlock{Kind: "toolCall", ID: "t", Name: "bash", Args: map[string]any{"command": "for f in a b; do\n  echo $f\ndone"}}
	u.tools["t"] = commandRun{Name: "bash", Command: "for f in a b; do\n  echo $f\ndone", Done: true, Result: "[exit 0, 0.0s]"}
	lines := stripANSI(strings.Join(u.commandDetail(call, false, detailOutput, 100), "\n"))
	for _, want := range []string{"󰆍  for f in a b; do", "echo $f", "done"} {
		if !strings.Contains(lines, want) {
			t.Errorf("command detail missing %q:\n%s", want, lines)
		}
	}
	if strings.Contains(lines, "+2 lines") {
		t.Errorf("command detail counts lines it already shows:\n%s", lines)
	}
	if got := commandLanguage("codemode"); got != "javascript" {
		t.Errorf("codemode command language = %q", got)
	}
}

func TestReadCommandLanguage(t *testing.T) {
	cases := map[string]string{
		"cat main.go":                "go",
		"cd /tmp && head -20 a.json": "json",
		"tail -n 5 notes.md":         "markdown",
		"rg foo main.go":             "",
		"git diff -- main.go":        "",
		"cat > out.go <<'EOF'":       "go",
	}
	for command, want := range cases {
		if got := readCommandLanguage(command); got != want {
			t.Errorf("readCommandLanguage(%q) = %q, want %q", command, got, want)
		}
	}
}

func TestCodemodeRunsFoldWithShellCommands(t *testing.T) {
	u := newUIState()
	u.turns = []uiTurn{{
		HasUser: true,
		Prompt:  "search both ways",
		Messages: []uiMessage{
			{Role: "assistant", Blocks: []uiBlock{
				{Kind: "toolCall", ID: "shell", Name: "bash", Args: map[string]any{"command": "rg -n freehand ."}},
				{Kind: "toolCall", ID: "script", Name: "codemode", Args: map[string]any{"code": "return await tools.bash({command: \"fd -e go\"});"}},
			}},
		},
		Done: true, Took: time.Second,
	}}
	u.tools["shell"] = commandRun{Name: "bash", Command: "rg -n freehand .", Done: true, Result: "[exit 0, 0.2s]"}
	u.tools["script"] = commandRun{Name: "codemode", Command: "return await tools.bash({command: \"fd -e go\"});", Done: true,
		Result: "Script completed\nWall time 0.1 seconds\nOutput:\n\nextension.go\n"}

	joined := stripANSI(strings.Join(u.conversationLines(100), "\n"))
	if !strings.Contains(joined, "Searched for 1 pattern, ran 1 script") {
		t.Fatalf("codemode did not fold into the command run:\n%s", joined)
	}
	if strings.Contains(joined, "codemode(") {
		t.Fatalf("codemode still renders as a raw tool call:\n%s", joined)
	}

	// Ctrl+O shows the script like a command: its first line, its own prompt,
	// and how long it ran.
	u.detail = detailOutput
	detail := stripANSI(strings.Join(u.conversationLines(100), "\n"))
	for _, want := range []string{"󰍉  rg -n freehand .", "  return await tools.bash", "0.1s"} {
		if !strings.Contains(detail, want) {
			t.Errorf("expanded run missing %q:\n%s", want, detail)
		}
	}
	if strings.Contains(detail, "Script completed") || strings.Contains(detail, "Output:") {
		t.Errorf("the result header leaked into the output:\n%s", detail)
	}
}

func TestFailedScriptShowsItsErrorTail(t *testing.T) {
	u := newUIState()
	u.turns = []uiTurn{{
		HasUser: true,
		Prompt:  "run a broken script",
		Messages: []uiMessage{
			{Role: "assistant", Blocks: []uiBlock{{Kind: "toolCall", ID: "s", Name: "codemode",
				Args: map[string]any{"code": "return tools.nope();"}}}},
			{Role: "toolResult", ToolCall: "s", Blocks: []uiBlock{{Kind: "text", Text: "Script failed\nWall time 0.1 seconds\nOutput:\n\nScript error:\nTypeError: tools.nope is not a function"}}},
		},
	}}
	u.tools["s"] = commandRun{Name: "codemode", Command: "return tools.nope();", Done: true,
		Result: "Script failed\nWall time 0.1 seconds\nOutput:\n\nScript error:\nTypeError: tools.nope is not a function"}

	joined := stripANSI(strings.Join(u.conversationLines(100), "\n"))
	for _, want := range []string{"Ran 1 script · 1 failed", "  return tools.nope(); · 󰔛 0.1s · 󰈆  failed", "TypeError: tools.nope is not a function"} {
		if !strings.Contains(joined, want) {
			t.Errorf("failed script missing %q:\n%s", want, joined)
		}
	}
}

func TestCleanTextDropsTerminalControls(t *testing.T) {
	got := cleanText("a\x1b[31mred\x1b[0m\x1b]0;title\x07 b\x00")
	if got != "ared b" {
		t.Fatalf("cleanText = %q", got)
	}
}

// TestThemeTokensExistInTheme guards the overlay against a theme lookup that
// panics: Theme.Fg and Theme.Bg reject a token the theme has no color for, and
// a panic inside Render closes the whole UI. A misspelled token (the activity
// line once asked for "shell") would only show up when a real palette is
// loaded, which a unit test otherwise lacks.
func TestThemeTokensExistInTheme(t *testing.T) {
	data, err := os.ReadFile(rigPath(t, ".pig", "themes", "freehand.json"))
	if err != nil {
		t.Fatalf("reading the rig theme: %v", err)
	}
	var theme struct {
		Colors map[string]string `json:"colors"`
	}
	if err := json.Unmarshal(data, &theme); err != nil {
		t.Fatalf("parsing the rig theme: %v", err)
	}
	if len(theme.Colors) == 0 {
		t.Fatal("the rig theme has no colors")
	}
	token := regexp.MustCompile(`\.(?:Fg|Bg)\("([^"]+)"`)
	for _, name := range []string{"ui.go", "footer.go"} {
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		for _, match := range token.FindAllStringSubmatch(string(source), -1) {
			if _, ok := theme.Colors[match[1]]; !ok {
				t.Errorf("%s uses theme token %q, which the theme does not define", name, match[1])
			}
		}
	}
}

func TestActivityLineHangsOffAConnector(t *testing.T) {
	u := newUIState()
	u.running = true
	u.phase = "thinking"
	u.runStart = time.Now()
	u.turns = []uiTurn{{HasUser: true, Prompt: "review this repo", Done: false}}

	lines := stripANSI(strings.Join(u.conversationLines(80), "\n"))
	if !strings.Contains(lines, "\n ┆\n ● Thinking…") {
		t.Fatalf("activity line is not connected to the thread by ┆:\n%s", lines)
	}
}

func TestToolOnlyTurnKeepsPipeBeforeReceipt(t *testing.T) {
	u := newUIState()
	u.turns = []uiTurn{{
		HasUser: true,
		Prompt:  "run the tests",
		Messages: []uiMessage{
			{Role: "assistant", Blocks: []uiBlock{{Kind: "toolCall", ID: "t", Name: "bash", Args: map[string]any{"command": "go test ./..."}}}},
		},
		Done: true,
	}}
	u.tools["t"] = commandRun{Name: "bash", Command: "go test ./...", Done: true}

	lines := stripANSI(strings.Join(u.conversationLines(80), "\n"))
	if !strings.Contains(lines, " ├─ Ran 1 shell command\n │\n ╰─ ✓ Done") {
		t.Fatalf("tool-only turn closes without a pipe row:\n%s", lines)
	}
}

func TestInjectedSystemReminderRendersAsANote(t *testing.T) {
	u := newUIState()
	prompt := "<system-reminder>\nYou have a deferred reminder that was queued until a safe boundary:\n\n- [mail] You have mail from mayor\n\nHandle them after this turn.\n</system-reminder>"
	u.turns = []uiTurn{{HasUser: true, Prompt: prompt}}

	lines := stripANSI(strings.Join(u.conversationLines(80), "\n"))
	for _, want := range []string{"◇ system reminder", "You have a deferred reminder", "- [mail] You have mail from mayor", "Handle them after this turn."} {
		if !strings.Contains(lines, want) {
			t.Errorf("reminder missing %q:\n%s", want, lines)
		}
	}
	for _, unwanted := range []string{" › <system-reminder>", "<system-reminder>", "</system-reminder>"} {
		if strings.Contains(lines, unwanted) {
			t.Errorf("reminder shows %q as a prompt:\n%s", unwanted, lines)
		}
	}
}

func TestSystemReminderDetectionNeedsAWholeMessage(t *testing.T) {
	if _, ok := systemReminderText("look at <system-reminder>x</system-reminder>"); ok {
		t.Fatal("an inline tag was mistaken for an injected reminder")
	}
	inner, ok := systemReminderText("\n<system-reminder>\nmail\n</system-reminder>\n")
	if !ok || inner != "mail" {
		t.Fatalf("whole-message reminder parsed as %q, %v", inner, ok)
	}
}

func TestExpandToggleFlashesItsState(t *testing.T) {
	u := newUIState()
	u.flash = "Showing every command and its output · ctrl+o to fold"
	u.flashUntil = time.Now().Add(time.Second)
	joined := stripANSI(strings.Join(u.flashLines(80), "\n"))
	if !strings.Contains(joined, "Showing every command") {
		t.Fatalf("flash is not drawn:\n%s", joined)
	}
	u.flashUntil = time.Now().Add(-time.Second)
	if lines := u.flashLines(80); len(lines) != 0 {
		t.Fatalf("expired flash is still drawn: %v", lines)
	}
}

func TestTextAfterARunSummaryGetsAPipeRow(t *testing.T) {
	u := newUIState()
	u.turns = []uiTurn{{
		HasUser: true,
		Prompt:  "check main",
		Messages: []uiMessage{
			{Role: "assistant", Blocks: []uiBlock{
				{Kind: "toolCall", ID: "t", Name: "bash", Args: map[string]any{"command": "git log"}},
			}},
			{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: "Nothing to adopt."}}},
		},
		Done: true,
	}}
	u.tools["t"] = commandRun{Name: "bash", Command: "git log", Done: true}

	lines := stripANSI(strings.Join(u.conversationLines(80), "\n"))
	if !strings.Contains(lines, " ├─ Ran 1 shell command\n │\n ├─ Nothing to adopt.") {
		t.Fatalf("summary and following prose are not separated by a pipe row:\n%s", lines)
	}
}

func TestQueueFullErrorIsRetried(t *testing.T) {
	if !retriableOverlayError(errors.New("ui_error: focused input queue is full")) {
		t.Fatal("a full overlay queue was not retried")
	}
	if retriableOverlayError(errors.New("overlay is not mounted")) {
		t.Fatal("an unrelated overlay error was retried")
	}
}

func TestStreamUpdatesAreCoalesced(t *testing.T) {
	u := newUIState()
	m := uiMessage{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: "hello"}}}
	if !u.streamUpdate(m) {
		t.Fatal("the first stream update did not render")
	}
	if u.streamUpdate(m) {
		t.Fatal("a stream update inside the frame interval rendered again")
	}
	u.lastStream = time.Now().Add(-2 * uiStreamRender)
	if !u.streamUpdate(m) {
		t.Fatal("a later stream update was still coalesced")
	}
}

func TestHarnessNoteRendersAsAContextEdit(t *testing.T) {
	u := newUIState()
	u.turns = []uiTurn{{HasUser: true, Prompt: "hello", Done: true, Took: time.Second}}
	u.addNote("[harness] loaded your edited transcript (0 -> 590 lines).")

	lines := stripANSI(strings.Join(u.conversationLines(100), "\n"))
	if !strings.Contains(lines, "◆ The model edited its own context · 0 → 590 lines") {
		t.Fatalf("harness note is not drawn as a context edit:\n%s", lines)
	}
	if strings.Contains(lines, "[harness]") {
		t.Fatalf("raw harness note leaked into the thread:\n%s", lines)
	}
}

func TestActivityKeepsTheCommandRow(t *testing.T) {
	u := newUIState()
	u.running = true
	u.phase = "thinking"
	u.runStart = time.Now()
	thinking := u.activityLines(80)

	u.activeTool = "t"
	u.tools["t"] = commandRun{Name: "bash", Command: "go test ./...", Started: time.Now()}
	running := u.activityLines(80)

	if len(thinking) != len(running) {
		t.Fatalf("activity block changes height: thinking %d rows, running %d", len(thinking), len(running))
	}
	if thinking[len(thinking)-1] != "" {
		t.Fatalf("thinking leaves no empty command row: %q", thinking[len(thinking)-1])
	}
	if !strings.Contains(stripANSI(running[len(running)-1]), "󰆍  go test ./...") {
		t.Fatalf("running command does not replace the empty row: %q", running[len(running)-1])
	}
}

func TestActivityShowsTheCommandWithoutAConsumedCd(t *testing.T) {
	u := newUIState()
	u.cwd = "/repo"
	u.running = true
	u.phase = "tool"
	u.runStart = time.Now()
	u.activeTool = "t"
	u.tools["t"] = commandRun{Name: "bash", Command: "cd /repo && go test ./...", Started: time.Now()}
	line := stripANSI(u.activityLines(100)[len(u.activityLines(100))-1])
	if strings.Contains(line, "cd /repo") {
		t.Fatalf("activity echoes a cd the tool consumes: %q", line)
	}
	if !strings.Contains(line, promptGlyph("bash", "go test ./...")+"go test ./...") || strings.Contains(line, uiCwdGlyph+"  ") {
		t.Fatalf("activity does not draw the command and its implicit cwd: %q", line)
	}
	u.tools["t"] = commandRun{Name: "bash", Command: "cd extensions/freehand && go test ./...", Started: time.Now()}
	line = stripANSI(u.activityLines(100)[len(u.activityLines(100))-1])
	if !strings.Contains(line, promptGlyph("bash", "go test ./...")+"go test ./...") || !strings.Contains(line, uiCwdGlyph+"  extensions/freehand") {
		t.Fatalf("activity hides the directory a leading cd enters: %q", line)
	}
}

func TestActivityShowsACwdThatIsNotTheSessionDirectory(t *testing.T) {
	u := newUIState()
	u.cwd = "/repo"
	u.running = true
	u.phase = "tool"
	u.runStart = time.Now()
	u.activeTool = "t"
	u.tools["t"] = commandRun{Name: "bash", Command: "go test ./...", Cwd: "/repo/extensions/freehand", Started: time.Now()}
	line := stripANSI(u.activityLines(100)[len(u.activityLines(100))-1])
	if !strings.Contains(line, "󰆍  go test ./...") || !strings.Contains(line, " · "+uiTimerGlyph+" ") || !strings.Contains(line, " · "+uiCwdGlyph+"  extensions/freehand") {
		t.Fatalf("running command hides its cwd: %q", line)
	}
	u.tools["t"] = commandRun{Name: "bash", Command: "go test ./...", Cwd: "/repo", Started: time.Now()}
	line = stripANSI(u.activityLines(100)[len(u.activityLines(100))-1])
	if strings.Contains(line, uiCwdGlyph+"  ") {
		t.Fatalf("session directory is drawn as an explicit cwd: %q", line)
	}
}

func TestNoteTurnStillShowsItsMessages(t *testing.T) {
	u := newUIState()
	u.turns = []uiTurn{{
		Note:     "[harness] loaded your edited transcript (0 -> 756 lines).",
		Messages: []uiMessage{{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: "the actual last message"}}}},
		Done:     true,
		Took:     time.Second,
	}}

	lines := stripANSI(strings.Join(u.conversationLines(100), "\n"))
	if !strings.Contains(lines, "◆ The model edited its own context · 0 → 756 lines") {
		t.Fatalf("note missing:\n%s", lines)
	}
	if !strings.Contains(lines, "the actual last message") {
		t.Fatalf("assistant message attached to the note turn was hidden:\n%s", lines)
	}
}

func TestCompletionRowsAreReserved(t *testing.T) {
	cases := map[string]int{
		"":                0,
		"hello @mai":      9,
		"/":               6,
		"/help":           6,
		"/help topic":     0,
		"mail me @ lunch": 0,
	}
	for text, want := range cases {
		if got := completionRows(text); got != want {
			t.Errorf("completionRows(%q) = %d, want %d", text, got, want)
		}
	}
}

func TestBracketedPasteBody(t *testing.T) {
	cases := []struct {
		data string
		body string
		ok   bool
	}{
		{"\x1b[200~line one\rline two\x1b[201~", "line one\rline two", true},
		{"\x1b[200~\x1b[201~", "", true},
		{"a", "", false},
		{"\x1b[200~unterminated", "", false},
	}
	for _, tc := range cases {
		body, ok := bracketedPasteBody(tc.data)
		if body != tc.body || ok != tc.ok {
			t.Errorf("bracketedPasteBody(%q) = %q, %v; want %q, %v", tc.data, body, ok, tc.body, tc.ok)
		}
	}
}

func TestWheelBurstAccumulatesBeforeScrolling(t *testing.T) {
	u := newUIState()
	u.mount = 1
	c := &overlayComponent{u: u, mount: 1}
	c.HandleMouse(sdk.MouseEvent{Type: sdk.MouseWheel, WheelDelta: -3})
	c.HandleMouse(sdk.MouseEvent{Type: sdk.MouseWheel, WheelDelta: -2})
	if u.scroll != 0 {
		t.Fatalf("wheel moved the transcript before the burst settled: scroll=%d", u.scroll)
	}
	u.mu.Lock()
	if u.wheelTimer != nil {
		u.wheelTimer.Stop()
		u.wheelTimer = nil
	}
	u.mu.Unlock()
	u.flushWheel()
	if u.scroll != 5 {
		t.Fatalf("wheel burst scroll=%d, want 5", u.scroll)
	}

	c.HandleMouse(sdk.MouseEvent{Type: sdk.MouseWheel, WheelDelta: 2})
	u.mu.Lock()
	if u.wheelTimer != nil {
		u.wheelTimer.Stop()
		u.wheelTimer = nil
	}
	u.mu.Unlock()
	u.flushWheel()
	if u.scroll != 3 {
		t.Fatalf("wheel down scroll=%d, want 3", u.scroll)
	}
}

// A tree navigation returns to the live tail; the overlay itself stays up,
// so there is no resume or unhide to exercise.
func TestNavigationReturnsToTheTail(t *testing.T) {
	u := newUIState()
	u.scroll = 7
	u.scrollToTail()
	if u.scroll != 0 {
		t.Fatalf("navigation kept scroll=%d", u.scroll)
	}
}

func TestPasteReservesTheEditorsRows(t *testing.T) {
	// Three pasted lines into an empty editor: three content rows and the
	// dock's borders and footer.
	if got := pasteDockRows("", "line one\rline two\rline three", 100, 30); got != 6 {
		t.Errorf("three-line paste rows = %d, want 6", got)
	}
	// Appending keeps the line count of a paste inserted at the cursor.
	if got := pasteDockRows("hello", "one\ntwo", 100, 30); got != 5 {
		t.Errorf("paste after text rows = %d, want 5", got)
	}
	// A block taller than the editor's window is capped like the editor.
	if got := pasteDockRows("", strings.Repeat("x", 100*20), 100, 30); got != 12 {
		t.Errorf("long paste rows = %d, want the 9-row window plus the dock", got)
	}
}

func TestCommandDetailShowsItsTimeout(t *testing.T) {
	u := newUIState()
	call := uiBlock{Kind: "toolCall", ID: "t", Name: "bash", Args: map[string]any{"command": "sleep 60", "timeout_s": 30}}
	u.tools["t"] = commandRun{Name: "bash", Command: "sleep 60", Timeout: 30, HasTimeout: true, Done: true,
		Result: "output\n[exit 0, 0.0s]"}
	lines := stripANSI(strings.Join(u.commandDetail(call, false, detailFirst, 100), "\n"))
	if !strings.Contains(lines, "· 󰔞 30s") {
		t.Fatalf("command detail hides the model-set timeout:\n%s", lines)
	}
}

func TestCommandDetailShowsItsCwd(t *testing.T) {
	u := newUIState()
	call := uiBlock{Kind: "toolCall", ID: "t", Name: "bash", Args: map[string]any{
		"command": "go test ./...", "cwd": "extensions/freehand"}}
	u.addMessage(uiMessage{Role: "assistant", Blocks: []uiBlock{call}})
	if got := u.tools["t"].Cwd; got != "extensions/freehand" {
		t.Fatalf("tool call cwd = %q, want extensions/freehand", got)
	}
	u.tools["t"] = commandRun{Name: "bash", Command: "go test ./...", Cwd: "extensions/freehand", Done: true,
		Result: "ok\n[exit 0, 0.0s]"}
	lines := stripANSI(strings.Join(u.commandDetail(call, false, detailFirst, 100), "\n"))
	if !strings.Contains(lines, "go test ./...") || !strings.Contains(lines, uiCwdGlyph+"  extensions/freehand") {
		t.Fatalf("command detail hides the cwd:\n%s", lines)
	}
	if timing, where := strings.Index(lines, "0.0s"), strings.Index(lines, uiCwdGlyph+"  "); timing < 0 || where < timing {
		t.Fatalf("cwd does not follow the timing:\n%s", lines)
	}
}

func TestCommandDetailLeavesTheDefaultCwdImplicit(t *testing.T) {
	u := newUIState()
	call := uiBlock{Kind: "toolCall", ID: "t", Name: "bash", Args: map[string]any{"command": "go test ./..."}}
	u.tools["t"] = commandRun{Name: "bash", Command: "go test ./...", Done: true, Result: "[exit 0, 0.0s]"}
	lines := stripANSI(strings.Join(u.commandDetail(call, false, detailFirst, 100), "\n"))
	if strings.Contains(lines, uiCwdGlyph+"  ") {
		t.Fatalf("default cwd is drawn as an explicit one:\n%s", lines)
	}
}

func TestShownCommandTurnsALeadingCdIntoTheCwd(t *testing.T) {
	session := "/home/me/rig"
	cases := []struct{ requested, command, wantCommand, wantCwd string }{
		{"", "cd /home/me/rig && git status", "git status", "/home/me/rig"},
		{"", "cd sub && go test ./...", "go test ./...", "/home/me/rig/sub"},
		{"", "cd ../other; ls", "ls", "/home/me/other"},
		{"extensions/freehand", "cd nested && pwd", "pwd", "/home/me/rig/extensions/freehand/nested"},
		{"", "cd /tmp && ls", "ls", "/tmp"},
		{"", "echo cd /tmp && ls", "echo cd /tmp && ls", ""},
		{"", `cd "$HOME" && ls`, `cd "$HOME" && ls`, ""},
	}
	for _, tc := range cases {
		command, cwd := shownCommand(session, tc.requested, tc.command)
		if command != tc.wantCommand || cwd != tc.wantCwd {
			t.Errorf("shownCommand(%q, %q) = %q, %q; want %q, %q",
				tc.command, tc.requested, command, cwd, tc.wantCommand, tc.wantCwd)
		}
	}
}

func TestCommandDetailHidesACdIntoTheSessionDirectory(t *testing.T) {
	u := newUIState()
	u.cwd = "/repo"
	call := uiBlock{Kind: "toolCall", ID: "t", Name: "bash", Args: map[string]any{
		"command": "cd /repo && git status --short"}}
	u.tools["t"] = commandRun{Name: "bash", Command: "cd /repo && git status --short", Done: true,
		Result: "[exit 0, 0.0s]"}
	lines := stripANSI(strings.Join(u.commandDetail(call, false, detailFolded, 100), "\n"))
	if strings.Contains(lines, "cd /repo") {
		t.Fatalf("command detail echoes a cd the tool consumes:\n%s", lines)
	}
	if !strings.Contains(lines, promptGlyph("bash", "git status --short")+"git status --short") {
		t.Fatalf("command detail drops the command under the cd:\n%s", lines)
	}
	if strings.Contains(lines, uiCwdGlyph+"  ") {
		t.Fatalf("the session directory is drawn as an explicit cwd:\n%s", lines)
	}
}

func TestCommandDetailNamesTheDirectoryALeadingCdEnters(t *testing.T) {
	u := newUIState()
	u.cwd = "/repo"
	call := uiBlock{Kind: "toolCall", ID: "t", Name: "bash", Args: map[string]any{
		"command": "cd extensions/freehand && go test ./..."}}
	u.tools["t"] = commandRun{Name: "bash", Command: "cd extensions/freehand && go test ./...", Done: true,
		Result: "ok\n[exit 0, 0.0s]"}
	lines := stripANSI(strings.Join(u.commandDetail(call, false, detailFolded, 100), "\n"))
	if strings.Contains(lines, "cd extensions/freehand") {
		t.Fatalf("command detail echoes a cd the tool consumes:\n%s", lines)
	}
	if !strings.Contains(lines, promptGlyph("bash", "go test ./...")+"go test ./...") || !strings.Contains(lines, uiCwdGlyph+"  extensions/freehand") {
		t.Fatalf("command detail does not move the cd's directory into the metadata:\n%s", lines)
	}
}

func TestShownCwdKeepsTheDefaultImplicitAndShortensBelowIt(t *testing.T) {
	session := "/home/me/rig"
	cases := []struct{ dir, want string }{
		{"", ""},
		{session, ""},
		{session + "/", ""},
		{"extensions/freehand", "extensions/freehand"},
		{session + "/extensions/freehand", "extensions/freehand"},
		{"/tmp/other", "/tmp/other"},
		{"../sibling", "../sibling"},
		{"~", "~"},
	}
	for _, tc := range cases {
		if got := shownCwd(session, tc.dir); got != tc.want {
			t.Errorf("shownCwd(%q, %q) = %q, want %q", session, tc.dir, got, tc.want)
		}
	}
	if got := shownCwd("", "extensions/freehand"); got != "extensions/freehand" {
		t.Errorf("shownCwd without a session = %q", got)
	}
}

func TestOtherHarnessNotesDoNotClaimAnEdit(t *testing.T) {
	u := newUIState()
	lines := stripANSI(strings.Join(u.noteLines("[harness] could not read the image shot.png; that line was left out.", 100), "\n"))
	if !strings.Contains(lines, "◆ could not read the image") {
		t.Fatalf("generic harness note is not drawn:\n%s", lines)
	}
	if strings.Contains(lines, "edited its own context") {
		t.Fatalf("generic note is labelled as a context edit:\n%s", lines)
	}
}

func TestHistoricalEditNotesAreNotReplayed(t *testing.T) {
	u := newUIState()
	u.replaceFromLines([]string{`{"role":"custom","customType":"freehand-note","content":"[harness] loaded your edited transcript (0 -> 10 lines)."}`})
	for _, turn := range u.turns {
		if turn.Note != "" {
			t.Fatalf("historical edit note was replayed: %q", turn.Note)
		}
	}
}

func TestIssueReferenceIsNotAHeading(t *testing.T) {
	u := newUIState()
	rows := u.md().markdown(uiBranch, uiPipe, "#381's first merge attempt blocked: the worker refused.", 80)
	if got := stripANSI(rows[0]); !strings.Contains(got, "#381's first merge attempt blocked") {
		t.Fatalf("an issue reference lost its hash or became a heading: %q", got)
	}
	if strings.Contains(rows[0], "\x1b[1m") || strings.Contains(rows[0], "\x1b[3m") || strings.Contains(rows[0], "\x1b[4m") {
		t.Errorf("an issue reference was styled as a heading: %q", rows[0])
	}
	// A heading still needs its hashes and a space.
	if got := stripANSI(u.md().markdown(uiBranch, uiPipe, "## Rules", 80)[0]); got != " ├─ Rules" {
		t.Errorf("real heading = %q", got)
	}
	if got := stripANSI(u.md().markdown(uiBranch, uiPipe, "#hashtag", 80)[0]); !strings.Contains(got, "#hashtag") {
		t.Errorf("hashtag lost its hash: %q", got)
	}
}

func TestHeadingsCarryPigsWeight(t *testing.T) {
	u := newUIState()
	h1 := u.md().markdown(uiBranch, uiPipe, "# One", 40)[0]
	h2 := u.md().markdown(uiBranch, uiPipe, "## Two", 40)[0]
	if !strings.Contains(h1, "\x1b[1m") || !strings.Contains(h1, "\x1b[4m") {
		t.Errorf("H1 is not bold and underlined: %q", h1)
	}
	if !strings.Contains(h2, "\x1b[1m") {
		t.Errorf("H2 is not bold: %q", h2)
	}
	for name, row := range map[string]string{"H1": h1, "H2": h2} {
		if strings.Contains(row, "\x1b[3m") || strings.Contains(row, "\x1b[4m") && name == "H2" {
			t.Errorf("%s is styled heavier than PiG draws it: %q", name, row)
		}
	}
}

func TestNestedListsKeepTheirLevel(t *testing.T) {
	u := newUIState()
	text := "- merge\n  - re-add the label\n    1. watch the worker\n- then"
	rows := u.md().markdown(uiBranch, uiPipe, text, 60)
	want := map[int]string{
		0: uiBranch + "- merge",
		1: uiPipe + "    " + "- re-add the label",
		2: uiPipe + "        " + "1. watch the worker",
		3: uiPipe + "- then",
	}
	for i, prefix := range want {
		if got := stripANSI(rows[i]); !strings.HasPrefix(got, prefix) {
			t.Errorf("row %d = %q, want it to start %q", i, got, prefix)
		}
	}
}

func TestNestedListWrappedTextHangs(t *testing.T) {
	u := newUIState()
	rows := u.md().markdown(uiBranch, uiPipe, "- a bullet whose text is long enough to wrap at forty columns", 34)
	if len(rows) < 2 {
		t.Fatalf("bullet did not wrap: %q", rows)
	}
	hang := uiPipe + "  " // past the "- " marker
	if got := stripANSI(rows[1]); !strings.HasPrefix(got, hang) {
		t.Errorf("wrapped row = %q, want it to hang under the item text at %q", got, hang)
	}
}

func TestNestedListIndentYieldsToNarrowThreads(t *testing.T) {
	u := newUIState()
	deep := "- a\n  - b\n    - c\n      - d"
	wide := stripANSI(u.md().markdown(uiBranch, uiPipe, deep, 60)[3])
	narrow := stripANSI(u.md().markdown(uiBranch, uiPipe, deep, 26)[3])
	if !strings.HasPrefix(wide, uiPipe+"            - d") {
		t.Errorf("deep row at 60 columns = %q, want the full 12-column indent", wide)
	}
	if !strings.HasPrefix(narrow, uiPipe+"    - d") {
		t.Errorf("deep row at 26 columns = %q, want the indent cut back", narrow)
	}
}

func TestMarkdownTableRendering(t *testing.T) {
	u := newUIState()
	text := "| Process | PSS |\n|---|---:|\n| pig | 78 |\n| node cell | 125 |"
	lines := stripANSI(strings.Join(u.md().markdown(uiBranch, uiPipe, text, 80), "\n"))
	for _, want := range []string{
		"╭───────────┬─────╮",
		"│ Process   │ PSS │",
		"├───────────┼─────┤",
		"│ pig       │  78 │",
		"│ node cell │ 125 │",
		"╰───────────┴─────╯",
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("table missing %q:\n%s", want, lines)
		}
	}
	for _, unwanted := range []string{"|---", "| Process |"} {
		if strings.Contains(lines, unwanted) {
			t.Errorf("table shows raw Markdown %q:\n%s", unwanted, lines)
		}
	}
}

// A height-only resize reaches the overlay through the SDK's height reading,
// not a width change. The frame must follow it, or the host's prompt stays
// drawn under a transcript that is still the old size.
func TestRenderFollowsHeightOnlyResize(t *testing.T) {
	u := newUIState()
	u.mount = 1
	u.width, u.height = 80, 20
	u.turns = []uiTurn{{
		HasUser:  true,
		Messages: []uiMessage{{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: strings.Repeat("line\n", 100)}}}},
	}}
	host := 20
	u.liveHeight = func() int { return host }
	c := &overlayComponent{u: u, mount: 1}
	if got := len(c.Render(80)); got != 20-u.dock.rows {
		t.Fatalf("tall frame = %d rows, want %d", got, 20-u.dock.rows)
	}
	host = 10
	if got := len(c.Render(80)); got != 10-u.dock.rows {
		t.Fatalf("after shrinking height the frame = %d rows, want %d", got, 10-u.dock.rows)
	}
}

func TestHeightOfSurvivesStaleContext(t *testing.T) {
	if got := heightOf(func() int { panic("sdk: stale session") }); got != 0 {
		t.Fatalf("stale height read = %d, want 0", got)
	}
	if got := heightOf(func() int { return 31 }); got != 31 {
		t.Fatalf("height read = %d, want 31", got)
	}
}

func TestSetLiveHeightInvalidatesFrame(t *testing.T) {
	u := newUIState()
	u.height, u.cache.geom = 20, 7
	if u.setLiveHeight(20) {
		t.Fatal("same height reported a change")
	}
	if u.cache.geom != 7 {
		t.Fatalf("same height bumped geomGen to %d", u.cache.geom)
	}
	if !u.setLiveHeight(12) {
		t.Fatal("a new height was not reported")
	}
	if u.height != 12 || u.cache.geom != 8 {
		t.Fatalf("after resize height=%d geomGen=%d, want 12 and 8", u.height, u.cache.geom)
	}
}

// stepSize runs one watcher poll whose height reader reports h, or panics when
// the context is stale.
func stepSize(u *uiState, h int) bool {
	u.liveHeight = func() int { return h }
	return u.sizeStep()
}

func TestSizeStepFollowsHeightChange(t *testing.T) {
	u := newUIState()
	u.height = 20
	touched := 0
	u.invalidate = func() { touched++ }
	if !stepSize(u, 20) {
		t.Fatal("watcher stopped while the UI was open")
	}
	if touched != 0 || u.height != 20 {
		t.Fatalf("same height: touched=%d height=%d, want 0 and 20", touched, u.height)
	}
	if !stepSize(u, 12) {
		t.Fatal("watcher stopped after a resize")
	}
	if u.height != 12 || touched != 1 {
		t.Fatalf("after resize height=%d touched=%d, want 12 and 1", u.height, touched)
	}
}

func TestSizeStepIgnoresUnknownHeight(t *testing.T) {
	u := newUIState()
	u.height = 20
	touched := 0
	u.invalidate = func() { touched++ }
	if !stepSize(u, 0) {
		t.Fatal("watcher stopped on an unknown height")
	}
	if u.height != 20 || touched != 0 {
		t.Fatalf("unknown height: height=%d touched=%d, want 20 and 0", u.height, touched)
	}
	if !stepSize(u, -3) {
		t.Fatal("watcher stopped on a negative height")
	}
	if u.height != 20 {
		t.Fatalf("negative height stored: %d", u.height)
	}
	// One row is a legal terminal; only zero and below mean "not reported".
	if !stepSize(u, 1) {
		t.Fatal("watcher stopped on a one-row terminal")
	}
	if u.height != 1 || touched != 1 {
		t.Fatalf("one-row height: height=%d touched=%d, want 1 and 1", u.height, touched)
	}
}

func TestSizeStepStopsWhenClosed(t *testing.T) {
	u := newUIState()
	u.quit = true
	if stepSize(u, 20) {
		t.Fatal("watcher kept polling after quit")
	}
	u = newUIState()
	if u.sizeStep() {
		t.Fatal("watcher kept polling with no height reader")
	}
}

// The watcher runs off the render path, so nothing else would notice it
// looping forever. One poll after quit must end it.
func TestWatchSizeStopsOnQuit(t *testing.T) {
	u := newUIState()
	u.quit = true
	done := make(chan struct{})
	go func() {
		u.watchSize()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watchSize kept polling after quit")
	}
}

// A host that has not reported a height leaves the overlay at its last size,
// and a one-row terminal is still a real size.
func TestRenderIgnoresUnreportedHeight(t *testing.T) {
	u := newUIState()
	u.mount = 1
	u.width, u.height = 80, 20
	u.turns = []uiTurn{{
		HasUser:  true,
		Messages: []uiMessage{{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: strings.Repeat("line\n", 100)}}}},
	}}
	c := &overlayComponent{u: u, mount: 1}
	u.liveHeight = func() int { return 0 }
	if got := len(c.Render(80)); got != 20-u.dock.rows {
		t.Fatalf("unreported height rendered %d rows, want %d", got, 20-u.dock.rows)
	}
	u.liveHeight = func() int { return 1 }
	if got := len(c.Render(80)); got != 1 {
		t.Fatalf("one-row terminal rendered %d rows, want 1", got)
	}
}

// The frame cache keys on the generation, so a transcript that changed under
// the same size must draw the new content.
func TestRenderRebuildsWhenTranscriptChanges(t *testing.T) {
	u := newUIState()
	u.mount = 1
	u.width, u.height = 80, 20
	u.turns = []uiTurn{{
		HasUser:  true,
		Messages: []uiMessage{{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: "first answer"}}}},
	}}
	c := &overlayComponent{u: u, mount: 1}
	first := c.Render(80)
	u.turns[0].Messages[0].Blocks[0].Text = "second answer"
	u.touch()
	second := c.Render(80)
	if slices.Equal(first, second) {
		t.Fatal("a changed transcript drew the cached frame")
	}
	if joined := strings.Join(second, "\n"); !strings.Contains(joined, "second answer") {
		t.Fatalf("new text missing from the frame:\n%s", joined)
	}
}

// A host that reports its dock sets the frame height exactly, and its report
// outranks the local estimate from the editor text.
func TestRenderTakesTheHostsDockHeight(t *testing.T) {
	u := newUIState()
	u.mount = 1
	u.width, u.height = 80, 20
	u.dock.rows = 4
	u.turns = []uiTurn{{
		HasUser:  true,
		Messages: []uiMessage{{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: strings.Repeat("line\n", 100)}}}},
	}}
	if !u.setDockRows(9) {
		t.Fatal("a 9-row dock was not stored")
	}
	c := &overlayComponent{u: u, mount: 1}
	if got := len(c.Render(80)); got != 20-9 {
		t.Fatalf("frame = %d rows, want %d for a 9-row dock", got, 20-9)
	}
	if u.measureDock(80) {
		t.Fatal("the estimate overrode the host's dock")
	}
	if u.dock.rows != 9 {
		t.Fatalf("estimate changed the host dock to %d", u.dock.rows)
	}
}

// Render runs while the host is blocked waiting for the frame, so a host call
// from it would wait for a loop that waits for Render. The dock must come from
// the poller, never from inside Render.
func TestRenderDoesNotCallTheHost(t *testing.T) {
	u := newUIState()
	u.mount = 1
	u.width, u.height = 80, 20
	u.liveDock = func() (int, error) {
		panic("host call from Render")
	}
	c := &overlayComponent{u: u, mount: 1}
	c.Render(80)
}

func TestRenderKeepsTheEstimateWithoutAHostDock(t *testing.T) {
	u := newUIState()
	u.mount = 1
	u.width, u.height = 80, 20
	u.dock.rows = 4
	u.liveDock = func() (int, error) { return 0, nil }
	c := &overlayComponent{u: u, mount: 1}
	if got := len(c.Render(80)); got != 20-4 {
		t.Fatalf("frame = %d rows, want %d with no host dock", got, 20-4)
	}
	if u.dock.fromHost {
		t.Fatal("a zero dock was taken as a report")
	}
}

func TestSizeStepRedrawsOnADockChange(t *testing.T) {
	u := newUIState()
	u.height, u.dock.rows = 20, 4
	u.liveHeight = func() int { return 20 }
	dock := 4
	u.liveDock = func() (int, error) { return dock, nil }
	touched := 0
	u.invalidate = func() { touched++ }
	if !u.sizeStep() || touched != 0 {
		t.Fatalf("quiet tick touched=%d, want 0", touched)
	}
	dock = 11 // a selector took the editor slot
	if !u.sizeStep() {
		t.Fatal("watcher stopped on a dock change")
	}
	if touched != 1 || u.dock.rows != 11 {
		t.Fatalf("touched=%d dockRows=%d, want 1 and 11", touched, u.dock.rows)
	}
}

func TestSetDockRowsRejectsAnUnreportedDock(t *testing.T) {
	u := newUIState()
	u.dock.rows = 4
	if u.setDockRows(0) || u.setDockRows(-2) {
		t.Fatal("an unreported dock counted as a change")
	}
	if u.dock.fromHost || u.dock.rows != 4 {
		t.Fatalf("unreported dock stored: fromHost=%v rows=%d", u.dock.fromHost, u.dock.rows)
	}
}

func TestSetDockRowsAcceptsOneRow(t *testing.T) {
	u := newUIState()
	u.dock.rows = 4
	if !u.setDockRows(1) {
		t.Fatal("a one-row dock was not reported")
	}
	if u.dock.rows != 1 || !u.dock.fromHost {
		t.Fatalf("one-row dock: rows=%d fromHost=%v, want 1 and true", u.dock.rows, u.dock.fromHost)
	}
}

func TestCommandDetailMovesMetadataUnderWhenTheRowIsTooNarrow(t *testing.T) {
	u := newUIState()
	call := uiBlock{Kind: "toolCall", ID: "t", Name: "bash", Args: map[string]any{
		"command": "go test ./... -run TestTheWholeSuite"}}
	u.tools["t"] = commandRun{Name: "bash", Command: "go test ./... -run TestTheWholeSuite", Done: true, Error: true,
		Result: "FAIL\n[exit 1, 2.3s]"}
	lines := stripANSI(strings.Join(u.commandDetail(call, false, detailFirst, 30), "\n"))
	rows := strings.Split(lines, "\n")
	if len(rows) < 2 {
		t.Fatalf("narrow row did not move its metadata underneath:\n%s", lines)
	}
	if strings.Contains(rows[0], "2.3s") {
		t.Fatalf("narrow command row still carries its status:\n%s", lines)
	}
	if !strings.Contains(rows[1], "󰔛 2.3s · 󰈆  1") {
		t.Fatalf("status row is missing or in the wrong place:\n%s", lines)
	}
}
