package freehandui

import (
	"strings"
	"testing"
	"time"

	sdktui "github.com/Pi-in-Go/PiG/extensions/sdk/tui"
)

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
