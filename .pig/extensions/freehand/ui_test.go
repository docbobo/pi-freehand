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

func TestLongInputKeepsContext(t *testing.T) {
	u := newUIState()
	u.input = []rune(strings.Repeat("0123456789", 10))
	before := func(line string) int {
		at := strings.Index(line, "\x1b[7m")
		if at < 0 {
			t.Fatalf("no cursor in %q", line)
		}
		return len([]rune(strings.TrimPrefix(line[:at], uiInputMark)))
	}
	u.cursor = 50
	mid := u.inputLine(60)
	if got := sdktui.VisibleWidth(mid); got != 60 {
		t.Fatalf("mid-cursor line uses %d cells, want 60: %q", got, mid)
	}
	if got := before(mid); got < 20 {
		t.Fatalf("mid-cursor line shows only %d chars before it: %q", got, mid)
	}
	u.cursor = len(u.input)
	end := u.inputLine(60)
	if got := sdktui.VisibleWidth(end); got != 60 {
		t.Fatalf("end-cursor line uses %d cells, want 60: %q", got, end)
	}
	if got := before(end); got != 56 {
		t.Fatalf("end-cursor line shows %d chars before it, want 56", got)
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
