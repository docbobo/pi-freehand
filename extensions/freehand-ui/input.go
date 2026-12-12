package freehandui

import (
	"strings"
	"time"
	"unicode"

	sdktui "github.com/Pi-in-Go/PiG/extensions/sdk/tui"
)

// promptInput is the text in the host editor: the edit buffer, its cursor, the
// submitted history and the Ctrl+C quit arming. It knows nothing about the
// host; handleInput turns its answers into sends, aborts and quits.
type promptInput struct {
	input     []rune
	cursor    int
	history   []string
	histIndex int
	quitArmed time.Time
}

// inputAction is what a key asks the overlay to do with the host.
type inputAction int

const (
	inputNone inputAction = iota
	inputSubmit
	inputQuit
	inputAbort
	inputQuitArm
)

// snapshot copies the buffer for one frame.
func (u *promptInput) snapshot() *promptInput {
	if u == nil {
		return &promptInput{}
	}
	return &promptInput{
		input:     append([]rune(nil), u.input...),
		cursor:    u.cursor,
		history:   append([]string(nil), u.history...),
		histIndex: u.histIndex,
		quitArmed: u.quitArmed,
	}
}

// handleKey edits the buffer or names the host action. handled is false for
// keys the input does not own, such as the transcript's scroll keys.
func (u *promptInput) handleKey(data string, width int) (inputAction, bool) {
	switch {
	case sdktui.MatchesKey(data, sdktui.Key.Escape):
		if len(u.input) > 0 {
			u.input, u.cursor = nil, 0
		}
		return inputNone, true
	case sdktui.MatchesKey(data, sdktui.Key.Ctrl("c")):
		if len(u.input) > 0 {
			u.input, u.cursor = nil, 0
			u.quitArmed = time.Time{}
			return inputNone, true
		}
		if !u.quitArmed.IsZero() && time.Since(u.quitArmed) < 700*time.Millisecond {
			return inputQuit, true
		}
		u.quitArmed = time.Now()
		return inputQuitArm, true
	case sdktui.MatchesKey(data, sdktui.Key.Ctrl("d")):
		if len(u.input) == 0 {
			return inputQuit, true
		}
		u.deleteAt()
		return inputNone, true
	case sdktui.MatchesKey(data, sdktui.Key.Shift(sdktui.Key.Enter)), sdktui.MatchesKey(data, sdktui.Key.Ctrl("j")):
		u.insert("\n")
		return inputNone, true
	case sdktui.MatchesKey(data, sdktui.Key.Enter), sdktui.MatchesKey(data, sdktui.Key.Return):
		return inputSubmit, true
	case sdktui.MatchesKey(data, sdktui.Key.Backspace):
		if u.cursor > 0 {
			u.input = append(u.input[:u.cursor-1], u.input[u.cursor:]...)
			u.cursor--
		}
		return inputNone, true
	case sdktui.MatchesKey(data, sdktui.Key.Delete):
		u.deleteAt()
		return inputNone, true
	case sdktui.MatchesKey(data, sdktui.Key.Left):
		if u.cursor > 0 {
			u.cursor--
		}
		return inputNone, true
	case sdktui.MatchesKey(data, sdktui.Key.Right):
		if u.cursor < len(u.input) {
			u.cursor++
		}
		return inputNone, true
	case sdktui.MatchesKey(data, sdktui.Key.Home), sdktui.MatchesKey(data, sdktui.Key.Ctrl("a")):
		u.cursor = u.lineStartAt(u.cursor)
		return inputNone, true
	case sdktui.MatchesKey(data, sdktui.Key.End), sdktui.MatchesKey(data, sdktui.Key.Ctrl("e")):
		u.cursor = u.lineEndAt(u.cursor)
		return inputNone, true
	case sdktui.MatchesKey(data, sdktui.Key.Ctrl("u")):
		start := u.lineStartAt(u.cursor)
		u.input = append(u.input[:start], u.input[u.cursor:]...)
		u.cursor = start
		return inputNone, true
	case sdktui.MatchesKey(data, sdktui.Key.Ctrl("k")):
		end := u.lineEndAt(u.cursor)
		u.input = append(u.input[:u.cursor], u.input[end:]...)
		return inputNone, true
	case sdktui.MatchesKey(data, sdktui.Key.Ctrl("w")):
		for u.cursor > 0 && unicode.IsSpace(u.input[u.cursor-1]) {
			u.deleteAt()
		}
		for u.cursor > 0 && !unicode.IsSpace(u.input[u.cursor-1]) {
			u.deleteAt()
		}
		return inputNone, true
	case sdktui.MatchesKey(data, sdktui.Key.Up):
		if len(u.input) == 0 {
			u.historyPrev()
		} else {
			u.moveCursorVertical(-1, width)
		}
		return inputNone, true
	case sdktui.MatchesKey(data, sdktui.Key.Down):
		if len(u.input) == 0 {
			u.historyNext()
		} else {
			u.moveCursorVertical(1, width)
		}
		return inputNone, true
	}
	if ch, ok := sdktui.DecodePrintableKey(data); ok {
		u.insert(ch)
		return inputNone, true
	}
	if text, ok := printableChunk(data); ok {
		u.insert(text)
		return inputNone, true
	}
	return inputNone, false
}

