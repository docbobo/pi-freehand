package freehandui

import (
	"encoding/json"
	wire "example.com/freehand-transcript"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
	sdktui "github.com/Pi-in-Go/PiG/extensions/sdk/tui"
)

// thread is the conversation as the overlay draws it: turns of prompts and
// replies, the streamed message, the command runs, and the detail mode that
// folds their output. The overlay owns the host: mount, geometry, scrolling,
// the prompt input and the frame cache. Rendering methods are called on a
// snapshot (see snapshot), so they take no lock; mutation methods lock.
type thread struct {
	mu sync.Mutex

	theme sdk.UITheme
	cwd   string // the session directory; a command's cwd is shown relative to it

	turns     []uiTurn
	tools     map[string]commandRun
	streaming *uiMessage

	running    bool
	runStart   time.Time
	phase      string // thinking, writing or tool, as FreeHand's activity line names it
	activeTool string
	pending    time.Duration
	lastStream time.Time

	detail       uiDetail // ctrl+o: the folded run, its commands, or their output
	hideThinking bool     // PiG hideThinkingBlock: Ctrl+T toggles it

	// The rows transcriptLines drew, recorded on the snapshot so the overlay
	// can map a click or a jump back to the turn that put the row there.
	userRows     []int
	summarySpans []lineSpan
}

// lineSpan is a half-open range of transcript rows.
type lineSpan struct{ start, end int }

// snapshot copies the thread for one frame. Rendering reads the copy, so a
// long redraw never holds the lock the event handlers use.
func (u *thread) snapshot() *thread {
	u.mu.Lock()
	defer u.mu.Unlock()
	c := &thread{
		theme:        u.theme,
		cwd:          u.cwd,
		turns:        make([]uiTurn, len(u.turns)),
		tools:        make(map[string]commandRun, len(u.tools)),
		running:      u.running,
		runStart:     u.runStart,
		phase:        u.phase,
		activeTool:   u.activeTool,
		pending:      u.pending,
		lastStream:   u.lastStream,
		detail:       u.detail,
		hideThinking: u.hideThinking,
	}
	for id, st := range u.tools {
		c.tools[id] = st
	}
	for i, t := range u.turns {
		c.turns[i] = t
		c.turns[i].Messages = make([]uiMessage, len(t.Messages))
		for j, m := range t.Messages {
			c.turns[i].Messages[j] = m
			c.turns[i].Messages[j].Blocks = append([]uiBlock(nil), m.Blocks...)
		}
	}
	if u.streaming != nil {
		m := *u.streaming
		m.Blocks = append([]uiBlock(nil), u.streaming.Blocks...)
		c.streaming = &m
	}
	return c
}

func (u *thread) setTheme(theme sdk.UITheme) {
	u.mu.Lock()
	u.theme = theme
	u.mu.Unlock()
}

func (u *thread) setCwd(cwd string) {
	u.mu.Lock()
	u.cwd = cwd
	u.mu.Unlock()
}

// setHideThinking stores PiG's hideThinkingBlock choice and reports whether it
// changed.
func (u *thread) setHideThinking(hide bool) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	changed := u.hideThinking != hide
	u.hideThinking = hide
	return changed
}

func (u *thread) toggleHideThinking() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.hideThinking = !u.hideThinking
	return u.hideThinking
}

// startRun opens a request's activity: the line starts breathing at once.
func (u *thread) startRun() {
	u.mu.Lock()
	if !u.running {
		u.runStart = time.Now()
	}
	u.running = true
	u.phase = "thinking"
	u.activeTool = ""
	u.pending = 0
	u.mu.Unlock()
}

func (u *thread) endRun(took time.Duration) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.running = false
	u.phase = ""
	u.activeTool = ""
	// A provisional prompt is a submit whose run has not started yet; the host
	// reports its user message when it does. Its turn is not this run's.
	if t := u.currentTurn(); t != nil && !t.Provisional && (t.HasUser || len(t.Messages) > 0) {
		if took <= 0 {
			took = time.Since(u.runStart)
		}
		t.Done, t.Took = true, took
	}
	u.pending = 0
}

func (u *thread) runningNow() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.running
}

// commandRunning reports whether a command row is still going. Its clock
// advances by the second even when the command writes nothing, so the busy
// ticker has to refresh the transcript for it.
func (u *thread) commandRunning() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, st := range u.tools {
		if !st.Done && isCommandTool(st.Name) {
			return true
		}
	}
	return false
}

func (u *thread) setMeter(seconds time.Duration) {
	u.mu.Lock()
	u.pending = seconds
	u.mu.Unlock()
}

// cycleDetail walks the detail modes and reports the flash text plus whether
// the thread is folded, so the overlay can return to the live tail.
func (u *thread) cycleDetail(back bool) (string, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if back {
		u.detail = u.detail.prev()
	} else {
		u.detail = u.detail.next()
	}
	return u.detailFlash(), u.detail == detailFolded
}

