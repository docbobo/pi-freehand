package freehandui

import (
	"regexp"
	"strings"
	"sync"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
	sdktui "github.com/Pi-in-Go/PiG/extensions/sdk/tui"
)

// markdownRenderer draws the Markdown subset FreeHand's terminal thread uses.
// It owns the prose grammar and none of the overlay: a theme in, rows out.
// uiState reaches it through md(), so a theme change needs no cache to clear.
type markdownRenderer struct {
	theme sdk.UITheme
}

// mark paints a structural glyph: the thread recedes into the theme's border
// tone, while the prompt arrow keeps the accent. Trailing spaces stay
// unpainted so the frame is free of useless escapes.
func (m markdownRenderer) mark(glyph string) string {
	trimmed := strings.TrimRight(glyph, " ")
	if strings.TrimSpace(trimmed) == "" {
		return glyph
	}
	role := "borderMuted"
	if glyph == uiUserMark {
		role = "accent"
	}
	return m.theme.Fg(role, trimmed) + glyph[len(trimmed):]
}

func truncateLine(line string, width int) string {
	if width <= 0 {
		return ""
	}
	return sdktui.TruncateToWidth(line, width, "", false)
}

func (m markdownRenderer) markdown(first, rest, text string, width int) []string {
	return m.markdownBlock(first, rest, text, width, nil)
}

// cleanText removes terminal control sequences from model or command text, as
// FreeHand's clean() does: written raw they act on the terminal (clear it, move
// the cursor, set the clipboard) instead of being read. Newlines and tabs stay.
var ansiControl = regexp.MustCompile("\x1b\\[[0-9;?<>=]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b[()][A-Z0-9]|[\x00-\x08\x0b-\x1f\x7f]")

func cleanText(text string) string {
	return ansiControl.ReplaceAllString(text, "")
}

// wrap lays out one logical block under a first-line mark and a continuation
// mark, wrapping at width while accounting for the marks.
func (m markdownRenderer) wrap(first, rest, text string, width int, dim bool) []string {
	if dim {
		text = m.theme.Fg("dim", text)
	}
	return m.wrapStyled(first, rest, text, width)
}

// wrapStyled is wrap for text that already carries ANSI styles. The existing
// wrapper counts cells and never cuts an escape sequence.
func (m markdownRenderer) wrapStyled(first, rest, text string, width int) []string {
	firstW := sdktui.VisibleWidth(first)
	restW := sdktui.VisibleWidth(rest)
	avail := max(10, width-max(firstW, restW))
	raw := strings.Split(strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
	out := make([]string, 0, len(raw))
	for i, line := range raw {
		mark := rest
		if i == 0 {
			mark = first
		}
		if strings.TrimSpace(stripANSI(line)) == "" {
			out = append(out, m.mark(mark))
			continue
		}
		segments := sdktui.WrapTextWithAnsi(line, avail)
		if len(segments) == 0 {
			segments = []string{""}
		}
		for j, segment := range segments {
			prefix := rest
			if i == 0 && j == 0 {
				prefix = first
			}
			out = append(out, m.mark(prefix)+segment)
		}
	}
	if len(out) == 0 {
		out = append(out, m.mark(rest))
	}
	return out
}

func stripANSI(text string) string {
	return ansiControl.ReplaceAllString(text, "")
}

// fenceAt reads a fenced-code delimiter: three or more backticks or tildes,
// with the info string's first word as the language.
func fenceAt(line string) (marker, lang string, ok bool) {
	trimmed := strings.TrimLeft(line, " \t")
	if len(trimmed) < 3 || (trimmed[0] != '`' && trimmed[0] != '~') {
		return "", "", false
	}
	ch := trimmed[0]
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return "", "", false
	}
	if fields := strings.Fields(strings.TrimSpace(trimmed[n:])); len(fields) > 0 {
		lang = fields[0]
	}
	return trimmed[:n], lang, true
}

// codeCache keeps highlighted blocks across renders; the transcript is
// rebuilt on every activity tick, and a host highlight round trip per block
// per tick would be wasteful. The host loads a language's grammar in the
// background, so a block first seen before its language is ready comes back
// in the plain code color: keep retrying those on a timer until it does. A
// theme change clears everything.
var codeCache = struct {
	sync.Mutex
	lines  map[string][]string
	misses map[string]int
	wake   func()
	waking bool
}{lines: map[string][]string{}, misses: map[string]int{}}

