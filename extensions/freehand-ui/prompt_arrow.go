// The prompt chrome renders "› " at the start of the input prompt line, with
// continuation lines aligned under the text. The editor stays the host's
// editor, so keybindings, autocomplete, history, and mouse cursor placement work.
// While the editor is empty it shows a dim placeholder instead of a blank line.
//
// A custom editor receives no autocomplete provider from the host, so the "@"
// file completion is implemented here: the editor lists matching paths and
// handles up/down/tab/enter while the list is open.
package freehandui

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
	"github.com/Pi-in-Go/PiG/extensions/sdk/tui"
)

const (
	prompt      = "› "
	placeholder = "Ask anything · / commands · @ files"
	maxVisible  = 8
	maxItems    = 50
)

// gutter is the visible width of the prompt, prepended to every editor row.
var gutter = tui.VisibleWidth(prompt)

type completion struct {
	items    []string
	selected int
	at       int
}

type promptArrowEditor struct {
	*sdk.Editor
	theme      sdk.UITheme
	cwd        string
	completion *completion
	text       string
	known      bool
	// submitted is told the prompt when Enter submits it, before the host has
	// run the request. It paints the turn without waiting for the user message.
	submitted func(string)
}

func (e *promptArrowEditor) Render(width int) ([]string, error) {
	innerWidth := max(1, width-gutter)
	lines, err := e.Editor.Render(innerWidth)
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return lines, nil
	}

	borderFill, err := e.Editor.BorderColor(strings.Repeat("─", gutter))
	if err != nil {
		return nil, err
	}
	spaces := strings.Repeat(" ", gutter)

	out := make([]string, 0, len(lines)+maxVisible+1)
	for i, line := range lines {
		// The last line is the editor's bottom border. The completion list sits
		// above it, after the editor's own content.
		if i == len(lines)-1 && e.completion != nil {
			out = append(out, e.completionLines(width)...)
		}

		// The first and last lines are the editor's horizontal borders.
		if i == 0 || i == len(lines)-1 {
			out = append(out, line+borderFill)
			continue
		}

		// The first content line is the prompt line itself; wrapped lines
		// and autocomplete rows align under the text.
		prefix := spaces
		if i == 1 {
			if prefix, err = e.Editor.BorderColor(prompt); err != nil {
				return nil, err
			}
			if e.empty() {
				line = placeholderLine(e.theme, innerWidth)
			}
		}
		out = append(out, prefix+line)
	}
	return out, nil
}

// HandleInput forwards keys to the default editor, except while the file
// completion list is open.
func (e *promptArrowEditor) HandleInput(data string) error {
	if e.completion != nil {
		switch {
		case tui.MatchesKey(data, tui.Key.Up):
			e.completion.selected = (e.completion.selected - 1 + len(e.completion.items)) % len(e.completion.items)
			return nil
		case tui.MatchesKey(data, tui.Key.Down):
			e.completion.selected = (e.completion.selected + 1) % len(e.completion.items)
			return nil
		case tui.MatchesKey(data, tui.Key.Tab), tui.MatchesKey(data, tui.Key.Enter):
			e.applyCompletion()
			return nil
		case tui.MatchesKey(data, tui.Key.Escape):
			e.completion = nil
			return nil
		}
	}
	e.reportSubmit(data)
	if err := e.Editor.HandleInput(data); err != nil {
		return err
	}
	// GetText is a host round trip, and the completion scan is only useful
	// while an "@" token is in the text. A plain printable key cannot start
	// one when the known text has none, so typing costs one round trip less.
	if e.mayNeedCompletion(data) {
		e.refreshCompletion()
	} else if e.text == "" {
		// Render's empty() follows the known text. A skipped key still inserts
		// a rune, and a one-rune insert into empty text is exactly data, so
		// the placeholder must not come back over it.
		e.remember(data)
	}
	return nil
}