// md is the thread renderer for the current theme. The renderer has no state
// beyond the theme, so a theme change is visible to the next render without a
// cache to clear.
func (u *thread) md() markdownRenderer {
	return markdownRenderer{theme: u.theme}
}

func (u *thread) currentTurn() *uiTurn {
	if len(u.turns) == 0 {
		u.turns = append(u.turns, uiTurn{})
	}
	return &u.turns[len(u.turns)-1]
}

func (u *thread) addUser(text string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.addUserLocked(text)
}

func (u *thread) addUserLocked(text string) {
	text = skillPrompt(wire.VisibleUserText(text))
	if strings.TrimSpace(text) == "" {
		return
	}
	t := u.currentTurn()
	// A prompt painted on submit holds the turn until the host reports the
	// message it actually sent: take the real text, expanded @file content and
	// all, instead of adding a second turn.
	if t.Provisional && t.HasUser && !t.Done && len(t.Messages) == 0 {
		t.Prompt, t.Provisional = text, false
		u.pending = 0
		return
	}
	if t.HasUser && !t.Done && len(t.Messages) == 0 && t.Prompt == text {
		return
	}
	if t.HasUser || len(t.Messages) > 0 || t.Note != "" {
		if !t.Done {
			t.Done = true
			if t.Took == 0 && u.pending > 0 {
				t.Took = u.pending
			}
		}
		u.turns = append(u.turns, uiTurn{})
		t = &u.turns[len(u.turns)-1]
	}
	t.Prompt, t.HasUser = text, true
	u.pending = 0
}

// submittedPrompt paints the prompt as soon as the editor submits it. The
// host reports the user message itself only after before_agent_start has run —
// model setup, extension hooks and context capture — which can take seconds on
// a slow provider. The turn is provisional until that message arrives and
// replaces its text, so an expanded prompt still shows what was sent.
func (u *thread) submittedPrompt(text string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	text = strings.TrimSpace(skillPrompt(wire.VisibleUserText(text)))
	if text == "" {
		return
	}
	t := u.currentTurn()
	if t.Provisional && t.HasUser && !t.Done && len(t.Messages) == 0 {
		t.Prompt, u.pending = text, 0
		return
	}
	if t.HasUser || len(t.Messages) > 0 || t.Note != "" {
		if !t.Done {
			t.Done = true
			if t.Took == 0 && u.pending > 0 {
				t.Took = u.pending
			}
		}
		u.turns = append(u.turns, uiTurn{})
		t = &u.turns[len(u.turns)-1]
	}
	t.Prompt, t.HasUser, t.Provisional = text, true, true
	u.pending = 0
}

// addNote appends a harness note after the current turn. It comes from the
// transcript loader, so it is display state, not model input.
func (u *thread) addNote(text string) {
	u.mu.Lock()
	u.addNoteLocked(text)
	u.mu.Unlock()
}

func (u *thread) addNoteLocked(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	t := u.currentTurn()
	if !t.HasUser && len(t.Messages) == 0 && t.Note == "" {
		t.Note = text
		return
	}
	u.turns = append(u.turns, uiTurn{Note: text})
}

func (u *thread) addMessage(m uiMessage) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.addMessageLocked(m)
}

func (u *thread) addMessageLocked(m uiMessage) {
	if m.Role == "user" {
		u.addUserLocked(messageText(m))
		return
	}
	if m.Role == "custom" {
		return
	}
	if m.Role == "toolResult" {
		if id := m.ToolCall; id != "" {
			st := u.tools[id]
			st.Done = true
			st.Error = st.Error || m.Failed
			st.Result = messageText(m)
			// A codemode script reports its own failure in its first line; PiG
			// may still hand the result back as a success.
			if st.Name == "codemode" && scriptFailed(st.Result) {
				st.Error = true
			}
			u.tools[id] = st
		}
		u.currentTurn().Messages = append(u.currentTurn().Messages, m)
		return
	}
	if m.Role != "assistant" {
		return
	}
	if len(m.Blocks) == 0 {
		return
	}
	for _, b := range m.Blocks {
		if b.Kind != "toolCall" || b.ID == "" {
			continue
		}
		st := u.tools[b.ID]
		if st.Name == "" {
			st.Name = b.Name
		}
		if st.Command == "" {
			if b.Name == "bash" {
				st.Command = stringValue(b.Args["command"])
			} else if b.Name == "codemode" {
				st.Command = stringValue(b.Args["code"])
			}
		}
		if dir := stringValue(b.Args["cwd"]); dir != "" {
			st.Cwd = dir
		}
		if timeout, ok := numberValue(b.Args["timeout_s"]); ok && timeout > 0 {
			st.Timeout, st.HasTimeout = timeout, true
		}
		st.Started = time.Now()
		u.tools[b.ID] = st
	}
	u.currentTurn().Messages = append(u.currentTurn().Messages, m)
}