// highlightCode asks the host for highlight.js lines in the active theme.
// A language the host is still loading comes back in the mdCodeBlock color;
// retry it after a pause until the grammar is there, or five times for one it
// truly does not know (five seconds).
func highlightCode(code, lang string, theme sdk.UITheme) []string {
	key := lang + "\x00" + code
	codeCache.Lock()
	if lines, ok := codeCache.lines[key]; ok {
		codeCache.Unlock()
		return lines
	}
	misses := codeCache.misses[key]
	codeCache.Unlock()

	lines := sdk.HighlightCode(code, lang)
	plain := lang != "" && isPlainCode(lines, code, theme)
	codeCache.Lock()
	if !plain || misses+1 >= 10 {
		if len(codeCache.lines) >= 256 {
			codeCache.lines = map[string][]string{}
		}
		codeCache.lines[key] = lines
		delete(codeCache.misses, key)
	} else {
		codeCache.misses[key] = misses + 1
		scheduleHighlightWakeLocked()
	}
	codeCache.Unlock()
	return lines
}

// isPlainCode reports whether the host returned the fallback: every line in
// the mdCodeBlock color, before the language's grammar loaded.
func isPlainCode(lines []string, code string, theme sdk.UITheme) bool {
	plain := strings.Split(code, "\n")
	if len(lines) != len(plain) {
		return false
	}
	for i := range lines {
		if lines[i] != theme.Fg("mdCodeBlock", plain[i]) {
			return false
		}
	}
	return true
}

// setHighlightWake points retries at the overlay's redraw; startUI installs it.
func setHighlightWake(wake func()) {
	codeCache.Lock()
	codeCache.wake = wake
	codeCache.Unlock()
}

// scheduleHighlightWakeLocked redraws once after the language-load pause, so
// the next render can try the grammar again. One wake covers every block.
func scheduleHighlightWakeLocked() {
	if codeCache.waking || codeCache.wake == nil {
		return
	}
	codeCache.waking = true
	time.AfterFunc(uiHighlightRetry, func() {
		codeCache.Lock()
		codeCache.waking = false
		wake := codeCache.wake
		codeCache.Unlock()
		if wake != nil {
			wake()
		}
	})
}

func clearHighlightCache() {
	codeCache.Lock()
	codeCache.lines = map[string][]string{}
	codeCache.misses = map[string]int{}
	codeCache.Unlock()
}