// take trims and clears the buffer for a submit, and records it in history.
func (u *promptInput) take() (string, bool) {
	text := strings.TrimSpace(string(u.input))
	if text == "" {
		return "", false
	}
	u.history = append(u.history, text)
	if len(u.history) > uiMaxHistory {
		u.history = u.history[len(u.history)-uiMaxHistory:]
	}
	u.histIndex = len(u.history)
	u.input, u.cursor = nil, 0
	return text, true
}

func (u *promptInput) setValue(text string) {
	u.input = []rune(text)
	u.cursor = len(u.input)
}

func (u *promptInput) lineStartAt(cursor int) int {
	cursor = min(cursor, len(u.input))
	for i := cursor; i > 0; i-- {
		if u.input[i-1] == '\n' {
			return i
		}
	}
	return 0
}

func (u *promptInput) lineEndAt(cursor int) int {
	cursor = min(cursor, len(u.input))
	for i := cursor; i < len(u.input); i++ {
		if u.input[i] == '\n' {
			return i
		}
	}
	return len(u.input)
}

func (u *promptInput) moveCursorVertical(delta, width int) {
	if width <= 0 {
		width = 80
	}
	rows, cur := u.inputRows(width)
	target := cur + delta
	if target < 0 || target >= len(rows) {
		return
	}
	col := sdktui.VisibleWidth(string(u.input[rows[cur].start:u.cursor]))
	off, w := rows[target].start, 0
	for off < rows[target].end {
		cw := sdktui.VisibleWidth(string(u.input[off]))
		if w+cw > col {
			break
		}
		w += cw
		off++
	}
	u.cursor = off
}

func (u *promptInput) insert(text string) {
	u.quitArmed = time.Time{}
	runes := []rune(text)
	if len(u.input)+len(runes) > uiMaxInput {
		runes = runes[:max(0, uiMaxInput-len(u.input))]
	}
	out := make([]rune, 0, len(u.input)+len(runes))
	out = append(out, u.input[:u.cursor]...)
	out = append(out, runes...)
	out = append(out, u.input[u.cursor:]...)
	u.input, u.cursor = out, u.cursor+len(runes)
}

func (u *promptInput) deleteAt() {
	if u.cursor < len(u.input) {
		u.input = append(u.input[:u.cursor], u.input[u.cursor+1:]...)
	}
}

func (u *promptInput) historyPrev() {
	if len(u.history) == 0 {
		return
	}
	if u.histIndex <= 0 || u.histIndex > len(u.history) {
		u.histIndex = len(u.history)
	}
	u.histIndex--
	u.input = []rune(u.history[u.histIndex])
	u.cursor = len(u.input)
}

func (u *promptInput) historyNext() {
	if len(u.history) == 0 {
		return
	}
	u.histIndex++
	if u.histIndex >= len(u.history) {
		u.histIndex = len(u.history)
		u.input, u.cursor = nil, 0
		return
	}
	u.input = []rune(u.history[u.histIndex])
	u.cursor = len(u.input)
}

// inputRows lays the buffer out at width, splitting on newlines and soft
// wrapping each logical line. It reports the row that holds the cursor.
func (u *promptInput) inputRows(width int) ([]uiInputRow, int) {
	avail := max(1, width-sdktui.VisibleWidth(uiInputMark))
	r := u.input
	cursor := min(u.cursor, len(r))
	rows := make([]uiInputRow, 0, 8)
	start, w := 0, 0
	for i := 0; i < len(r); i++ {
		if r[i] == '\n' {
			rows = append(rows, uiInputRow{start, i})
			start, w = i+1, 0
			continue
		}
		cw := sdktui.VisibleWidth(string(r[i]))
		if w+cw > avail && i > start {
			rows = append(rows, uiInputRow{start, i})
			start, w = i, 0
		}
		w += cw
	}
	rows = append(rows, uiInputRow{start, len(r)})
	cur := len(rows) - 1
	for i := len(rows) - 1; i >= 0; i-- {
		if rows[i].start <= cursor {
			cur = i
			break
		}
	}
	return rows, cur
}

// inputLines draws the editor. A prompt taller than a few rows scrolls, so the
// conversation keeps its space; the window follows the cursor.
func (u *promptInput) inputLines(width, height int) []string {
	prefixW := sdktui.VisibleWidth(uiInputMark)
	rows, cur := u.inputRows(width)
	maxRows := max(1, min(len(rows), min(10, max(1, height-3))))
	first := 0
	if cur >= maxRows {
		first = cur - maxRows + 1
	}
	if first+maxRows > len(rows) {
		first = max(0, len(rows)-maxRows)
	}
	r := u.input
	lines := make([]string, 0, maxRows)
	for i := first; i < first+maxRows; i++ {
		row := rows[i]
		mark := uiInputMark
		if i > first {
			mark = strings.Repeat(" ", prefixW)
		}
		if i != cur {
			lines = append(lines, truncateLine(mark+string(r[row.start:row.end]), width))
			continue
		}
		before := string(r[row.start:min(u.cursor, row.end)])
		at, after := " ", ""
		if u.cursor < row.end {
			at = string(r[u.cursor])
			after = string(r[u.cursor+1 : row.end])
		}
		lines = append(lines, truncateLine(mark+before+"\x1b[7m"+at+"\x1b[0m"+after, width))
	}
	return lines
}
