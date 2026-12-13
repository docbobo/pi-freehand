package freehandui

import (
	"fmt"
	"strings"
	"testing"

	sdktui "github.com/Pi-in-Go/PiG/extensions/sdk/tui"
)

const wideTable = "| PR | Head | State | Merge state | Grade coverage | Labels | Checks |\n" +
	"|---|---|---|---|---|---|---|\n" +
	"| #418 | a98f3ac (was bd70b72) | OPEN | CLEAN | stale — cr/merge-low was earned on bd70b72; only the old head is graded | cr/merge-low, cr/security-unassessed (no hold) | pack-verify, Conformance, CodeQL, analyze pass; all required checks green |\n" +
	"| #419 | e0945b2 (was e828871) | OPEN | BLOCKED | stale — cr/merge-minimal was earned on e828871; only the old head is graded | cr/merge-minimal, cr/security-unassessed (no hold) | pack-verify, CodeQL, analyze pass; Conformance pending |"

// tableText is what a reader can recover from a rendered table: escapes and
// spacing removed, so a cell wrapped over several rows reads as one string.
func tableText(rows []string) string {
	var b strings.Builder
	for _, r := range stripANSI(strings.Join(rows, "\n")) {
		switch r {
		case ' ', '\t', '\n', '│', '─', '╭', '╮', '╰', '╯', '├', '┤', '┬', '┴', '┼':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func compact(s string) string {
	return tableText([]string{s})
}

// Every cell must survive whatever width the thread has. The table may wrap
// or switch to a stacked layout, but it must never drop a character.
func TestMarkdownTableKeepsEveryCell(t *testing.T) {
	renderer := markdownRenderer{}
	source := [][]string{
		{"PR", "Head", "State", "Merge state", "Grade coverage", "Labels", "Checks"},
		{"#418", "a98f3ac (was bd70b72)", "OPEN", "CLEAN",
			"stale — cr/merge-low was earned on bd70b72; only the old head is graded",
			"cr/merge-low, cr/security-unassessed (no hold)",
			"pack-verify, Conformance, CodeQL, analyze pass; all required checks green"},
		{"#419", "e0945b2 (was e828871)", "OPEN", "BLOCKED",
			"stale — cr/merge-minimal was earned on e828871; only the old head is graded",
			"cr/merge-minimal, cr/security-unassessed (no hold)",
			"pack-verify, CodeQL, analyze pass; Conformance pending"},
	}
	for _, width := range []int{209, 160, 120, 102, 80, 60, 40} {
		rows := renderer.markdown(uiBranch, uiPipe, wideTable, width)
		for _, row := range rows {
			if got := sdktui.VisibleWidth(stripANSI(row)); got > width {
				t.Fatalf("width %d: row is %d cells: %q", width, got, stripANSI(row))
			}
		}
		plain := stripANSI(strings.Join(rows, "\n"))
		if strings.Contains(plain, "╭") {
			got := gridCells(rows, len(source[0]))
			if len(got) != len(source) {
				t.Fatalf("width %d: %d rows, want %d:\n%s", width, len(got), len(source), plain)
			}
			for r := range source {
				for c := range source[r] {
					if got[r][c] != compact(source[r][c]) {
						t.Fatalf("width %d: cell %d,%d is %q, want %q:\n%s", width, r, c, got[r][c], compact(source[r][c]), plain)
					}
				}
			}
			continue
		}
		for _, row := range source {
			for _, cell := range row {
				if !strings.Contains(tableText(rows), compact(cell)) {
					t.Fatalf("width %d: stacked layout lost %q:\n%s", width, cell, plain)
				}
			}
		}
	}
}

// gridCells reads the drawn table back column by column. A logical row starts
// wherever its first cell is non-empty; wrapped continuation rows have an
// empty first cell and join the row above.
func gridCells(rows []string, cols int) [][]string {
	var out [][]string
	var cur []strings.Builder
	flush := func() {
		if cur == nil {
			return
		}
		cell := make([]string, cols)
		for i := range cur {
			cell[i] = cur[i].String()
		}
		out = append(out, cell)
	}
	for _, row := range rows {
		parts := strings.Split(stripANSI(row), "│")
		if len(parts) < cols+3 {
			continue
		}
		// The row carries the thread mark before the table's own left border.
		base := len(parts) - cols - 1
		if strings.TrimSpace(parts[base]) != "" {
			flush()
			cur = make([]strings.Builder, cols)
		}
		if cur == nil {
			continue
		}
		for i := 0; i < cols; i++ {
			cur[i].WriteString(compact(parts[base+i]))
		}
	}
	flush()
	return out
}

// A table with no body rows still shows its headers when it is stacked.
func TestMarkdownTableKeepsHeadersWithoutRows(t *testing.T) {
	renderer := markdownRenderer{}
	rows := renderer.markdown(uiBranch, uiPipe, "| PR | Head | State |\n|---|---|---|", 40)
	plain := stripANSI(strings.Join(rows, "\n"))
	for _, header := range []string{"PR", "Head", "State"} {
		if !strings.Contains(plain, header) {
			t.Fatalf("header %q was lost:\n%s", header, plain)
		}
	}
}

// A cell with no spaces must be broken rather than cut.
func TestMarkdownTableKeepsUnbreakableCells(t *testing.T) {
	renderer := markdownRenderer{}
	url := "https://example.com/pull/418/files#diff-0123456789abcdef0123456789abcdef"
	source := fmt.Sprintf("| PR | Address |\n|---|---|\n| #418 | %s |", url)
	for _, width := range []int{60, 40, 24} {
		rows := renderer.markdown(uiBranch, uiPipe, source, width)
		if !strings.Contains(tableText(rows), compact(url)) {
			t.Fatalf("width %d: address was cut: %q", width, stripANSI(strings.Join(rows, "\n")))
		}
	}
}

// Below a readable floor the grid is replaced by header/value blocks, not
// squeezed into unreadable slivers.
func TestMarkdownTableStacksWhenTooNarrow(t *testing.T) {
	renderer := markdownRenderer{}
	rows := renderer.markdown(uiBranch, uiPipe, wideTable, 48)
	plain := stripANSI(strings.Join(rows, "\n"))
	if strings.ContainsAny(plain, "╭╮╰╯") {
		t.Fatalf("table was drawn at a width it cannot read:\n%s", plain)
	}
	if !strings.Contains(plain, "Grade coverage: stale — cr/merge-low") {
		t.Fatalf("stacked rows did not name their columns:\n%s", plain)
	}
}

// The two-column case from a narrow window: the value wraps instead of being
// chopped, and a row's continuation lines line up under its first cell.
func TestMarkdownTableWrapsLongValues(t *testing.T) {
	renderer := markdownRenderer{}
	source := "| Item | Value |\n|---|---|\n| Sessions | 6: worker-1, design-author-1, requirements-planner-1 (draining), dispatcher, lead, mayor |"
	rows := renderer.markdown(uiBranch, uiPipe, source, 102)
	if !strings.Contains(tableText(rows), compact("Sessions")) ||
		!strings.Contains(tableText(rows), compact("mayor")) {
		t.Fatalf("wrapped table lost text: %q", stripANSI(strings.Join(rows, "\n")))
	}
	for _, row := range rows {
		if got := sdktui.VisibleWidth(stripANSI(row)); got > 102 {
			t.Fatalf("row is %d cells: %q", got, stripANSI(row))
		}
	}
}
