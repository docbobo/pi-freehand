package freehand

import (
	"strings"
	"testing"
	"time"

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
		600 * time.Millisecond: "1s",
		58 * time.Second:       "58s",
		60 * time.Second:       "1m",
		63 * time.Second:       "1m 3s",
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

	lines := u.conversationLines(80)
	joined := strings.Join(lines, "\n")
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

func TestBusyLineWhileWaiting(t *testing.T) {
	u := newUIState()
	u.running = true
	u.runStart = time.Now()
	u.turns = []uiTurn{{HasUser: true, Prompt: "list the files"}}

	joined := strings.Join(u.conversationLines(80), "\n")
	if !strings.Contains(joined, "Working…") {
		t.Fatalf("waiting request shows no busy line:\n%s", joined)
	}

	// The first token replaces the busy line: streaming text is its own sign of
	// life, and two of them would say the same thing twice.
	u.streaming = &uiMessage{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: "Looking"}}}
	joined = strings.Join(u.conversationLines(80), "\n")
	if strings.Contains(joined, "Working…") {
		t.Fatalf("busy line survived the first token:\n%s", joined)
	}

	// A running tool already explains the wait.
	u.streaming = nil
	u.tools["call-9"] = uiToolState{}
	joined = strings.Join(u.conversationLines(80), "\n")
	if strings.Contains(joined, "Working…") {
		t.Fatalf("busy line competes with a running tool:\n%s", joined)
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
	u.scrollUp(20)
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
