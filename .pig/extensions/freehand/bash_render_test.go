package freehand

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

func TestBashSummaryText(t *testing.T) {
	commands := []string{
		"rg foo", "rg bar", "grep -n x .", "find . -name '*.go'",
		"cat a", "head b", "tail c",
		"ls", "ls -la", "tree", "ls /tmp", "ls /var",
		"go test ./...", "make", "git status", "pwd",
	}
	want := "Searched for 4 patterns, read 3 files, listed 5 directories, ran 4 shell commands"
	if got := bashSummaryText(commands, 0, false); got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
	active := bashSummaryText(commands, 0, true)
	if !strings.HasPrefix(active, "Searching for 4 patterns, reading 3 files") || !strings.HasSuffix(active, "…") {
		t.Fatalf("active summary = %q", active)
	}
	if got := bashSummaryText(commands, 2, false); !strings.HasSuffix(got, " · 2 failed") {
		t.Fatalf("failed summary = %q", got)
	}
}

func TestBashRunSummaryMovesToLastDone(t *testing.T) {
	b := newBashRun()
	b.start("a", "rg foo")
	b.start("b", "cat file")
	var invalidated []string
	b.remember("a", func() { invalidated = append(invalidated, "a") })
	b.remember("b", func() { invalidated = append(invalidated, "b") })

	b.end("a", false, false)
	invalidated = nil
	if !b.summaryCard("a") {
		t.Fatal("first finished call did not draw the summary")
	}
	if b.summaryCard("b") {
		t.Fatal("running call drew the summary")
	}
	b.end("b", true, false)
	if b.summaryCard("a") {
		t.Fatal("summary stayed on the earlier call")
	}
	if !b.summaryCard("b") {
		t.Fatal("summary did not move to the last finished call")
	}
	seen := map[string]bool{}
	for _, id := range invalidated {
		seen[id] = true
	}
	if !seen["a"] || !seen["b"] {
		t.Fatalf("invalidated %v, want the old and new block cards", invalidated)
	}
	commands, failed, active := b.turnSummary("b")
	if len(commands) != 2 || failed != 1 || active {
		t.Fatalf("turn = %v failed=%d active=%v", commands, failed, active)
	}
}

func TestBashRenderCollapsesFinishedCalls(t *testing.T) {
	b := newBashRun()
	b.start("a", "rg foo")
	if lines := b.callLines(sdk.UITheme{}, 80, 0, "a", "rg foo"); len(lines) != 1 || !strings.Contains(lines[0], "rg foo") {
		t.Fatalf("running call = %v", lines)
	}
	b.end("a", false, false)
	if lines := b.callLines(sdk.UITheme{}, 80, 0, "a", "rg foo"); len(lines) != 0 {
		t.Fatalf("finished call = %v, want the block card to draw it", lines)
	}
	if lines := b.resultLines(sdk.UITheme{}, 80, 0, "a", "rg foo", "", nil, false); len(lines) != 2 ||
		!strings.Contains(lines[0], "rg foo") || !strings.Contains(lines[0], bashBranch) ||
		strings.TrimSpace(lines[1]) != bashPipe {
		t.Fatalf("running block = %v, want the command and its pipe spacer only", lines)
	}
	b.endTurn()
	if lines := b.resultLines(sdk.UITheme{}, 80, 0, "a", "rg foo", "", nil, false); len(lines) != 3 ||
		!strings.Contains(lines[2], "Searched for 1 pattern") || !strings.Contains(lines[2], bashElbow) || !strings.Contains(lines[2], "\u2713") {
		t.Fatalf("summary block = %v, want the elbow and tick after the pipe spacer", lines)
	}
	empty := b.resultLines(sdk.UITheme{}, 80, 0, "b", "cat x", "", nil, false)
	if len(empty) != 0 {
		t.Fatalf("unknown card drew %v", empty)
	}
	output := b.resultLines(sdk.UITheme{}, 80, 0, "a", "rg foo", "", []map[string]any{{"type": "text", "text": "out\nmore"}}, true)
	if len(output) != 5 || !strings.Contains(output[0], "rg foo") || !strings.Contains(output[1], "out") ||
		!strings.Contains(output[2], "more") || strings.TrimSpace(output[3]) != bashPipe || !strings.Contains(output[4], bashElbow) {
		t.Fatalf("expanded block = %v", output)
	}
}