func (u *thread) streamStart(m uiMessage) {
	if m.Role != "assistant" {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	copy := m
	u.streaming = &copy
	u.phase = "thinking"
}

// streamUpdate records one partial message and reports whether the frame
// should be rebuilt. A provider can send many deltas a second; rendering every
// one would keep the overlay worker busy and let PiG's 64-message queue fill.
// The final message end always renders, so the last token is never lost.
func (u *thread) streamUpdate(m uiMessage) bool {
	if m.Role != "assistant" {
		return false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	copy := m
	u.streaming = &copy
	for _, b := range m.Blocks {
		if b.Kind == "text" && strings.TrimSpace(b.Text) != "" {
			u.phase = "writing"
		}
	}
	if u.phase == "" {
		u.phase = "thinking"
	}
	if time.Since(u.lastStream) < uiStreamRender {
		return false
	}
	u.lastStream = time.Now()
	return true
}

func (u *thread) streamEnd(m uiMessage) {
	u.mu.Lock()
	u.streaming = nil
	u.addMessageLocked(m)
	u.mu.Unlock()
}

func (u *thread) toolStart(id, name, command, cwd string, timeout float64, hasTimeout bool) {
	if id == "" {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	st := u.tools[id]
	st.Name, st.Started = name, time.Now()
	st.Done, st.Error, st.Partial = false, false, ""
	st.Command = command
	st.Cwd = cwd
	if hasTimeout {
		st.Timeout, st.HasTimeout = timeout, true
	}
	u.tools[id] = st
	u.activeTool = id
	u.phase = "tool"
}

// toolUpdate keeps the tail a running tool streamed. The final result replaces
// it, so an update that arrives after the call ended is ignored.
func (u *thread) toolUpdate(id, output string) {
	if id == "" || output == "" {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	st, ok := u.tools[id]
	if !ok || st.Done {
		return
	}
	st.Partial = output
	u.tools[id] = st
}

func (u *thread) toolEnd(id string, isError bool, duration time.Duration, output string) {
	if id == "" {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	st := u.tools[id]
	st.Done, st.Error, st.Duration = true, isError, duration
	st.Partial = ""
	if output != "" {
		st.Result = output
	}
	u.tools[id] = st
	if u.activeTool == id {
		u.activeTool = ""
	}
	u.phase = "thinking"
}

func (u *thread) loadTranscript(path string) {
	body, err := osReadFile(path)
	if err != nil {
		return
	}
	u.replaceFromLines(strings.Split(strings.TrimSpace(string(body)), "\n"))
}

func (u *thread) replaceFromLines(lines []string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.turns, u.tools, u.streaming = nil, map[string]commandRun{}, nil
	var pending time.Duration
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry map[string]any
		if _, err := wire.Decode(line); err != nil {
			u.addNoteLocked("a transcript line could not be read: " + err.Error())
			continue
		}
		if jsonUnmarshal(line, &entry) != nil {
			continue
		}
		role := stringValue(entry["role"])
		switch role {
		case "user":
			u.addUserLocked(rawMessageText(entry["content"]))
		case "assistant", "toolResult":
			m := uiMessageFromMap(entry)
			u.addMessageLocked(m)
		case "custom":
			switch stringValue(entry["customType"]) {
			case meterType:
				if seconds, ok := meterSeconds(stringValue(entry["content"])); ok {
					pending += seconds
				}
			case noteType:
				// Transcript-edit notes are replayed from the file. Historical
				// ones carry counts from older builds ("0 -> N lines") and
				// would repeat a misleading edit on every restart; the live
				// note for this session is added when the file is adopted.
				if !strings.HasPrefix(stringValue(entry["content"]), "[harness] loaded your edited transcript") {
					u.addNoteLocked(stringValue(entry["content"]))
				}
			}
		}
	}
	if t := u.currentTurn(); t != nil && (t.HasUser || len(t.Messages) > 0) {
		if pending > 0 {
			t.Done, t.Took = true, pending
		}
	}
	u.pending = 0
}

// detailFlash names the mode the thread is in and how to leave it: ctrl+o
// advances, shift+ctrl+o goes back.
func (u *thread) detailFlash() string {
	switch u.detail {
	case detailFirst:
		return "Showing the first line of each command · ctrl+o for every command · shift+ctrl+o back"
	case detailCommands:
		return "Showing every command · ctrl+o for its output · shift+ctrl+o back"
	case detailOutput:
		return "Showing every command and its output · ctrl+o to fold · shift+ctrl+o back"
	default:
		return "Folded shell commands · ctrl+o to show every command"
	}
}

// doing is what the model is doing right now, as FreeHand's activity line
// names it: running the command under way, writing, or thinking.
func (u *thread) doing() string {
	if st, ok := u.tools[u.activeTool]; ok && !st.Done && isCommandTool(st.Name) {
		return "Running"
	}
	switch u.phase {
	case "writing":
		return "Writing"
	case "tool":
		return "Running"
	default:
		return "Thinking"
	}
}

// activityLines draw the live end of the thread: a breathing dot and what the
// model is doing, for how long, and how to interrupt it. The command under way
// already has a row on the thread, with its own clock and the tail of what it
// has written, so the activity line does not repeat it.
func (u *thread) activityLines(width int) []string {
	if !u.running {
		return nil
	}
	elapsed := time.Since(u.runStart)
	// FreeHand's dot breathes between the dim and accent colours on a 2.6 s
	// cycle, and a band of light sweeps along the doing word at about nine
	// letters a second.
	pulse := 0.5 + 0.5*math.Sin(elapsed.Seconds()*2*math.Pi/2.6)
	dotRole := "dim"
	if pulse >= 0.5 {
		dotRole = "accent"
	}
	head := u.theme.Fg(dotRole, " ● ") + u.shimmer(u.doing()+"…", elapsed)
	trail := "  " + formatTook(elapsed)
	if tail := " · esc to interrupt"; sdktui.VisibleWidth(head)+len(trail)+len(tail)+1 <= width {
		trail += tail
	}
	return []string{u.md().mark(uiActivity), truncateLine(head+u.theme.Fg("dim", trail), width)}
}

// shimmer lights a moving band of the doing word, the way FreeHand's activity
// line does: a highlight about nine letters a second, at least three seconds a
// pass. The theme exposes named colours, so the band is accent against dim
// rather than upstream's continuous grey-to-white gradient.
func (u *thread) shimmer(text string, elapsed time.Duration) string {
	runes := []rune(text)
	if len(runes) == 0 {
		return ""
	}
	period := math.Max(3.0, float64(len(runes)+8)/9.0)
	centre := math.Mod(elapsed.Seconds(), period)/period*float64(len(runes)+8) - 4
	var out strings.Builder
	for i, r := range runes {
		lit := math.Max(0, 1-math.Abs(float64(i)-centre)/5)
		role := "dim"
		if lit > 0.45 {
			role = "accent"
		}
		out.WriteString(u.theme.Fg(role, string(r)))
	}
	return out.String()
}

// transcriptLines draws the turns, notes and receipts. Its result is cached
// on the Render snapshot: the rows do not change when only the dock height or
// the scroll offset moves.
func (u *thread) transcriptLines(width int) []string {
	lines := make([]string, 0, 128)
	userRows := make([]int, 0, len(u.turns))
	summarySpans := make([]lineSpan, 0, 8)
	defer func() {
		u.userRows, u.summarySpans = userRows, summarySpans
	}()
	for i := range u.turns {
		t := &u.turns[i]
		if t.Note != "" {
			lines = append(lines, u.noteLines(t.Note, width)...)
			lines = append(lines, "")
			// The note can arrive while the turn it belongs to is still open,
			// so its messages must render after it, not be skipped with it.
		}
		if t.HasUser {
			userRows = append(userRows, len(lines))
			if reminder, ok := systemReminderText(t.Prompt); ok {
				lines = append(lines, u.systemReminderLines(reminder, width)...)
			} else {
				lines = append(lines, u.userLines(t.Prompt, width)...)
			}
			lines = append(lines, u.md().mark(uiPipeBlank))
		}
		pending := make([]uiBlock, 0, 4)
		flush := func() bool {
			if len(pending) == 0 {
				return false
			}
			start := len(lines)
			lines = append(lines, u.summaryLine(pending, width)...)
			if len(lines) > start {
				summarySpans = append(summarySpans, lineSpan{start: start, end: len(lines)})
			}
			pending = pending[:0]
			return true
		}
		for _, m := range t.Messages {
			if m.Role != "assistant" {
				continue
			}
			for _, b := range m.Blocks {
				switch b.Kind {
				case "thinking":
					if u.hideThinking || strings.TrimSpace(b.Text) == "" {
						continue
					}
					if flush() {
						lines = append(lines, u.md().mark(uiPipeBlank))
					}
					lines = append(lines, u.thinkingLines(b.Text, width)...)
					lines = append(lines, u.md().mark(uiPipeBlank))
				case "text":
					if strings.TrimSpace(b.Text) == "" {
						continue
					}
					if flush() {
						// A run summary and the prose that follows it are
						// separate steps on the thread, with a pipe row
						// between them.
						lines = append(lines, u.md().mark(uiPipeBlank))
					}
					lines = append(lines, u.md().markdown(uiBranch, uiPipe, b.Text, width)...)
					lines = append(lines, u.md().mark(uiPipeBlank))
				case "toolCall":
					pending = append(pending, b)
				}
			}
		}
		if t == &u.turns[len(u.turns)-1] && u.streaming != nil {
			for _, b := range u.streaming.Blocks {
				if b.Kind == "thinking" {
					if u.hideThinking || strings.TrimSpace(b.Text) == "" {
						continue
					}
					if flush() {
						lines = append(lines, u.md().mark(uiPipeBlank))
					}
					lines = append(lines, u.thinkingLines(b.Text, width)...)
					lines = append(lines, u.md().mark(uiPipeBlank))
				} else if b.Kind == "text" && strings.TrimSpace(b.Text) != "" {
					if flush() {
						lines = append(lines, u.md().mark(uiPipeBlank))
					}
					lines = append(lines, u.md().markdown(uiBranch, uiPipe, b.Text, width)...)
					lines = append(lines, u.md().mark(uiPipeBlank))
				} else if b.Kind == "toolCall" {
					pending = append(pending, b)
				}
			}
		}
		flush()
		if t.Done {
			// The receipt closes the turn off the thread, not off the last
			// branch: a turn that ends in a tool summary gets the same blank
			// pipe a text reply already left behind.
			blank := u.md().mark(uiPipeBlank)
			if len(lines) == 0 || lines[len(lines)-1] != blank {
				lines = append(lines, blank)
			}
			took := "Done"
			if t.Took > 0 {
				took = "Worked for " + formatTook(t.Took)
			}
			line := u.theme.Fg("success", "✓") + " " + u.theme.Fg("dim", took)
			lines = append(lines, u.md().wrap(uiClose, uiIndent, line, width, false)...)
			lines = append(lines, "")
		}
	}
	// A turn whose only output is tools still gets its summary while it runs.
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// noteLines draw a harness note the way FreeHand draws a context edit: a ◆
// line with a bold label and a dim detail, outside the thread.
func (u *thread) noteLines(text string, width int) []string {
	text = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "[harness] "))
	if match := editedTranscriptRe.FindStringSubmatch(text); match != nil {
		detail := strings.ReplaceAll(match[1], " -> ", " → ")
		line := " ◆ " + u.theme.Bold("The model edited its own context") + u.theme.Fg("dim", " · "+detail)
		return u.md().wrap("", "", line, width, false)
	}
	// Other harness notes (a transcript that could not be parsed, an image
	// that could not be read) say what happened, without claiming an edit.
	return u.md().wrap(" ◆ ", "   ", u.theme.Fg("dim", text), width, false)
}

// systemReminderLines draw an injected reminder as a dim note in the thread
// instead of the shaded band a typed prompt gets, so it cannot be mistaken for
// your own message.
func (u *thread) systemReminderLines(text string, width int) []string {
	out := []string{
		u.md().mark(uiPipeBlank),
		u.md().mark(uiPipe) + u.theme.Fg("warning", "◇ system reminder"),
	}
	for _, line := range strings.Split(strings.TrimRight(cleanText(text), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			out = append(out, u.md().mark(uiPipeBlank))
			continue
		}
		out = append(out, u.md().wrap(uiPipe, uiPipe, u.theme.Fg("dim", line), width, false)...)
	}
	return out
}

// userLines draw what you sent: a shaded band across the full width, as
// FreeHand sets a person's words apart from the thread. What you write is
// Markdown like the model's prose (a prompt is often a whole document), so it
// is rendered rather than shown as source; the prose keeps the band's weight.
// The folded thread keeps a very long prompt's start, its end and a count of
// what is left out; Ctrl+O, which unfolds the commands, unfolds the prompt too.
func (u *thread) userLines(text string, width int) []string {
	text = cleanText(text)
	raw := strings.Split(strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
	if u.detail == detailFolded {
		raw = cutPrompt(raw)
	}
	rendered := u.md().markdownBlock(uiUserMark, uiUserRest, strings.Join(raw, "\n"), width, u.theme.Bold)
	out := make([]string, 0, len(rendered))
	for _, row := range rendered {
		out = append(out, u.theme.Bg("userMessageBg", padVisible(row, width)))
	}
	if len(out) == 0 {
		out = append(out, u.theme.Bg("userMessageBg", padVisible(u.md().mark(uiUserMark), width)))
	}
	return out
}

// outputLines draw a command's response under the thread. A language we can
// name goes through the host's highlighter; everything else stays dim.
func (u *thread) outputLines(lines []string, lang, lead string, width int) []string {
	room := width - sdktui.VisibleWidth(lead)
	if lang != "" {
		lines = highlightCode(strings.Join(lines, "\n"), lang, u.theme)
	}
	diff := lang == "" && looksLikeDiff(lines)
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		switch {
		case diff:
			line = u.theme.Fg(diffLineRole(line), cleanText(line))
		case lang == "":
			line = u.theme.Fg("dim", cleanText(line))
		}
		out = append(out, u.md().mark(lead)+truncateLine(line, room))
	}
	return out
}

// looksLikeDiff reports whether a plain command's output is a unified diff.
// The hunk header is the reliable sign: a bare leading + or - is common in
// logs and test tallies, and coloring those would be noise.
func looksLikeDiff(lines []string) bool {
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "diff --git "):
			return true
		case strings.HasPrefix(line, "@@ "):
			return true
		}
	}
	return false
}