// mayNeedCompletion reports whether a key can change or open the "@" token.
// It is conservative: anything that edits more than one character, any
// control key and any text already holding an "@" or an open list refreshes.
func (e *promptArrowEditor) mayNeedCompletion(data string) bool {
	if e.completion != nil || !e.known || strings.Contains(e.text, "@") {
		return true
	}
	runes := []rune(data)
	if len(runes) != 1 {
		return true
	}
	r := runes[0]
	return r == '@' || r < ' ' || r == 0x7f
}

// reportSubmit tells the overlay about a prompt Enter is about to send, so the
// turn is painted without waiting for the host's user message.
func (e *promptArrowEditor) reportSubmit(data string) {
	if e.submitted == nil {
		return
	}
	var text string
	switch {
	case e.isSubmit(data):
		text = e.currentText()
	case !strings.HasPrefix(data, "\x1b") && len(data) > 1 && (data[len(data)-1] == '\r' || data[len(data)-1] == '\n'):
		// A fast reader can hand the prompt and its Enter over as one chunk.
		text = e.currentText() + strings.TrimSuffix(data[:len(data)-1], "\r")
	default:
		return
	}
	text = strings.TrimSpace(text)
	// The host answers a command itself, without a user message to paint its
	// turn, so only a skill activation (which does become a message) is shown.
	if text == "" || (strings.HasPrefix(text, "/") && !strings.HasPrefix(text, "/skill:")) {
		return
	}
	e.submitted(text)
}

// isSubmit reports the key that sends the prompt. Shift+Enter and Ctrl+J open a
// new line instead, and an open completion list consumes Enter before this.
func (e *promptArrowEditor) isSubmit(data string) bool {
	if tui.MatchesKey(data, tui.Key.Shift(tui.Key.Enter)) || tui.MatchesKey(data, tui.Key.Ctrl("j")) {
		return false
	}
	return tui.MatchesKey(data, tui.Key.Enter) || tui.MatchesKey(data, tui.Key.Return)
}

// currentText reads the editor text. A submit is one round trip and needs the
// whole text: the cache only tracks that the editor is empty, so it goes stale
// as soon as more than one plain key arrives.
func (e *promptArrowEditor) currentText() string {
	if e.Editor == nil {
		return e.text
	}
	text, err := e.Editor.GetText()
	if err != nil {
		return e.text
	}
	e.remember(text)
	return text
}

// empty reports the last known text. GetText is a host round trip, so it is
// called only when the text changed, not on every render.
func (e *promptArrowEditor) empty() bool {
	if !e.known {
		if text, err := e.Editor.GetText(); err == nil {
			e.text, e.known = text, true
		}
	}
	return e.text == ""
}

func (e *promptArrowEditor) remember(text string) {
	e.text, e.known = text, true
}

func (e *promptArrowEditor) refreshCompletion() {
	text, err := e.Editor.GetText()
	if err != nil {
		e.completion = nil
		return
	}
	e.remember(text)
	e.completion = findCompletion(text, e.cwd)
}

func (e *promptArrowEditor) SetText(text string) error {
	e.remember(text)
	return e.Editor.SetText(text)
}

func (e *promptArrowEditor) InsertTextAtCursor(text string) error {
	if err := e.Editor.InsertTextAtCursor(text); err != nil {
		return err
	}
	if current, err := e.Editor.GetText(); err == nil {
		e.remember(current)
	}
	return nil
}

func (e *promptArrowEditor) applyCompletion() {
	current := e.completion
	if current == nil || current.at < 0 || current.at >= len(current.items) {
		return
	}
	text, err := e.Editor.GetText()
	if err != nil || current.at >= len(text) {
		e.completion = nil
		return
	}
	item := current.items[current.selected]
	replacement := text[:current.at+1] + item
	if !strings.HasSuffix(item, "/") {
		replacement += " "
	}
	if err := e.Editor.SetText(replacement); err != nil {
		e.completion = nil
		return
	}
	e.refreshCompletion()
}