// markdownBlock renders the Markdown subset FreeHand's terminal thread uses:
// headings without their #s, fenced code, lists, quotes and rules. Inline
// bold, italic, code, strikethrough and links are styled, and all text is
// cleaned before it is written. prose, when set, draws the plain text of a
// paragraph, list item or quote: a shaded user message passes Bold so its band
// keeps its weight, and the model's reply passes nil.
func (m markdownRenderer) markdownBlock(first, rest, text string, width int, prose func(string) string) []string {
	text = cleanText(text)
	if prose == nil {
		prose = func(styled string) string { return styled }
	}
	raw := strings.Split(strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
	out := make([]string, 0, len(raw))
	started := false
	// emit draws one row under its line's nesting indent. hang is where wrapped
	// text continues: past a list marker, or nowhere. The indent travels in the
	// marks, so a wrapped row keeps the nested column.
	emit := func(line, body string, hang int) {
		pad := nestIndent(line, width)
		head := rest
		if !started {
			head = first
			started = true
		}
		out = append(out, m.wrapStyled(head+pad, rest+pad+strings.Repeat(" ", hang), body, width)...)
	}
	for i := 0; i < len(raw); i++ {
		line := raw[i]
		trimmed := strings.TrimSpace(line)
		if marker, lang, ok := fenceAt(line); ok {
			start := i + 1
			i = start
			for ; i < len(raw); i++ {
				if strings.HasPrefix(strings.TrimSpace(raw[i]), marker) {
					break
				}
			}
			// As Pi draws them: the fences in mdCodeBlockBorder, with the
			// language on the opener, and the highlighted lines indented by
			// the code-block indent (two spaces by default).
			emit(line, m.theme.Fg("mdCodeBlockBorder", "```"+lang), 0)
			code := strings.Join(raw[start:i], "\n")
			for _, highlighted := range highlightCode(code, lang, m.theme) {
				emit(line, "  "+highlighted, 0)
			}
			emit(line, m.theme.Fg("mdCodeBlockBorder", "```"), 0)
			// Pi leaves a blank row after a code block unless the next
			// token is already spacing.
			if i+1 < len(raw) && strings.TrimSpace(raw[i+1]) != "" {
				out = append(out, m.mark(rest))
			}
			continue
		}
		if i+1 < len(raw) && isTableRow(line) && isTableSeparator(raw[i+1]) {
			header := splitTableRow(line)
			aligns := tableAlignments(raw[i+1])
			rows := [][]string{}
			i += 2
			for ; i < len(raw) && isTableRow(raw[i]); i++ {
				rows = append(rows, splitTableRow(raw[i]))
			}
			i--
			pad := nestIndent(line, width)
			mark := rest
			if !started {
				mark = first
				started = true
			}
			table := m.markdownTable(mark+pad, rest+pad, header, aligns, rows, width)
			if len(table) == 0 {
				// Too narrow for a readable grid: lay the rows out as wrapped
				// header/value blocks rather than dropping what the cells say.
				out = append(out, m.stackedTable(mark+pad, rest+pad, header, rows, width)...)
			} else {
				out = append(out, table...)
			}
			continue
		}
		body := line
		hang := 0
		switch {
		case trimmed == "":
			if started {
				out = append(out, m.mark(rest))
			}
			continue
		case headingLevel(trimmed) > 0:
			level := headingLevel(trimmed)
			body = strings.TrimSpace(trimmed[level:])
			body = m.inline(body)
			body = m.theme.Fg("mdHeading", body)
			// As PiG draws them: an H1 is underlined and bold, every deeper
			// heading only bold, all of it in the mdHeading colour.
			if level == 1 {
				body = m.theme.Underline(m.theme.Bold(body))
			} else {
				body = m.theme.Bold(body)
			}
		case isRule(trimmed):
			body = m.theme.Fg("mdHr", "---")
		case isBullet(trimmed):
			hang = len("- ")
			body = m.theme.Fg("mdListBullet", "- ") + prose(m.inline(trimmed[2:]))
		case isNumbered(trimmed):
			n, item := splitNumbered(trimmed)
			hang = len(n) + len(". ")
			body = m.theme.Fg("mdListBullet", n+". ") + prose(m.inline(item))
		case strings.HasPrefix(trimmed, ">"):
			quote := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			body = m.theme.Fg("mdQuoteBorder", "│ ") + m.theme.Fg("mdQuote", prose(m.inline(quote)))
		default:
			body = prose(m.inline(line))
		}
		emit(line, body, hang)
	}
	if len(out) == 0 {
		out = append(out, m.mark(rest))
	}
	return out
}

// isTableRow reports whether line can be a Markdown table row: it has the
// outer or inner pipe separators a row needs. A lone pipe in prose is not a
// table; markdownTable is only entered when the next line is a separator row.
func isTableRow(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || !strings.Contains(trimmed, "|") {
		return false
	}
	return len(splitTableRow(trimmed)) > 1
}

// isTableSeparator reports whether line is the |---|:---:|---:| row under a
// Markdown table header.
func isTableSeparator(line string) bool {
	cells := splitTableRow(line)
	if len(cells) == 0 {
		return false
	}
	for _, cell := range cells {
		cell = strings.TrimSpace(cell)
		cell = strings.TrimPrefix(cell, ":")
		cell = strings.TrimSuffix(cell, ":")
		if cell == "" {
			return false
		}
		for _, r := range cell {
			if r != '-' && r != '=' {
				return false
			}
		}
	}
	return true
}

// splitTableRow splits a pipe row into trimmed cells. A backslash escapes a
// literal pipe inside a cell.
func splitTableRow(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	var cells []string
	var cell strings.Builder
	for i := 0; i < len(line); i++ {
		if line[i] == '\\' && i+1 < len(line) && line[i+1] == '|' {
			cell.WriteByte('|')
			i++
			continue
		}
		if line[i] == '|' {
			cells = append(cells, strings.TrimSpace(cell.String()))
			cell.Reset()
			continue
		}
		cell.WriteByte(line[i])
	}
	return append(cells, strings.TrimSpace(cell.String()))
}

// tableAlignments reads the column alignment from the separator row: :---:
// centered, ---: right, anything else left.
func tableAlignments(line string) []int {
	cells := splitTableRow(line)
	aligns := make([]int, len(cells))
	for i, cell := range cells {
		cell = strings.TrimSpace(cell)
		left := strings.HasPrefix(cell, ":")
		right := strings.HasSuffix(cell, ":")
		switch {
		case left && right:
			aligns[i] = 0
		case right:
			aligns[i] = 1
		default:
			aligns[i] = -1
		}
	}
	return aligns
}

// markdownTable draws a pipe table with FreeHand's thread marks. Columns are
// sized to their widest cell, then the widest columns shrink until the table
// fits the available width. Cells wrap onto further rows rather than lose
// text; a table that would give a column less than minTableColumn returns nil,
// and the caller stacks its rows instead.
func (m markdownRenderer) markdownTable(first, rest string, header []string, aligns []int, rows [][]string, width int) []string {
	cols := len(header)
	for _, row := range rows {
		if len(row) > cols {
			cols = len(row)
		}
	}
	if cols < 2 {
		return nil
	}
	width -= max(sdktui.VisibleWidth(first), sdktui.VisibleWidth(rest))
	overhead := 3*cols + 1
	avail := width - overhead
	if avail < cols {
		return nil
	}

	render := func(cells []string) []string {
		out := make([]string, cols)
		for i := 0; i < cols; i++ {
			if i < len(cells) {
				out[i] = m.inline(cells[i])
			}
		}
		return out
	}
	headerCells := render(header)
	bodyCells := make([][]string, len(rows))
	for i, row := range rows {
		bodyCells[i] = render(row)
	}

	widths := make([]int, cols)
	for i, cell := range headerCells {
		widths[i] = sdktui.VisibleWidth(cell)
	}
	for _, row := range bodyCells {
		for i, cell := range row {
			if w := sdktui.VisibleWidth(cell); w > widths[i] {
				widths[i] = w
			}
		}
	}
	desired := append([]int(nil), widths...)
	total := 0
	for _, w := range widths {
		total += w
	}
	for total > avail {
		widest := 0
		for i := 1; i < cols; i++ {
			if widths[i] > widths[widest] {
				widest = i
			}
		}
		if widths[widest] <= 1 {
			break
		}
		widths[widest]--
		total--
	}
	for i := range widths {
		if widths[i] < 1 {
			widths[i] = 1
		}
		if widths[i] < desired[i] && widths[i] < minTableColumn {
			return nil
		}
	}

	// pad lays one wrapped segment in its column. Wrapping keeps each segment
	// within its column, so the truncation is a last-resort guard only.
	pad := func(text string, width, align int) string {
		gap := width - sdktui.VisibleWidth(text)
		if gap < 0 {
			text = truncateLine(text, width)
			gap = 0
		}
		switch align {
		case 0:
			left := gap / 2
			return strings.Repeat(" ", left) + text + strings.Repeat(" ", gap-left)
		case 1:
			return strings.Repeat(" ", gap) + text
		default:
			return text + strings.Repeat(" ", gap)
		}
	}
	alignAt := func(i int) int {
		if i < len(aligns) {
			return aligns[i]
		}
		return -1
	}
	border := func(text string) string { return m.theme.Fg("mdCodeBlockBorder", text) }
	line := func(cells []string, style func(string) string) string {
		var b strings.Builder
		b.WriteString(border("│ "))
		for i := 0; i < cols; i++ {
			text := ""
			if i < len(cells) {
				text = cells[i]
			}
			b.WriteString(style(pad(text, widths[i], alignAt(i))))
			if i == cols-1 {
				b.WriteString(border(" │"))
			} else {
				b.WriteString(border(" │ "))
			}
		}
		return b.String()
	}
	edge := func(left, middle, right string) string {
		var b strings.Builder
		b.WriteString(border(left))
		for i, w := range widths {
			if i > 0 {
				b.WriteString(border(middle))
			}
			b.WriteString(border(strings.Repeat("─", w+2)))
		}
		b.WriteString(border(right))
		return b.String()
	}

	// draw lays one logical row over as many physical rows as its tallest
	// wrapped cell needs.
	draw := func(cells []string, style func(string) string) []string {
		wrapped := make([][]string, cols)
		height := 1
		for i := 0; i < cols; i++ {
			if i < len(cells) && cells[i] != "" {
				wrapped[i] = sdktui.WrapTextWithAnsi(cells[i], widths[i])
			}
			height = max(height, len(wrapped[i]))
		}
		out := make([]string, 0, height)
		for k := 0; k < height; k++ {
			row := make([]string, cols)
			for i := range row {
				if k < len(wrapped[i]) {
					row[i] = wrapped[i][k]
				}
			}
			out = append(out, m.mark(rest)+line(row, style))
		}
		return out
	}

	headerStyle := func(text string) string { return m.theme.Fg("mdHeading", text) }
	bodyStyle := func(text string) string { return text }
	out := []string{
		m.mark(first) + edge("╭", "┬", "╮"),
	}
	out = append(out, draw(headerCells, headerStyle)...)
	out = append(out, m.mark(rest)+edge("├", "┼", "┤"))
	for _, row := range bodyCells {
		out = append(out, draw(row, bodyStyle)...)
	}
	out = append(out, m.mark(rest)+edge("╰", "┴", "╯"))
	return out
}

// stackedTable draws a table too narrow to read as a grid: one
// "Header: value" line per column, each wrapped at width. Rows are separated
// by a blank line. Every character a cell holds is kept.
func (m markdownRenderer) stackedTable(first, rest string, header []string, rows [][]string, width int) []string {
	out := make([]string, 0, len(rows)*(len(header)+1))
	started := false
	emit := func(text string) {
		head := rest
		if !started {
			head = first
			started = true
		}
		out = append(out, m.wrapStyled(head, rest, text, width)...)
	}
	if len(rows) == 0 {
		for _, cell := range header {
			if styled := m.inline(cell); strings.TrimSpace(stripANSI(styled)) != "" {
				emit(styled)
			}
		}
	}
	for r, row := range rows {
		if r > 0 {
			out = append(out, m.mark(rest))
		}
		for i, cell := range row {
			styled := m.inline(cell)
			if strings.TrimSpace(stripANSI(styled)) == "" {
				continue
			}
			if i < len(header) && strings.TrimSpace(header[i]) != "" {
				emit(m.inline(header[i]) + ": " + styled)
			} else {
				emit(styled)
			}
		}
	}
	if len(out) == 0 {
		out = append(out, m.mark(rest))
	}
	return out
}

// minTableColumn is the narrowest a column may be squeezed before a table is
// stacked instead. Wrapping keeps every character, but below this the grid
// reads as vertical slivers.
const minTableColumn = 8

// headingLevel is the ATX heading level of a trimmed line, 0 when it is not a
// heading. The hashes must be followed by a space or the end of the line, as
// CommonMark and PiG's markdown require: a line that opens with a reference
// like "#381's first merge attempt" is prose, not a heading, and must not be
// restyled and stripped of its hash.
func headingLevel(line string) int {
	n := 0
	for n < len(line) && line[n] == '#' {
		n++
	}
	if n == 0 || n > 6 {
		return 0
	}
	if n < len(line) && line[n] != ' ' && line[n] != '\t' {
		return 0
	}
	return n
}

// The nesting a list can show: two leading columns of the source are one
// level, drawn as four columns as PiG's list rendering sets them out, and the
// indent stops before it would leave too little room for the text.
const (
	uiNestColumns = 4
	uiNestLevels  = 4
	uiNestFloor   = 16
)

// nestIndent is the drawn indent for a line: empty unless the source indents it,
// because a nested item must stay readable in a narrow thread.
func nestIndent(line string, width int) string {
	level := min(leadingColumns(line)/2, uiNestLevels)
	room := (width - sdktui.VisibleWidth(uiPipe) - uiNestFloor) / uiNestColumns
	if level > room {
		level = max(0, room)
	}
	return strings.Repeat(" ", level*uiNestColumns)
}

// leadingColumns counts the spaces and tabs a line starts with, a tab counting
// as one nesting column.
func leadingColumns(line string) int {
	cols := 0
	for _, r := range line {
		switch r {
		case ' ':
			cols++
		case '\t':
			cols += uiNestColumns
		default:
			return cols
		}
	}
	return cols
}

func isRule(line string) bool {
	if len(line) < 3 {
		return false
	}
	ch := line[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	for i := 0; i < len(line); i++ {
		if line[i] != ch {
			return false
		}
	}
	return true
}

func isBullet(line string) bool {
	return len(line) >= 2 && (line[0] == '-' || line[0] == '*' || line[0] == '+') && line[1] == ' '
}

func isNumbered(line string) bool {
	if line == "" || line[0] < '0' || line[0] > '9' {
		return false
	}
	i := 0
	for i < len(line) && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	return i+1 < len(line) && (line[i] == '.' || line[i] == ')') && line[i+1] == ' '
}

func splitNumbered(line string) (string, string) {
	i := 0
	for i < len(line) && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	return line[:i], strings.TrimSpace(line[i+1:])
}

// inline styles the Markdown a paragraph can carry: **bold**, *italic*,
// `code`, ~~strike~~ and [text](url). A terminal that advertises hyperlinks
// gets the label as an OSC 8 link; otherwise the address follows it in
// parentheses, as PiG draws a link without hyperlink support.
func (m markdownRenderer) inline(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if text[i] == '\\' && i+1 < len(text) {
			b.WriteByte(text[i+1])
			i += 2
			continue
		}
		if strings.HasPrefix(text[i:], "**") {
			if end := strings.Index(text[i+2:], "**"); end >= 0 {
				b.WriteString(m.theme.Bold(m.inline(text[i+2 : i+2+end])))
				i += 2 + end + 2
				continue
			}
		}
		if strings.HasPrefix(text[i:], "~~") {
			if end := strings.Index(text[i+2:], "~~"); end >= 0 {
				b.WriteString(m.theme.Strikethrough(m.inline(text[i+2 : i+2+end])))
				i += 2 + end + 2
				continue
			}
		}
		if text[i] == '`' {
			if end := strings.IndexByte(text[i+1:], '`'); end >= 0 {
				b.WriteString(m.theme.Fg("mdCode", text[i+1:i+1+end]))
				i += 1 + end + 1
				continue
			}
		}
		if (text[i] == '*' || text[i] == '_') && (i == 0 || !isWordByte(text[i-1])) {
			marker := text[i]
			if end := strings.IndexByte(text[i+1:], marker); end > 0 {
				b.WriteString(m.theme.Italic(m.inline(text[i+1 : i+1+end])))
				i += 1 + end + 1
				continue
			}
		}
		if text[i] == '[' {
			if close := strings.IndexByte(text[i:], ']'); close >= 0 {
				rest := text[i+close:]
				if strings.HasPrefix(rest, "](") {
					if end := strings.IndexByte(rest, ')'); end >= 0 {
						label, url := text[i+1:i+close], rest[2:end]
						link := m.theme.Underline(m.theme.Fg("mdLink", m.inline(label)))
						if sdktui.GetCapabilities().Hyperlinks {
							b.WriteString(sdktui.Hyperlink(link, url))
						} else {
							b.WriteString(link)
							if !sameLinkText(label, url) {
								b.WriteString(" (")
								b.WriteString(m.theme.Fg("mdLinkUrl", url))
								b.WriteString(")")
							}
						}
						i += close + end + 1
						continue
					}
				}
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// sameLinkText reports whether the label already is the address, as in an
// autolink, so the fallback does not print the URL twice. PiG ignores a
// mailto: prefix for the same comparison.
func sameLinkText(label, url string) bool {
	return label == url || label == strings.TrimPrefix(url, "mailto:")
}

func isWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}