// diffLineRole names the theme role a unified diff line takes: additions in
// the success colour, removals in the error colour, hunk headers in the
// accent, and the file headers and context dim.
func diffLineRole(line string) string {
	switch {
	case strings.HasPrefix(line, "+++ "), strings.HasPrefix(line, "--- "):
		return "dim"
	case strings.HasPrefix(line, "+"):
		return "success"
	case strings.HasPrefix(line, "-"):
		return "error"
	case strings.HasPrefix(line, "@@"):
		return "accent"
	}
	return "dim"
}

// thinkingLines draws a visible thinking run as PiG does: italic in the theme's
// thinkingText, hanging from the thread's branch marks. A hidden run draws
// nothing at all.
func (u *thread) thinkingLines(text string, width int) []string {
	raw := strings.Split(strings.TrimRight(cleanText(text), "\n"), "\n")
	out := make([]string, 0, len(raw))
	for i, line := range raw {
		mark := uiPipe
		if i == 0 {
			mark = uiBranch
		}
		if strings.TrimSpace(line) == "" {
			out = append(out, u.md().mark(mark))
			continue
		}
		styled := u.theme.Italic(u.theme.Fg("thinkingText", line))
		out = append(out, u.md().wrapStyled(mark, uiPipe, styled, width)...)
	}
	return out
}