func TestCurrentTurnAborted(t *testing.T) {
	b := newBashRun()
	b.newTurn()
	b.start("a", "sleep 60")
	if b.currentTurnAborted() {
		t.Fatal("a running call counted as aborted")
	}
	b.end("a", true, true)
	if !b.currentTurnAborted() {
		t.Fatal("the aborted call was not seen")
	}
	b.newTurn()
	if b.currentTurnAborted() {
		t.Fatal("a new turn inherited the abort")
	}
}

func TestBashAbortClosesAsInterrupted(t *testing.T) {
	if !abortedResult("Operation aborted") || !abortedResult("Aborted after 2 retry attempts") || abortedResult("out\n[exit 1, 0.0s]") {
		t.Fatal("abortedResult did not recognise the abort notices")
	}
	if !resultAborted(map[string]any{"details": map[string]any{"killed": true}, "content": []any{map[string]any{"type": "text", "text": "[killed after 120s timeout]"}}}) {
		t.Fatal("a killed result was not read as aborted")
	}
	b := newBashRun()
	b.start("a", "sleep 60")
	b.end("a", true, true)
	b.endTurn()
	lines := b.resultLines(sdk.UITheme{}, 80, 0, "a", "", "", nil, false)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "Interrupted") || !strings.Contains(joined, "tell the model what to do instead") {
		t.Fatalf("aborted block = %q", joined)
	}
	if strings.Contains(joined, "\u2713") || strings.Contains(joined, "Ran 1 shell command") || strings.Contains(joined, "1 failed") {
		t.Fatalf("aborted block invented a result: %q", joined)
	}
	commands, failed, active := b.turnSummary("a")
	if len(commands) != 1 || failed != 0 || active {
		t.Fatalf("aborted turn = %v failed=%d active=%v", commands, failed, active)
	}
}

func TestBashOutputLanguage(t *testing.T) {
	cases := map[string]string{
		"cat main.go":              "go",
		"head -n 5 data.json":      "json",
		"tail -20 notes.md":        "markdown",
		"bat --plain x.rs":         "rust",
		"git diff":                 "diff",
		"git show HEAD -- a.py":    "diff",
		"jq . package.json":        "json",
		"ls -la":                   "",
		"rg foo | head":            "",
		"rg foo | jq .":            "json",
		"cat file.unknownext":      "",
		"go test -json ./...":      "json",
		"kubectl get pods -o yaml": "yaml",
		"kubectl get pods -o wide": "",
		"docker inspect web":       "json",
		"git log -p":               "diff",
		"git log --oneline":        "",
		"git format-patch HEAD~1":  "diff",
		"sed -n '1,20p' main.go":   "go",
		"sort main.go":             "go",
		"rg foo":                   "",
	}
	for command, want := range cases {
		if got := bashOutputLanguage(command); got != want {
			t.Errorf("bashOutputLanguage(%q) = %q, want %q", command, got, want)
		}
	}
}

func TestBashHighlightIsCached(t *testing.T) {
	b := newBashRun()
	first := b.highlighted("out:a", "", "package main\n", "go")
	second := b.highlighted("out:a", "", "package main\n", "go")
	if len(first) == 0 {
		t.Fatal("no highlighted lines")
	}
	if len(second) != len(first) || &first[0] != &second[0] {
		t.Fatal("highlight ran again instead of using the cache")
	}
	if got := b.highlighted("out:a", "", "package main\n", ""); got != nil {
		t.Fatalf("no language highlighted %v", got)
	}
	if got := b.highlighted("out:a", "", strings.Repeat("x", 60001), "go"); got != nil {
		t.Fatal("an oversized result was highlighted")
	}
}

