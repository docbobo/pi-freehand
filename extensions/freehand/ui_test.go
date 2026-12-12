package freehand

import (
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
	sdktui "github.com/MichaelKinsy/PiG/extensions/sdk/tui"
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
	u.tools["call-1"] = uiToolState{Done: true}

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
	u.tools["call-2"] = uiToolState{}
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
	u.tools["call-9"] = uiToolState{Name: "bash", Command: "go test ./...", Started: time.Now()}
	joined = stripANSI(strings.Join(u.conversationLines(80), "\n"))
	if !strings.Contains(joined, "● Running…") || !strings.Contains(joined, "$ go test ./...") {
		t.Fatalf("activity line does not show the running command:\n%s", joined)
	}
	connector, activity, command := strings.Index(joined, "\n ┆\n"),
		strings.Index(joined, "● Running…"), strings.Index(joined, "$ go test ./...")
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
	u.tools["bad"] = uiToolState{Done: true, Error: true}
	joined := strings.Join(u.conversationLines(80), "\n")
	if !strings.Contains(joined, " ├─ Ran 1 shell command · 1 failed") {
		t.Fatalf("failed count missing:\n%s", joined)
	}
}

func TestSummaryCountsOtherTools(t *testing.T) {
	if got := summaryTextWithTools([]string{"ls"}, 1, false); got != "Listed 1 directory, used 1 tool" {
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
	u.dockRows = 6 // a three-line prompt: two more content rows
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
	u := newUIState()
	text := "## Plan\n\nUse `go test` and **bold** and [docs](https://example.com).\n\n```go\nfmt.Println(\"hi\")\n```\n\n- one\n- two"
	lines := stripANSI(strings.Join(u.markdown(uiBranch, uiPipe, text, 80), "\n"))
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
	u.tools["t"] = uiToolState{Name: "bash", Command: "go test ./...", Done: true, Error: true,
		Result: "ok one\nFAIL package\n[exit 1, 2.3s]"}
	lines := stripANSI(strings.Join(u.conversationLines(100), "\n"))
	for _, want := range []string{"Ran 1 shell command · 1 failed", "$ go test ./... · exit 1 · 2.3s", "FAIL package", "Worked for 1s"} {
		if !strings.Contains(lines, want) {
			t.Errorf("failed run missing %q:\n%s", want, lines)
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
	u.tools["t"] = uiToolState{Name: "bash", Command: "go test ./...", Done: true}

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
	u.tools["t"] = uiToolState{Name: "bash", Command: "git log", Done: true}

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
	u.tools["t"] = uiToolState{Name: "bash", Command: "go test ./...", Started: time.Now()}
	running := u.activityLines(80)

	if len(thinking) != len(running) {
		t.Fatalf("activity block changes height: thinking %d rows, running %d", len(thinking), len(running))
	}
	if thinking[len(thinking)-1] != "" {
		t.Fatalf("thinking leaves no empty command row: %q", thinking[len(thinking)-1])
	}
	if !strings.Contains(stripANSI(running[len(running)-1]), "$ go test ./...") {
		t.Fatalf("running command does not replace the empty row: %q", running[len(running)-1])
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
	u.tools["t"] = uiToolState{Name: "bash", Command: "sleep 60", Timeout: 30, HasTimeout: true, Done: true,
		Result: "output\n[exit 0, 0.0s]"}
	lines := stripANSI(strings.Join(u.commandDetail(call, false, 100), "\n"))
	if !strings.Contains(lines, "· timeout 30s") {
		t.Fatalf("command detail hides the model-set timeout:\n%s", lines)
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

func TestMarkdownTableRendering(t *testing.T) {
	u := newUIState()
	text := "| Process | PSS |\n|---|---:|\n| pig | 78 |\n| node cell | 125 |"
	lines := stripANSI(strings.Join(u.markdown(uiBranch, uiPipe, text, 80), "\n"))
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
	if got := len(c.Render(80)); got != 20-u.dockRows {
		t.Fatalf("tall frame = %d rows, want %d", got, 20-u.dockRows)
	}
	host = 10
	if got := len(c.Render(80)); got != 10-u.dockRows {
		t.Fatalf("after shrinking height the frame = %d rows, want %d", got, 10-u.dockRows)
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
	u.height, u.gen = 20, 7
	if u.setLiveHeight(20) {
		t.Fatal("same height reported a change")
	}
	if u.gen != 7 {
		t.Fatalf("same height bumped gen to %d", u.gen)
	}
	if !u.setLiveHeight(12) {
		t.Fatal("a new height was not reported")
	}
	if u.height != 12 || u.gen != 8 {
		t.Fatalf("after resize height=%d gen=%d, want 12 and 8", u.height, u.gen)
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
	if got := len(c.Render(80)); got != 20-u.dockRows {
		t.Fatalf("unreported height rendered %d rows, want %d", got, 20-u.dockRows)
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
	u.dockRows = 4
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
	if u.dockRows != 9 {
		t.Fatalf("estimate changed the host dock to %d", u.dockRows)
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
	u.dockRows = 4
	u.liveDock = func() (int, error) { return 0, nil }
	c := &overlayComponent{u: u, mount: 1}
	if got := len(c.Render(80)); got != 20-4 {
		t.Fatalf("frame = %d rows, want %d with no host dock", got, 20-4)
	}
	if u.dockFromHost {
		t.Fatal("a zero dock was taken as a report")
	}
}

func TestSizeStepRedrawsOnADockChange(t *testing.T) {
	u := newUIState()
	u.height, u.dockRows = 20, 4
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
	if touched != 1 || u.dockRows != 11 {
		t.Fatalf("touched=%d dockRows=%d, want 1 and 11", touched, u.dockRows)
	}
}

func TestSetDockRowsRejectsAnUnreportedDock(t *testing.T) {
	u := newUIState()
	u.dockRows = 4
	if u.setDockRows(0) || u.setDockRows(-2) {
		t.Fatal("an unreported dock counted as a change")
	}
	if u.dockFromHost || u.dockRows != 4 {
		t.Fatalf("unreported dock stored: fromHost=%v rows=%d", u.dockFromHost, u.dockRows)
	}
}

func TestSetDockRowsAcceptsOneRow(t *testing.T) {
	u := newUIState()
	u.dockRows = 4
	if !u.setDockRows(1) {
		t.Fatal("a one-row dock was not reported")
	}
	if u.dockRows != 1 || !u.dockFromHost {
		t.Fatalf("one-row dock: rows=%d fromHost=%v, want 1 and true", u.dockRows, u.dockFromHost)
	}
}