func (u *thread) summaryLine(pending []uiBlock, width int) []string {
	names := make([]string, 0, len(pending))
	scripts := 0
	others := make([]uiBlock, 0, 2)
	active := false
	failed := make([]uiBlock, 0, 2)
	running := make([]uiBlock, 0, 2)
	for _, call := range pending {
		switch call.Name {
		case "bash":
			names = append(names, stringValue(call.Args["command"]))
		case "codemode":
			// A codemode call is a script the model ran, not a shell command;
			// it folds into the same run but counts on its own.
			scripts++
		default:
			others = append(others, call)
		}
		st := u.tools[call.ID]
		if st.Name == "" {
			st.Name = call.Name
		}
		if !st.Done {
			active = true
		}
		if isCommandTool(call.Name) && !st.Done && !st.Started.IsZero() {
			running = append(running, call)
		}
		if isCommandTool(call.Name) && st.failed() {
			failed = append(failed, call)
		}
	}
	out := make([]string, 0, 8)
	if len(names) > 0 || scripts > 0 {
		// FreeHand dims the folded run once it is done; while one call still
		// runs the present-tense line stays in the normal color, and only a
		// failed count takes the error color.
		styled := summaryTextWithTools(names, scripts, 0, active)
		if !active {
			styled = u.theme.Fg("dim", styled)
		}
		if len(failed) > 0 && u.detail == detailFolded {
			styled += u.theme.Fg("error", " · "+itoa(len(failed))+" failed")
		}
		out = append(out, u.md().wrapStyled(uiBranch, u.theme.Fg("borderMuted", uiPipe), styled, width)...)
	}
	// The commands and scripts are children of the run summary, not siblings:
	// they hang off a second branch so a run reads as one step with its own
	// rows. The fold keeps only a running command and the first few failures.
	type child struct {
		call   uiBlock
		failed bool
	}
	children := make([]child, 0, len(pending))
	truncatedFailed := false
	if u.detail == detailFolded {
		for _, call := range running {
			children = append(children, child{call: call})
		}
		for i, call := range failed {
			if i >= 3 {
				truncatedFailed = true
				break
			}
			children = append(children, child{call: call, failed: true})
		}
	} else {
		for _, call := range pending {
			if isCommandTool(call.Name) {
				children = append(children, child{call: call})
			}
		}
	}
	if len(children) > 0 {
		out = append(out, u.md().mark(uiPipe)+u.md().mark("│"))
		for i, c := range children {
			last := i == len(children)-1 && !truncatedFailed
			var rows []string
			switch {
			case c.failed:
				rows = u.commandDetail(c.call, true, detailFolded, width, last)
			case u.detail == detailFolded:
				rows = u.runningCommandDetail(c.call, width, last)
			default:
				rows = u.commandDetail(c.call, false, u.detail, width, last)
			}
			out = append(out, rows...)
			// Every pair of siblings is separated by a bare trunk row, whether
			// the child above kept its metadata inline or hung it below.
			if i < len(children)-1 {
				out = append(out, u.md().mark(uiPipe)+u.md().mark("│"))
			}
		}
	}
	for _, call := range others {
		out = append(out, u.otherToolDetail(call, width)...)
	}
	if len(names) == 0 && scripts == 0 {
		return out
	}
	if truncatedFailed {
		more := fmt.Sprintf("… and %d more failed", len(failed)-3)
		if width >= 56 {
			more += " (ctrl+o for every command)"
		} else {
			more += " (ctrl+o)"
		}
		// Start the note at the command text column, past the closing branch
		// and the width every command glyph occupies.
		out = append(out, u.md().mark(uiPipe+"╰─ ")+strings.Repeat(" ", 3)+u.theme.Fg("dim", more))
	}
	return out
}

