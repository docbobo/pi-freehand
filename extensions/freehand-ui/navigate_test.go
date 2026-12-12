package freehandui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	sdktui "github.com/Pi-in-Go/PiG/extensions/sdk/tui"
)

// longThread fills the transcript with prompts far taller than one screen.
func longThread(n int) *uiState {
	u := newUIState()
	u.width, u.height = 80, 10
	u.dock.rows = 4
	for i := 0; i < n; i++ {
		u.turns = append(u.turns, uiTurn{HasUser: true, Prompt: fmt.Sprintf("prompt %02d", i), Done: true})
	}
	return u
}

func TestScrollbarAppearsOnlyWhenTheThreadOverflows(t *testing.T) {
	short := newUIState()
	short.width, short.height = 80, 20
	short.turns = []uiTurn{{HasUser: true, Prompt: "one prompt", Done: true}}
	short.render(80, 20)
	if short.frame.maxScroll != 0 {
		t.Fatalf("a thread that fits reported %d rows to scroll", short.frame.maxScroll)
	}

	u := longThread(20)
	lines := u.render(80, 10)
	if len(lines) != 6 {
		t.Fatalf("body has %d rows, want 6", len(lines))
	}
	thumbs, tracks := 0, 0
	for _, line := range lines {
		plain := stripANSI(line)
		if width := sdktui.VisibleWidth(plain); width != 80 {
			t.Fatalf("scrollbar row is %d cells, want 80: %q", width, plain)
		}
		switch {
		case strings.HasSuffix(plain, "┃"):
			thumbs++
		case strings.HasSuffix(plain, "│"):
			tracks++
		}
	}
	if thumbs == 0 || tracks == 0 {
		t.Fatalf("scrollbar rows: %d thumb, %d track", thumbs, tracks)
	}
}

func TestClickOnAFoldedSummaryCyclesDetailAndKeepsTheView(t *testing.T) {
	u := newUIState()
	u.width, u.height = 80, 20
	u.dock.rows = 4
	u.toolStart("1", "bash", "echo hi", "", 0, false)
	u.toolEnd("1", false, time.Second, "hi\n")
	u.turns = []uiTurn{
		{HasUser: true, Prompt: "run it", Done: true},
		{HasUser: true, Prompt: "run it again", Messages: []uiMessage{{
			Role:   "assistant",
			Blocks: []uiBlock{{Kind: "toolCall", ID: "1", Name: "bash", Args: map[string]any{"command": "echo hi"}}},
		}}},
	}
	before := u.thread.detail
	row := -1
	for i, line := range u.render(80, 20) {
		if strings.Contains(stripANSI(line), "Ran 1 shell command") {
			row = i
			break
		}
	}
	if row < 0 {
		t.Fatalf("no folded run summary in:\n%s", strings.Join(u.render(80, 20), "\n"))
	}
	scroll := u.scroll
	if !u.click(4, row) {
		t.Fatal("click on the summary was not taken")
	}
	if u.thread.detail == before {
		t.Fatal("click on the summary did not walk the detail modes")
	}
	if u.scroll != scroll {
		t.Fatalf("click moved the view from %d to %d", scroll, u.scroll)
	}
	if u.flash == "" {
		t.Fatal("click on the summary gave no detail flash")
	}
}

func TestClickOnTheScrollbarMovesTheView(t *testing.T) {
	u := longThread(20)
	u.render(80, 10)
	if u.scroll != 0 {
		t.Fatalf("a fresh view is not at the tail: scroll %d", u.scroll)
	}
	if !u.click(79, 0) {
		t.Fatal("click on the scrollbar was not taken")
	}
	if u.scroll == 0 {
		t.Fatal("click at the top of the scrollbar did not move the view")
	}
	lines := u.render(80, 10)
	if strings.Contains(strings.Join(lines, "\n"), "prompt 19") {
		t.Fatalf("the view did not move off the tail:\n%s", strings.Join(lines, "\n"))
	}
}

func TestAltArrowKeysJumpBetweenPrompts(t *testing.T) {
	u := longThread(20)
	u.render(80, 10)

	u.scrollKey("\x1b[1;3A")
	u.render(80, 10)
	if u.frame.start == 0 {
		t.Fatal("alt+up did not move the view")
	}
	if !slices.Contains(u.frame.users, u.frame.start) {
		t.Fatalf("alt+up put row %d at the top, not a prompt row %v", u.frame.start, u.frame.users)
	}
	first := u.frame.start

	u.scrollKey("\x1b[1;3A")
	u.render(80, 10)
	if u.frame.start >= first {
		t.Fatalf("second alt+up went to row %d, not before %d", u.frame.start, first)
	}

	u.scrollKey("\x1b[1;3B")
	u.render(80, 10)
	if u.frame.start != first {
		t.Fatalf("alt+down went to row %d, want %d", u.frame.start, first)
	}

	u.scrollKey("\x1b[1;3F") // alt+end
	u.render(80, 10)
	if u.scroll != 0 {
		t.Fatalf("alt+end left scroll at %d, want the tail", u.scroll)
	}
}