func TestBashOutputLanguageOverride(t *testing.T) {
	b := newBashRun()
	b.start("a", "ls")
	b.end("a", false, false)
	lines := b.resultLines(sdk.UITheme{}, 80, 0, "a", "ls", "json", []map[string]any{{"type": "text", "text": "{\"a\": 1}"}}, true)
	found := false
	for _, line := range lines {
		if strings.Contains(line, "\"a\"") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expanded block = %v, want the json line", lines)
	}
}

func TestBashSeedTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.freehand-transcript.jsonl")
	lines := []string{
		`{"role":"user","content":[{"type":"text","text":"go"}]}`,
		`{"role":"assistant","content":[{"type":"toolCall","id":"a","name":"bash","arguments":{"command":"ls"}}]}`,
		`{"role":"toolResult","toolCallId":"a","isError":false}`,
		`{"role":"assistant","content":[{"type":"toolCall","id":"b","name":"bash","arguments":{"command":"rg x"}}]}`,
		`{"role":"toolResult","toolCallId":"b","isError":true}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := newBashRun()
	b.seedTranscript(path)
	if b.summaryCard("a") || !b.summaryCard("b") {
		t.Fatal("seeded summary did not land on the last finished call")
	}
	commands, failed, active := b.turnSummary("b")
	if len(commands) != 2 || failed != 1 || active {
		t.Fatalf("seeded turn = %v failed=%d active=%v", commands, failed, active)
	}
	if lines := b.resultLines(sdk.UITheme{}, 100, 0, "b", "", "", nil, false); len(lines) != 5 {
		t.Fatalf("seeded block = %v, want two command rows, two spacers and the elbow", lines)
	}
	b.newTurn()
	if b.turn != 2 {
		t.Fatalf("next turn = %d, want 2 after seeding one turn", b.turn)
	}
}

func TestBashExpandedBlockKeepsTheTree(t *testing.T) {
	b := newBashRun()
	b.start("a", "ls")
	b.start("b", "rg foo")
	b.end("a", false, false)
	b.end("b", false, false)
	b.resultLines(sdk.UITheme{}, 80, 0, "a", "ls", "", []map[string]any{{"type": "text", "text": "scripts"}}, false)
	b.resultLines(sdk.UITheme{}, 80, 0, "b", "rg foo", "", []map[string]any{{"type": "text", "text": "a.go:1:x"}}, false)
	b.endTurn()
	lines := b.resultLines(sdk.UITheme{}, 80, 0, "b", "rg foo", "", nil, true)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "├─ $ ls") || !strings.Contains(joined, "scripts") ||
		!strings.Contains(joined, "├─ $ rg foo") || !strings.Contains(joined, "a.go:1:x") ||
		!strings.Contains(joined, bashElbow) {
		t.Fatalf("expanded block = %q", joined)
	}
	if strings.Contains(joined, "\n\n") {
		t.Fatalf("expanded block has a blank row: %q", joined)
	}
	if got := b.callLines(sdk.UITheme{}, 80, 0, "b", "rg foo"); len(got) != 0 {
		t.Fatalf("finished card still draws %q", got)
	}
}

func TestBashRunGroupsTurns(t *testing.T) {
	b := newBashRun()
	b.start("a", "ls")
	b.end("a", false, false)
	b.endTurn()
	b.newTurn()
	b.start("b", "rg x")
	b.end("b", false, false)
	if !b.summaryCard("a") || !b.summaryCard("b") {
		t.Fatal("a new turn moved the earlier turn's summary")
	}
	if lines := b.resultLines(sdk.UITheme{}, 100, 0, "a", "ls", "", nil, false); len(lines) != 3 || !strings.Contains(lines[2], "Listed 1 directory") {
		t.Fatalf("first turn summary = %v", lines)
	}
	b.endTurn()
	if lines := b.resultLines(sdk.UITheme{}, 100, 0, "b", "rg x", "", nil, false); len(lines) != 3 || !strings.Contains(lines[2], "Searched for 1 pattern") {
		t.Fatalf("second turn summary = %v", lines)
	}
}