// otherToolDetail draws a call that is not bash the way FreeHand's result()
// does: the tool and its arguments as a branch, then the first lines of what
// it returned.
func (u *thread) otherToolDetail(call uiBlock, width int) []string {
	st := u.tools[call.ID]
	args, _ := json.Marshal(call.Args)
	shown := cleanText(string(args))
	if shown == "" || shown == "null" {
		shown = "{}"
	}
	head := u.md().mark(uiBranch) + u.theme.Bold(call.Name) + "(" +
		u.theme.Fg("dim", truncateLine(shown, max(12, width-sdktui.VisibleWidth(uiBranch)-len(call.Name)-4))) + ")"
	if st.Error {
		head += u.theme.Fg("error", " failed")
	} else if st.Duration > 0 {
		head += u.theme.Fg("dim", " "+formatTook(st.Duration))
	}
	out := []string{truncateLine(head, width)}
	body := strings.TrimRight(cleanText(st.Result), "\n")
	if body != "" {
		lang := responseLanguage(body, call)
		lines := strings.Split(body, "\n")
		if lang != "" {
			lines = highlightCode(body, lang, u.theme)
		}
		if len(lines) > 3 {
			lines = lines[:3]
		}
		for _, line := range lines {
			if lang == "" {
				line = u.theme.Fg("dim", line)
			}
			out = append(out, u.md().mark(uiIndent)+truncateLine(line, width-sdktui.VisibleWidth(uiIndent)))
		}
	}
	return out
}

