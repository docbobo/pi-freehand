package freehandui

import (
	"strings"
	"unicode"

	sdktui "github.com/Pi-in-Go/PiG/extensions/sdk/tui"
)

// dock is the rows the host's editor and footer occupy below the overlay:
// the editor's border and content rows, its completion list and the footer.
// The host's own report wins; without one the rows are estimated from the
// editor text, and a paste reserves the rows the host editor is about to draw
// before it sees the key. The overlay holds u.mu while calling it.
type dock struct {
	rows     int
	fromHost bool
}

// report stores the host's dock height. A reported dock is authoritative: the
// local estimate stops applying.
func (d *dock) report(rows int) (int, bool) {
	if rows <= 0 { // the host reports 0 when it cannot describe the dock
		return d.rows, false
	}
	d.fromHost = true
	return d.set(rows)
}

func (d *dock) set(rows int) (int, bool) {
	if rows == d.rows {
		return d.rows, false
	}
	d.rows = rows
	return rows, true
}

// estimate stores the height the editor text draws, unless the host reported
// one. It may shrink: the estimate follows the text.
func (d *dock) estimate(rows int) (int, bool) {
	if d.fromHost {
		return d.rows, false
	}
	return d.set(rows)
}

// grow reserves rows for a paste before the host editor has drawn it. It only
// grows; the next measurement lowers the dock again if the paste replaced
// existing text.
func (d *dock) grow(rows int) (int, bool) {
	if d.fromHost || rows <= d.rows {
		return d.rows, false
	}
	return d.set(rows)
}

// measure is the height the editor draws for text: its content rows, an open
// completion list, and the top border, bottom border and footer.
func (d *dock) measure(text string, width, height int) int {
	content := editorRows(text, max(1, width-3), editorLineLimit(height))
	content += completionRows(text)
	return content + 3
}

// completionRows is the extra dock height an open completion list adds. The
// overlay must end above it, or the menu it is offering is hidden behind the
// transcript. The prompt gutter's @ list shows up to eight paths and a position
// row; PiG's / list shows its five-item window below the editor frame.
func completionRows(text string) int {
	lines := strings.Split(text, "\n")
	last := strings.TrimLeft(lines[len(lines)-1], " \t")
	if strings.HasPrefix(last, "/") && !strings.ContainsAny(last, " \t") {
		return 6
	}
	fields := strings.Fields(last)
	if len(fields) > 0 && strings.HasPrefix(fields[len(fields)-1], "@") {
		return 9
	}
	return 0
}

// editorLineLimit is the editor's visible-line window: 30% of the terminal
// rows, at least 5.
func editorLineLimit(height int) int {
	return max(5, height*3/10)
}

// editorRows lays text out the way PiG's editor does and counts the content
// rows it draws, capped at the visible window.
func editorRows(text string, width, limit int) int {
	rows := 0
	for _, line := range strings.Split(text, "\n") {
		rows += wrappedRows(line, width)
	}
	if rows < 1 {
		rows = 1
	}
	return min(rows, max(1, limit))
}

// wrappedRows counts the rows one logical line takes at width, breaking at a
// space when the editor's word wrap would.
func wrappedRows(line string, width int) int {
	if line == "" {
		return 1
	}
	width = max(1, width)
	runes := []rune(line)
	rows, used, space := 1, 0, -1
	for i, r := range runes {
		w := max(0, sdktui.VisibleWidth(string(r)))
		if used+w > width && used > 0 {
			if space >= 0 && used-space+w <= width {
				used -= space
			} else {
				used = 0
			}
			rows++
			space = -1
		}
		used += w
		if i+1 < len(runes) && unicode.IsSpace(r) && !unicode.IsSpace(runes[i+1]) {
			space = used
		}
	}
	return rows
}

func bracketedPasteBody(data string) (string, bool) {
	const open, close = "\x1b[200~", "\x1b[201~"
	start := strings.Index(data, open)
	if start < 0 {
		return "", false
	}
	start += len(open)
	end := strings.Index(data[start:], close)
	if end < 0 {
		return "", false
	}
	return data[start : start+end], true
}

// pasteDockRows is the dock height after inserting a pasted block into the
// editor at the cursor. Appending the block keeps the line count the editor
// will draw; a paste that replaces a selection only over-counts, which leaves
// a gap for the next measurement instead of covering the editor.
func pasteDockRows(text, body string, width, height int) int {
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	predicted := text + body
	content := editorRows(predicted, max(1, width-3), editorLineLimit(height))
	content += completionRows(predicted)
	return content + 3
}

// dockHeightOf reads the host's dock height without letting a stale context,
// or a host that cannot report it, panic the caller.
func dockHeightOf(read func() (int, error)) (rows int, ok bool) {
	defer func() { _ = recover() }()
	rows, err := read()
	return rows, err == nil
}