// findCompletion returns the "@" token at the end of text, if it has one, and
// the paths below the working directory that match it.
func findCompletion(text, cwd string) *completion {
	at := strings.LastIndex(text, "@")
	if at < 0 {
		return nil
	}
	if at > 0 {
		previous := text[at-1]
		if previous != ' ' && previous != '\t' && previous != '\n' && previous != '\r' {
			return nil
		}
	}
	fragment := text[at+1:]
	if strings.ContainsAny(fragment, " \t\r\n") {
		return nil
	}
	items := listPaths(cwd, fragment)
	if len(items) == 0 {
		return nil
	}
	if len(items) > maxItems {
		items = items[:maxItems]
	}
	return &completion{items: items, at: at}
}

func listPaths(cwd, fragment string) []string {
	directory, prefix := "", fragment
	if index := strings.LastIndex(fragment, "/"); index >= 0 {
		directory, prefix = fragment[:index+1], fragment[index+1:]
	}
	entries, err := os.ReadDir(filepath.Join(cwd, filepath.FromSlash(directory)))
	if err != nil {
		return nil
	}
	var directories, files []string
	lowerPrefix := strings.ToLower(prefix)
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(strings.ToLower(name), lowerPrefix) {
			continue
		}
		item := directory + name
		if entry.IsDir() {
			directories = append(directories, item+"/")
		} else {
			files = append(files, item)
		}
	}
	sort.Strings(directories)
	sort.Strings(files)
	return append(directories, files...)
}

// completionLines draws the visible window of the list, then its position.
func (e *promptArrowEditor) completionLines(width int) []string {
	current := e.completion
	if current == nil || len(current.items) == 0 {
		return nil
	}
	start := 0
	if current.selected >= maxVisible {
		start = current.selected - maxVisible + 1
	}
	end := min(len(current.items), start+maxVisible)
	lines := make([]string, 0, end-start+1)
	for i := start; i < end; i++ {
		marker, role := "  ", "dim"
		if i == current.selected {
			marker, role = "→ ", "accent"
		}
		lines = append(lines, tui.TruncateToWidth(e.theme.Fg(role, marker+current.items[i]), width, "", true))
	}
	position := fmt.Sprintf("  (%d/%d)", current.selected+1, len(current.items))
	lines = append(lines, tui.TruncateToWidth(e.theme.Fg("dim", position), width, "", true))
	return lines
}

// placeholderLine draws the first placeholder grapheme under the fake cursor,
// as Pi's Input does, and the rest dim.
func placeholderLine(theme sdk.UITheme, width int) string {
	runes := []rune(placeholder)
	first, rest := string(runes[:1]), string(runes[1:])
	cursor := "\x1b[7m" + theme.Fg("dim", first) + "\x1b[27m"
	return tui.TruncateToWidth(tui.CursorMarker+cursor+theme.Fg("dim", rest), width, "", true)
}

// HandleMouse translates the coordinates the host reports for the shifted
// layout back into the narrower layout Editor.Render used.
func (e *promptArrowEditor) HandleMouse(event sdk.EditorMouseEvent) error {
	event.X = max(0, event.X-gutter)
	event.Width = max(1, event.Width-gutter)
	return e.Editor.HandleMouse(event)
}

// registerPromptArrow gives the host editor the "› " gutter, its placeholder
// and "@" file completion. FreeHand's full-screen thread leaves the editor in
// place, so both faces of the UI share one extension.
func registerPromptArrow(e *sdk.Extension, submitted func(string)) {
	e.OnSessionStart(func(ctx sdk.Context, _ map[string]any) (any, error) {
		if ctx.Mode() != "tui" {
			return nil, nil
		}
		theme := ctx.UITheme()
		cwd := ctx.Cwd()
		if err := ctx.SetEditorComponent(func(base *sdk.Editor) sdk.EditorComponent {
			return &promptArrowEditor{Editor: base, theme: theme, cwd: cwd, submitted: submitted}
		}); err != nil {
			return nil, err
		}
		return nil, nil
	})
}