// commandDetail is one command under its run's summary — a shell command or a
// codemode script. With *failed* it is a failure, showing the end of its
// output. Otherwise *mode* decides how much of the command follows: the first
// mode keeps its later lines folded, the commands mode unfolds them, and the
// output mode adds the response. Until the output mode draws the whole response,
// the last three lines of what the command has written stay under it.
func (u *thread) commandDetail(call uiBlock, failed bool, mode uiDetail, width int, last bool) []string {
	return u.commandDetailRows(call, failed, mode, width, true, last)
}

// runningCommandDetail draws the command under way under the folded summary:
// one command row with its clock, timeout, cwd and "running", without the tail
// of output that the expanded modes show. The summary is often the only thing
// on screen, so this is where the task itself has to be named.
func (u *thread) runningCommandDetail(call uiBlock, width int, last bool) []string {
	return u.commandDetailRows(call, false, detailFolded, width, false, last)
}

func (u *thread) commandDetailRows(call uiBlock, failed bool, mode uiDetail, width int, withTail, last bool) []string {
	st := u.tools[call.ID]
	if st.Name == "" {
		st.Name = call.Name
	}
	if st.Command == "" {
		if call.Name == "codemode" {
			st.Command = stringValue(call.Args["code"])
		} else {
			st.Command = stringValue(call.Args["command"])
		}
	}
	command, _ := st.display(u.cwd)
	command = cleanText(command)
	lines := strings.Split(strings.TrimRight(command, "\n"), "\n")
	// The command itself is code too: a shell command reads as bash, a script
	// as JavaScript. The host colors it in the same palette as a code block.
	styled := highlightCode(command, commandLanguage(st.Name), u.theme)
	if len(styled) != len(lines) {
		styled = lines
	}
	first := ""
	if len(lines) > 0 {
		first = styled[0]
	}
	body, _, _ := st.parts()
	m := st.meta(u.cwd)
	failed = failed || m.Failed
	// FreeHand marks how a failed command ended in the error color, a running
	// one in the accent, and a successful one dim.
	statusRole := m.StatusRole
	if failed {
		statusRole = "error"
	}
	// A command is a child of its run summary: a branch for the row itself,
	// and a blank of the same width with a vertical line for everything that
	// hangs below it. The last child closes the group, so its hanging rows
	// carry blanks instead of a dangling pipe.
	branch, blank := "├─ ", "│  "
	if last {
		branch, blank = "╰─ ", "   "
	}
	lead := uiPipe + branch
	glyph := promptGlyph(st.Name, command)
	// The command's text starts past its glyph. Everything that belongs to the
	// command — the rest of a script, its metadata and its response — hangs
	// from that column, so the output reads under the command and not under
	// the glyph.
	textLead := uiPipe + blank + strings.Repeat(" ", sdktui.VisibleWidth(glyph))
	out := make([]string, 0, 8)
	head := u.theme.Fg("accent", glyph) + first
	// The count, duration, timeout, closing status and cwd are not in the
	// command line. They stay on it while the whole row fits, and otherwise
	// hang underneath on a row of their own, where wrapping keeps them visible.
	meta := make([]string, 0, 5)
	// The count is an affordance for lines the mode folds away. A failed
	// command shows its whole text, and the commands and output modes draw
	// it; repeating the count there would offer lines already on screen.
	folded := !failed && (mode == detailFolded || mode == detailFirst)
	showCount := folded && len(lines) > 1
	if showCount {
		meta = append(meta, u.theme.Fg("dim", fmt.Sprintf("+%d line%s", len(lines)-1, plural(len(lines)-1))))
	}
	if m.Took != "" {
		meta = append(meta, u.theme.Fg("dim", uiTimerGlyph+" "+m.Took))
	}
	if m.Timeout != "" {
		meta = append(meta, u.theme.Fg("dim", uiTimeoutGlyph+" "+m.Timeout))
	}
	if !st.Done {
		meta = append(meta, u.theme.Fg("accent", "running"))
	} else if m.Ending != "" {
		meta = append(meta, u.theme.Fg(statusRole, uiExitGlyph+"  "+m.Ending))
	}
	if m.Cwd != "" {
		meta = append(meta, u.theme.Fg("dim", uiCwdGlyph+"  "+m.Cwd))
	}
	metaText := strings.Join(meta, u.theme.Fg("dim", " · "))
	tailSep := " · "
	if showCount {
		// The count keeps the single leading space it has always had.
		tailSep = " "
	}
	if metaText != "" && sdktui.VisibleWidth(lead)+sdktui.VisibleWidth(head)+sdktui.VisibleWidth(tailSep)+sdktui.VisibleWidth(metaText) <= width {
		head += u.theme.Fg("dim", tailSep) + metaText
		metaText = ""
	}
	// The command wraps under its own text rather than losing its tail: a
	// here-document or a long path is often the part that names the work.
	out = append(out, u.md().wrapStyled(lead, textLead, head, width)...)
	// The first mode keeps one line per command: the rest of a script or a
	// here-document waits for the commands mode.
	rest := failed || mode == detailCommands || mode == detailOutput
	for i, line := range lines[1:] {
		if !rest || line == "" {
			break
		}
		out = append(out, u.md().wrapStyled(textLead, textLead, styled[i+1], width)...)
	}
	if metaText != "" {
		indent := u.md().mark(textLead)
		out = append(out, u.md().wrapStyled(indent, indent, metaText, width)...)
	}
	// A running command shows the last three lines it has streamed, so the
	// thread shows what it is doing without expanding the run. Once it ends,
	// the output belongs to the modes that draw it: the fold hides it and the
	// output mode shows all of it.
	if withTail && !failed && !st.Done {
		if tail := st.tail(3); len(tail) > 0 {
			out = append(out, u.md().mark(textLead))
			out = append(out, u.outputLines(tail, "", textLead, width)...)
		}
	}
	if failed || mode == detailOutput {
		var all []string
		lang := ""
		if failed {
			hint := ""
			if u.detail == detailFolded {
				if width >= 56 {
					hint = " (ctrl+o for all of it)"
				} else {
					hint = " (ctrl+o)"
				}
			}
			all = tailLines(body, 8, hint)
		} else {
			all = strings.Split(strings.TrimRight(cleanText(body), "\n"), "\n")
			if len(all) > 500 {
				all = append(all[:500], fmt.Sprintf("… +%d lines", len(all)-500))
			}
			lang = responseLanguage(body, call)
		}
		if len(all) == 1 && all[0] == "" {
			all = nil
		}
		if len(all) > 0 {
			// A blank hanging row keeps the command and its response from
			// reading as one block.
			out = append(out, u.md().mark(textLead))
			out = append(out, u.outputLines(all, lang, textLead, width)...)
		}
	}
	return out
}

func uiMessageFromMap(entry map[string]any) uiMessage {
	m := uiMessage{Role: stringValue(entry["role"]), ToolCall: stringValue(entry["toolCallId"])}
	if isError, ok := entry["isError"].(bool); ok {
		m.Failed = isError
	}
	if details := mapValue(entry["details"]); details != nil {
		if code, ok := numberValue(details["exitCode"]); ok && code != 0 {
			m.Failed = true
		}
	}
	m.Blocks = uiBlocks(entry["content"])
	for _, b := range m.Blocks {
		if b.Kind != "text" {
			continue
		}
		if match := bashExit.FindStringSubmatch(b.Text); len(match) == 2 {
			if code, err := strconv.Atoi(match[1]); err == nil && code != 0 {
				m.Failed = true
			}
		}
	}
	return m
}

func uiMessageFromData(value any) (uiMessage, bool) {
	entry := mapValue(value)
	if entry == nil {
		return uiMessage{}, false
	}
	return uiMessageFromMap(entry), true
}

func uiBlocks(content any) []uiBlock {
	switch value := content.(type) {
	case string:
		return []uiBlock{{Kind: "text", Text: value}}
	case []any:
		blocks := make([]uiBlock, 0, len(value))
		for _, raw := range value {
			part := mapValue(raw)
			switch stringValue(part["type"]) {
			case "text":
				blocks = append(blocks, uiBlock{Kind: "text", Text: stringValue(part["text"])})
			case "thinking":
				blocks = append(blocks, uiBlock{Kind: "thinking", Text: stringValue(part["thinking"])})
			case "toolCall":
				args, _ := part["arguments"].(map[string]any)
				blocks = append(blocks, uiBlock{Kind: "toolCall", ID: stringValue(part["id"]), Name: stringValue(part["name"]), Args: args})
			case "image":
				blocks = append(blocks, uiBlock{Kind: "text", Text: "[image]"})
			}
		}
		return blocks
	}
	return nil
}

func messageText(m uiMessage) string {
	var parts []string
	for _, b := range m.Blocks {
		if b.Kind == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func rawMessageText(content any) string {
	var parts []string
	for _, b := range uiBlocks(content) {
		if b.Kind == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func meterSeconds(text string) (time.Duration, bool) {
	m := meterElapsed.FindStringSubmatch(text)
	if len(m) != 2 {
		return 0, false
	}
	minutes, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	return time.Duration(minutes * float64(time.Minute)), true
}
