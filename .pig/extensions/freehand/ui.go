package freehand

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
	sdktui "github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

// The thread: a user turn hangs off one vertical line; each step is a branch,
// and the turn's receipt closes it. The glyphs and the summary wording follow
// microsoft/FreeHand's src/freehand/ui.py.
const (
	uiUserMark   = " › "
	uiBranch     = " ├─ "
	uiPipe       = " │  "
	uiPipeBlank  = " │"
	uiClose      = " ╰─ "
	uiIndent     = "    "
	uiInputMark  = " › "
	uiMaxInput   = 8192
	uiMaxHistory = 100
)

// uiSpinner is the busy cycle. It turns every uiSpinnerTick while a request is
// in flight, so the transcript shows the model is alive before its first token.
var uiSpinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

const uiSpinnerTick = 400 * time.Millisecond

var (
	meterElapsed = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?) min elapsed`)
	bashExit     = regexp.MustCompile(`\[exit ([0-9]+),`)
)

type uiBlock struct {
	Kind string // "text", "thinking", "toolCall"
	Text string
	ID   string
	Name string
	Args map[string]any
}

type uiMessage struct {
	Role     string
	ToolCall string
	Failed   bool
	Blocks   []uiBlock
}

type uiTurn struct {
	Prompt   string
	HasUser  bool
	Messages []uiMessage
	Done     bool
	Took     time.Duration
}

type uiToolState struct {
	Done     bool
	Error    bool
	Duration time.Duration
}

type uiState struct {
	mu         sync.Mutex
	ctx        sdk.Context
	theme      sdk.UITheme
	turns      []uiTurn
	tools      map[string]uiToolState
	streaming  *uiMessage
	running    bool
	runStart   time.Time
	spinner    int
	spinStop   chan struct{}
	pending    time.Duration
	input      []rune
	cursor     int
	scroll     int
	history    []string
	histIndex  int
	quitArmed  time.Time
	quit       bool
	closed     bool
	footer     footerSnapshot
	invalidate func()
	handle     *sdk.OverlayHandle
	focused    bool
	lastFocus  time.Time
	lastStream time.Time
	unsubWidth func()
	width      int
	height     int
	note       string
	// Render runs again for every host invalidation, including resizes and
	// theme changes. Keep the last frame so a quiet overlay costs a slice copy,
	// not a rebuild of the whole conversation.
	gen         uint64
	frame       []string
	frameGen    uint64
	frameW      int
	frameH      int
	frameScroll int
}

func newUIState() *uiState {
	return &uiState{tools: map[string]uiToolState{}}
}

// startUI opens the FreeHand-style full-screen transcript. It replaces PiG's
// main transcript, editor and footer while it is open, so it draws all three.
func (s *state) startUI(ctx sdk.Context) {
	if !active(ctx) || !ctx.HasUI() || ctx.Mode() != "tui" {
		return
	}
	u := s.ui
	if u == nil {
		return
	}
	u.ctx = ctx
	u.theme = ctx.UITheme()
	u.width = ctx.Width()
	u.height = ctx.Height()
	u.setFooter(s.footerSnapshot(ctx))
	u.loadTranscript(transcriptPath(ctx))
	unsub, err := ctx.OnWidthChange(func(c sdk.Context, _ int) {
		u.setSize(c)
		u.touch()
	})
	if err != nil {
		u.note = "resize: " + err.Error()
	} else {
		u.unsubWidth = unsub
	}
	go u.run(s)
}

func (u *uiState) run(s *state) {
	comp := &overlayComponent{u: u}
	u.mu.Lock()
	u.invalidate = nil
	u.mu.Unlock()
	_, err := u.ctx.Custom(comp, sdk.RemoteOverlayOptions{
		Overlay: true,
		OnHandle: func(h *sdk.OverlayHandle) {
			u.mu.Lock()
			u.handle = h
			u.mu.Unlock()
			_ = h.Focus()
		},
		OverlayOptions: &sdk.OverlayOptions{
			Width:     sdk.OverlayPercent(100),
			MaxHeight: sdk.OverlayPercent(100),
			Anchor:    "top-left",
			Margin:    &sdk.OverlayMargin{All: intPtr(0)},
		},
	})
	if err != nil {
		u.ctx.Notify("freehand: "+err.Error(), "error")
	}
	u.mu.Lock()
	quit := u.quit
	u.closed = true
	unsub := u.unsubWidth
	u.unsubWidth = nil
	u.mu.Unlock()
	if unsub != nil {
		unsub()
	}
	if quit {
		u.ctx.Shutdown()
	}
}

func intPtr(n int) *int { return &n }

type overlayComponent struct {
	u *uiState
}

func (c *overlayComponent) Render(width int) []string {
	u := c.u
	u.mu.Lock()
	if u.frameGen == u.gen && u.frameW == width && u.frameH == u.height && u.frameScroll == u.scroll {
		out := append([]string(nil), u.frame...)
		u.mu.Unlock()
		return out
	}
	gen := u.gen
	u.mu.Unlock()

	snap := u.snapshot()
	out := snap.render(width, snap.height)

	u.mu.Lock()
	if u.gen == gen {
		u.frame, u.frameGen, u.frameW, u.frameH, u.frameScroll = out, gen, width, u.height, u.scroll
	}
	u.mu.Unlock()
	return out
}

func (c *overlayComponent) HandleInput(data string) (sdk.RemoteComponentResult, error) {
	if sdktui.IsKeyRelease(data) {
		return sdk.RemoteComponentResult{}, nil
	}
	if c.u.handleInput(data) {
		return sdk.RemoteComponentResult{Done: true, Value: "quit"}, nil
	}
	return sdk.RemoteComponentResult{}, nil
}

func (c *overlayComponent) HandleMouse(event sdk.MouseEvent) (sdk.RemoteComponentResult, error) {
	if event.Type != sdk.MouseWheel {
		return sdk.RemoteComponentResult{}, nil
	}
	delta := event.WheelDelta
	if delta == 0 {
		delta = -1
	}
	c.u.mu.Lock()
	if delta < 0 {
		c.u.scrollUp(-delta)
	} else {
		c.u.scrollDown(delta)
	}
	c.u.touchLocked()
	c.u.mu.Unlock()
	return sdk.RemoteComponentResult{}, nil
}

func (c *overlayComponent) SetInvalidate(f func()) {
	c.u.mu.Lock()
	c.u.invalidate = f
	c.u.mu.Unlock()
}

// SetFocused keeps the full-screen overlay on the keyboard after a run. PiG
// puts focus back on its editor when the agent settles; without this the next
// keystroke goes to an editor the overlay covers.
func (c *overlayComponent) SetFocused(focused bool) {
	c.u.mu.Lock()
	c.u.focused = focused
	handle, closed := c.u.handle, c.u.closed
	retry := !focused && !closed && handle != nil && time.Since(c.u.lastFocus) > 150*time.Millisecond
	if retry {
		c.u.lastFocus = time.Now()
	}
	c.u.mu.Unlock()
	if retry {
		go func() { _ = handle.Focus() }()
	}
}

func (u *uiState) refocus() {
	u.mu.Lock()
	handle := u.handle
	u.mu.Unlock()
	if handle != nil {
		_ = handle.Focus()
	}
}

func (c *overlayComponent) Dispose() {
	c.u.mu.Lock()
	c.u.closed = true
	c.u.invalidate = nil
	unsub := c.u.unsubWidth
	c.u.unsubWidth = nil
	c.u.mu.Unlock()
	if unsub != nil {
		unsub()
	}
}

func (u *uiState) touch() {
	u.mu.Lock()
	u.gen++
	f := u.invalidate
	u.mu.Unlock()
	if f != nil {
		f()
	}
}

// overlayActive reports whether the full-screen UI is mounted and drawing the
// footer itself, so the host footer can be left alone.
func (u *uiState) overlayActive() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.handle != nil && !u.closed
}

func (u *uiState) setFooter(f footerSnapshot) {
	u.mu.Lock()
	u.footer = f
	u.gen++
	u.mu.Unlock()
}

func (u *uiState) setSize(ctx sdk.Context) {
	u.mu.Lock()
	u.width, u.height = ctx.Width(), ctx.Height()
	u.gen++
	u.mu.Unlock()
}

func (u *uiState) agentStart() {
	u.mu.Lock()
	if !u.running {
		u.runStart = time.Now()
	}
	u.running = true
	u.note = ""
	if u.spinStop == nil {
		stop := make(chan struct{})
		u.spinStop = stop
		go u.spin(stop)
	}
	u.mu.Unlock()
	u.refocus()
	u.touch()
}

func (u *uiState) agentEnd(took time.Duration) {
	u.mu.Lock()
	u.running = false
	if u.spinStop != nil {
		close(u.spinStop)
		u.spinStop = nil
	}
	if t := u.currentTurn(); t != nil {
		if took <= 0 {
			took = time.Since(u.runStart)
		}
		t.Done, t.Took = true, took
	}
	u.pending = 0
	u.mu.Unlock()
	u.refocus()
	u.touch()
}

// spin advances the busy glyph while a request is in flight. It stops on its
// own if the request ends before the channel is closed, so a stale goroutine
// can never keep redrawing a quiet UI.
func (u *uiState) spin(stop chan struct{}) {
	ticker := time.NewTicker(uiSpinnerTick)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			u.mu.Lock()
			if !u.running {
				u.mu.Unlock()
				return
			}
			u.spinner++
			u.mu.Unlock()
			u.touch()
		}
	}
}

// awaitingOutput reports a request with nothing yet on screen: no text has
// streamed and no tool is still running. That is exactly the gap where the
// transcript would otherwise sit blank, so it gets the busy line.
func (u *uiState) awaitingOutput() bool {
	if !u.running {
		return false
	}
	if u.streaming != nil {
		for _, b := range u.streaming.Blocks {
			if b.Kind == "text" && strings.TrimSpace(b.Text) != "" {
				return false
			}
		}
	}
	for _, st := range u.tools {
		if !st.Done {
			return false
		}
	}
	return true
}

// busyLine draws the "Working…" row, spinner first.
func (u *uiState) busyLine(width int) string {
	text := u.theme.Fg("accent", uiSpinner[u.spinner%len(uiSpinner)]+" Working…")
	if took := time.Since(u.runStart); took >= 2*time.Second {
		text += u.theme.Fg("dim", " "+formatTook(took))
	}
	return truncateLine(u.mark(uiBranch)+text, width)
}

func (u *uiState) currentTurn() *uiTurn {
	if len(u.turns) == 0 {
		u.turns = append(u.turns, uiTurn{})
	}
	return &u.turns[len(u.turns)-1]
}

func (u *uiState) addUser(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	t := u.currentTurn()
	if t.HasUser && !t.Done && len(t.Messages) == 0 && t.Prompt == text {
		return
	}
	if t.HasUser || len(t.Messages) > 0 {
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

func (u *uiState) addMessage(m uiMessage) {
	if m.Role == "user" {
		u.addUser(messageText(m))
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
	u.currentTurn().Messages = append(u.currentTurn().Messages, m)
}

func (u *uiState) streamStart(m uiMessage) {
	if m.Role != "assistant" {
		return
	}
	copy := m
	u.streaming = &copy
}

func (u *uiState) streamUpdate(m uiMessage) {
	if m.Role != "assistant" {
		return
	}
	copy := m
	u.streaming = &copy
}

func (u *uiState) streamEnd(m uiMessage) {
	u.streaming = nil
	u.addMessage(m)
}

func (u *uiState) toolStart(id, name string) {
	if id == "" {
		return
	}
	u.tools[id] = uiToolState{}
}

func (u *uiState) toolEnd(id string, isError bool, duration time.Duration) {
	if id == "" {
		return
	}
	st := u.tools[id]
	st.Done, st.Error, st.Duration = true, isError, duration
	u.tools[id] = st
}

func (u *uiState) setMeter(seconds time.Duration) {
	u.pending = seconds
	u.touch()
}

func (u *uiState) loadTranscript(path string) {
	body, err := osReadFile(path)
	if err != nil {
		return
	}
	u.replaceFromLines(strings.Split(strings.TrimSpace(string(body)), "\n"))
}

func (u *uiState) replaceFromLines(lines []string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.turns, u.tools, u.streaming = nil, map[string]uiToolState{}, nil
	var pending time.Duration
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry map[string]any
		if jsonUnmarshal(line, &entry) != nil {
			continue
		}
		role := stringValue(entry["role"])
		switch role {
		case "user":
			u.addUser(rawMessageText(entry["content"]))
		case "assistant", "toolResult":
			m := uiMessageFromMap(entry)
			u.addMessage(m)
		case "custom":
			if stringValue(entry["customType"]) == meterType {
				if seconds, ok := meterSeconds(stringValue(entry["content"])); ok {
					pending += seconds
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
	u.touchLocked()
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

func (u *uiState) touchLocked() {
	u.gen++
	if u.invalidate != nil {
		f := u.invalidate
		go f()
	}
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

// ---------- input ----------

func (u *uiState) handleInput(data string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	// Bracketed paste: insert its body as one edit.
	if strings.HasPrefix(data, "\x1b[200~") && strings.HasSuffix(data, "\x1b[201~") {
		text := strings.TrimSuffix(strings.TrimPrefix(data, "\x1b[200~"), "\x1b[201~")
		u.insert(strings.ReplaceAll(text, "\r\n", "\n"))
		u.touchLocked()
		return false
	}
	// A terminal may deliver typed text and the Enter that ends it as one
	// chunk. Insert the text and submit, rather than dropping the chunk as an
	// unknown key.
	if !strings.HasPrefix(data, "\x1b") {
		if n := len(data); n > 1 {
			if last := data[n-1]; last == '\r' || last == '\n' {
				if text := strings.TrimSuffix(data[:n-1], "\r"); text != "" {
					u.insert(text)
				}
				u.submitLocked()
				u.touchLocked()
				return false
			}
		}
	}
	switch {
	case sdktui.MatchesKey(data, sdktui.Key.Escape):
		if u.running {
			u.ctx.Abort()
			u.note = "stopped"
		} else {
			u.input, u.cursor = nil, 0
		}
	case sdktui.MatchesKey(data, sdktui.Key.Ctrl("c")):
		if len(u.input) > 0 {
			u.input, u.cursor = nil, 0
			u.quitArmed = time.Time{}
		} else if u.running {
			u.ctx.Abort()
			u.note = "stopped"
		} else if !u.quitArmed.IsZero() && time.Since(u.quitArmed) < 700*time.Millisecond {
			u.quit = true
			return true
		} else {
			u.quitArmed = time.Now()
			u.note = "press ctrl+c again to quit"
		}
	case sdktui.MatchesKey(data, sdktui.Key.Ctrl("d")):
		if len(u.input) == 0 {
			u.quit = true
			return true
		}
		u.deleteAt()
	case sdktui.MatchesKey(data, sdktui.Key.Shift(sdktui.Key.Enter)), sdktui.MatchesKey(data, sdktui.Key.Ctrl("j")):
		u.insert("\n")
	case sdktui.MatchesKey(data, sdktui.Key.Enter), sdktui.MatchesKey(data, sdktui.Key.Return):
		u.submitLocked()
		if u.quit {
			return true
		}
	case sdktui.MatchesKey(data, sdktui.Key.Backspace):
		if u.cursor > 0 {
			u.input = append(u.input[:u.cursor-1], u.input[u.cursor:]...)
			u.cursor--
		}
	case sdktui.MatchesKey(data, sdktui.Key.Delete):
		u.deleteAt()
	case sdktui.MatchesKey(data, sdktui.Key.Left):
		if u.cursor > 0 {
			u.cursor--
		}
	case sdktui.MatchesKey(data, sdktui.Key.Right):
		if u.cursor < len(u.input) {
			u.cursor++
		}
	case sdktui.MatchesKey(data, sdktui.Key.Home), sdktui.MatchesKey(data, sdktui.Key.Ctrl("a")):
		u.cursor = u.lineStartAt(u.cursor)
	case sdktui.MatchesKey(data, sdktui.Key.End), sdktui.MatchesKey(data, sdktui.Key.Ctrl("e")):
		u.cursor = u.lineEndAt(u.cursor)
	case sdktui.MatchesKey(data, sdktui.Key.Ctrl("u")):
		start := u.lineStartAt(u.cursor)
		u.input = append(u.input[:start], u.input[u.cursor:]...)
		u.cursor = start
	case sdktui.MatchesKey(data, sdktui.Key.Ctrl("k")):
		end := u.lineEndAt(u.cursor)
		u.input = append(u.input[:u.cursor], u.input[end:]...)
	case sdktui.MatchesKey(data, sdktui.Key.Ctrl("w")):
		for u.cursor > 0 && unicode.IsSpace(u.input[u.cursor-1]) {
			u.deleteAt()
		}
		for u.cursor > 0 && !unicode.IsSpace(u.input[u.cursor-1]) {
			u.deleteAt()
		}
	case sdktui.MatchesKey(data, sdktui.Key.PageUp):
		u.scrollUp(10)
	case sdktui.MatchesKey(data, sdktui.Key.PageDown):
		u.scrollDown(10)
	case sdktui.MatchesKey(data, sdktui.Key.Up):
		if len(u.input) == 0 {
			u.historyPrev()
		} else {
			u.moveCursorVertical(-1)
		}
	case sdktui.MatchesKey(data, sdktui.Key.Down):
		if len(u.input) == 0 {
			u.historyNext()
		} else {
			u.moveCursorVertical(1)
		}
	default:
		if ch, ok := sdktui.DecodePrintableKey(data); ok {
			u.insert(ch)
		} else if text, ok := printableChunk(data); ok {
			u.insert(text)
		}
	}
	u.touchLocked()
	return false
}

func printableChunk(data string) (string, bool) {
	if data == "" {
		return "", false
	}
	var b strings.Builder
	for _, r := range data {
		switch {
		case r == '\r':
			continue
		case r == '\n':
			b.WriteRune(r)
		case r < 32 || r == 127:
			return "", false
		default:
			b.WriteRune(r)
		}
	}
	return b.String(), true
}

func (u *uiState) lineStartAt(cursor int) int {
	cursor = min(cursor, len(u.input))
	for i := cursor; i > 0; i-- {
		if u.input[i-1] == '\n' {
			return i
		}
	}
	return 0
}

func (u *uiState) lineEndAt(cursor int) int {
	cursor = min(cursor, len(u.input))
	for i := cursor; i < len(u.input); i++ {
		if u.input[i] == '\n' {
			return i
		}
	}
	return len(u.input)
}

func (u *uiState) moveCursorVertical(delta int) {
	width := u.width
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

func (u *uiState) insert(text string) {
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
	u.scroll = 0
}

func (u *uiState) deleteAt() {
	if u.cursor < len(u.input) {
		u.input = append(u.input[:u.cursor], u.input[u.cursor+1:]...)
	}
}

func (u *uiState) submitLocked() {
	text := strings.TrimSpace(string(u.input))
	if text == "" {
		return
	}
	u.history = append(u.history, text)
	if len(u.history) > uiMaxHistory {
		u.history = u.history[len(u.history)-uiMaxHistory:]
	}
	u.histIndex = len(u.history)
	u.input, u.cursor, u.scroll, u.note = nil, 0, 0, ""
	if text == "/quit" || text == "/exit" {
		u.quit = true
		return
	}
	u.addUser(text)
	u.touchLocked()
	go u.send(text)
}

func (u *uiState) send(text string) {
	deliver := ""
	if idle, err := u.ctx.IsIdle(); err == nil && !idle {
		deliver = "followUp"
	}
	err := u.ctx.SendUserMessageWith(text, sdk.SendUserMessageOptions{DeliverAs: deliver, ExpandPromptTemplates: boolPtr(true)})
	if err != nil {
		u.mu.Lock()
		u.note = err.Error()
		u.mu.Unlock()
		u.touch()
	}
}

func boolPtr(v bool) *bool { return &v }

func (u *uiState) historyPrev() {
	if len(u.history) == 0 {
		return
	}
	if u.histIndex <= 0 || u.histIndex > len(u.history) {
		u.histIndex = len(u.history)
	}
	u.histIndex--
	u.input = []rune(u.history[u.histIndex])
	u.cursor = len(u.input)
	u.scroll = 0
}

func (u *uiState) historyNext() {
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
	u.scroll = 0
}

func (u *uiState) scrollUp(n int) {
	u.scroll += n
}

func (u *uiState) scrollDown(n int) {
	u.scroll = max(0, u.scroll-n)
}

// ---------- rendering ----------

// snapshot copies the state Render needs, so a long render never holds the
// mutex the input handler needs. PiG closes a focused component whose input
// queue fills, and the queue fills when a long render blocks that handler.
func (u *uiState) snapshot() *uiState {
	u.mu.Lock()
	defer u.mu.Unlock()
	c := &uiState{
		theme:   u.theme,
		tools:   make(map[string]uiToolState, len(u.tools)),
		footer:  u.footer,
		input:   append([]rune(nil), u.input...),
		cursor:  u.cursor,
		scroll:  u.scroll,
		note:    u.note,
		running: u.running,
		width:   u.width,
		height:  u.height,
		turns:   make([]uiTurn, len(u.turns)),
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

func (u *uiState) render(width, height int) []string {
	if width <= 0 {
		width = 100
	}
	if height <= 0 {
		height = 24
	}
	u.width, u.height = width, height
	lines := u.conversationLines(width)
	input := u.inputLines(width, height)
	footer := renderFooter(width, u.footer, u.theme)
	scroll := u.scroll
	note := u.note
	running := u.running

	bodyHeight := height - 2 - len(input)
	if bodyHeight < 1 {
		bodyHeight = 1
	}
	if scroll > max(0, len(lines)-bodyHeight) {
		scroll = max(0, len(lines)-bodyHeight)
	}
	end := len(lines) - scroll
	start := end - bodyHeight
	if start < 0 {
		start = 0
	}
	body := append([]string(nil), lines[start:end]...)
	for len(body) < bodyHeight {
		body = append(body, "")
	}

	out := make([]string, 0, height)
	out = append(out, body...)
	separator := u.theme.Fg("dim", strings.Repeat("─", width))
	out = append(out, separator)
	if note != "" && len(input) > 0 {
		extra := u.theme.Fg("dim", "  "+note)
		if running {
			extra = u.theme.Fg("dim", "  "+note)
		}
		last := len(input) - 1
		input[last] = joinRight(truncateLine(input[last], max(0, width-sdktui.VisibleWidth(extra))), extra, width)
	}
	out = append(out, input...)
	out = append(out, footer)
	for i := range out {
		out[i] = sdktui.TruncateToWidth(out[i], width, "", false)
	}
	return out
}

func joinRight(left, right string, width int) string {
	lw := sdktui.VisibleWidth(left)
	rw := sdktui.VisibleWidth(right)
	if lw+rw > width {
		right = sdktui.TruncateToWidth(right, max(0, width-lw), "", false)
		rw = sdktui.VisibleWidth(right)
	}
	if lw+rw > width {
		return right
	}
	return left + strings.Repeat(" ", width-lw-rw) + right
}

func truncateLine(line string, width int) string {
	if width <= 0 {
		return ""
	}
	return sdktui.TruncateToWidth(line, width, "", false)
}

// uiInputRow is one visual row of the editor: the rune range it shows. A hard
// line break is not part of any row.
type uiInputRow struct {
	start, end int
}

// inputRows lays the buffer out at width, splitting on newlines and soft
// wrapping each logical line. It reports the row that holds the cursor.
func (u *uiState) inputRows(width int) ([]uiInputRow, int) {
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
func (u *uiState) inputLines(width, height int) []string {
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

func (u *uiState) conversationLines(width int) []string {
	lines := make([]string, 0, 128)
	for i := range u.turns {
		t := &u.turns[i]
		if t.HasUser {
			lines = append(lines, u.markdown(uiUserMark, "   ", t.Prompt, width, false)...)
			lines = append(lines, u.mark(uiPipeBlank))
		}
		pending := make([]uiBlock, 0, 4)
		flush := func() {
			if len(pending) == 0 {
				return
			}
			lines = append(lines, u.summaryLine(pending, width)...)
			pending = pending[:0]
		}
		for _, m := range t.Messages {
			if m.Role != "assistant" {
				continue
			}
			for _, b := range m.Blocks {
				switch b.Kind {
				case "text":
					if strings.TrimSpace(b.Text) == "" {
						continue
					}
					flush()
					lines = append(lines, u.markdown(uiBranch, uiPipe, b.Text, width, false)...)
					lines = append(lines, u.mark(uiPipeBlank))
				case "toolCall":
					pending = append(pending, b)
				}
			}
		}
		if t == &u.turns[len(u.turns)-1] && u.streaming != nil {
			for _, b := range u.streaming.Blocks {
				if b.Kind == "text" && strings.TrimSpace(b.Text) != "" {
					flush()
					lines = append(lines, u.markdown(uiBranch, uiPipe, b.Text, width, false)...)
					lines = append(lines, u.mark(uiPipeBlank))
				} else if b.Kind == "toolCall" {
					pending = append(pending, b)
				}
			}
		}
		flush()
		if t.Done {
			line := u.theme.Fg("success", "✓") + " " + u.theme.Fg("dim", "Worked for "+formatTook(t.Took))
			if t.Took <= 0 {
				line = u.theme.Fg("success", "✓") + " " + u.theme.Fg("dim", "Done")
			}
			lines = append(lines, u.wrap(uiClose, uiIndent, line, width, false)...)
			lines = append(lines, "")
		}
	}
	// A turn whose only output is tools still gets its summary while it runs.
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if u.awaitingOutput() {
		lines = append(lines, u.busyLine(width))
	}
	if len(lines) > 2000 {
		lines = lines[len(lines)-2000:]
	}
	return lines
}

func formatTook(took time.Duration) string {
	if took <= 0 {
		return "0s"
	}
	seconds := int(math.Round(took.Seconds()))
	if seconds < 1 {
		return "0s"
	}
	if seconds < 60 {
		return fmt.Sprintf("%ds", seconds)
	}
	minutes := seconds / 60
	seconds -= minutes * 60
	if seconds == 0 {
		return fmt.Sprintf("%dm", minutes)
	}
	return fmt.Sprintf("%dm %ds", minutes, seconds)
}

func (u *uiState) summaryLine(pending []uiBlock, width int) []string {
	names := make([]string, 0, len(pending))
	other := 0
	active := false
	failed := 0
	for _, call := range pending {
		if call.Name == "bash" {
			names = append(names, stringValue(call.Args["command"]))
		} else {
			other++
		}
		st := u.tools[call.ID]
		if !st.Done {
			active = true
		}
		if st.Error {
			failed++
		}
	}
	text := summaryTextWithTools(names, other, active)
	if failed > 0 {
		text += " · " + itoa(failed) + " failed"
	}
	return u.wrap(uiBranch, uiPipe, text, width, active)
}

var (
	uiKinds = []struct{ kind, doing, did, one, many string }{
		{"search", "Searching for", "Searched for", "pattern", "patterns"},
		{"read", "Reading", "Read", "file", "files"},
		{"list", "Listing", "Listed", "directory", "directories"},
		{"run", "Running", "Ran", "shell command", "shell commands"},
	}
	writePattern = regexp.MustCompile(`(?m)(?:^|\s)(?:>>?|tee\b|sed\s+(?:-\w+\s+)*-i)|\s-(?:delete|exec)\b`)
)

func commandKind(command string) string {
	if writePattern.MatchString(command) {
		return "run"
	}
	for _, seg := range regexp.MustCompile(`\s*(?:&&|\|\||;|\||\n)\s*`).Split(strings.TrimSpace(command), -1) {
		words := strings.Fields(seg)
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "cd", "export", "set", "source", ".", "pushd", "popd":
			continue
		}
		first := words[0]
		if len(words) >= 2 && words[0] == "git" && words[1] == "grep" {
			first = "git grep"
		}
		switch first {
		case "grep", "rg", "ag", "ack", "find", "fd", "git grep":
			return "search"
		case "cat", "head", "tail", "less", "more", "nl", "wc", "bat":
			return "read"
		case "ls", "tree", "du", "exa", "eza":
			return "list"
		default:
			return "run"
		}
	}
	return "run"
}

func summaryText(commands []string, active bool) string {
	return summaryTextWithTools(commands, 0, active)
}

func summaryTextWithTools(commands []string, other int, active bool) string {
	counts := map[string]int{}
	for _, command := range commands {
		counts[commandKind(command)]++
	}
	var parts []string
	for i, k := range uiKinds {
		n := counts[k.kind]
		if n == 0 {
			continue
		}
		verb := k.did
		if active {
			verb = k.doing
		}
		if i > 0 && len(parts) > 0 {
			verb = strings.ToLower(verb[:1]) + verb[1:]
		}
		word := k.one
		if n != 1 {
			word = k.many
		}
		parts = append(parts, verb+" "+itoa(n)+" "+word)
	}
	if other > 0 {
		verb := "Used"
		if active {
			verb = "Using"
		}
		if len(parts) > 0 {
			verb = strings.ToLower(verb[:1]) + verb[1:]
		}
		word := "tool"
		if other != 1 {
			word = "tools"
		}
		parts = append(parts, verb+" "+itoa(other)+" "+word)
	}
	text := strings.Join(parts, ", ")
	if active {
		text += "…"
	}
	return text
}

func itoa(n int) string { return strconv.Itoa(n) }

func (u *uiState) markdown(first, rest, text string, width int, dim bool) []string {
	return u.wrap(first, rest, text, width, dim)
}

// wrap lays out one logical block under a first-line mark and a continuation
// mark, wrapping at width while accounting for the marks.
func (u *uiState) wrap(first, rest, text string, width int, dim bool) []string {
	firstW := sdktui.VisibleWidth(first)
	restW := sdktui.VisibleWidth(rest)
	avail := max(10, width-max(firstW, restW))
	raw := strings.Split(strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
	out := make([]string, 0, len(raw))
	for i, line := range raw {
		if i == 0 {
			out = append(out, u.markdownLine(line, first, rest, avail, dim)...)
			continue
		}
		out = append(out, u.markdownLine(line, rest, rest, avail, dim)...)
	}
	if len(out) == 0 {
		out = append(out, rest)
	}
	return out
}

// mark paints a structural glyph: the tree's pipes and branches recede into
// the theme's border tone, while the prompt arrow keeps the accent. Spaces are
// left unpainted so the frame stays free of useless escapes.
func (u *uiState) mark(glyph string) string {
	trimmed := strings.TrimRight(glyph, " ")
	if strings.TrimSpace(trimmed) == "" {
		return glyph
	}
	role := "borderMuted"
	if glyph == uiUserMark {
		role = "accent"
	}
	return u.theme.Fg(role, trimmed) + glyph[len(trimmed):]
}

func (u *uiState) markdownLine(line, mark, rest string, avail int, dim bool) []string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return []string{u.mark(rest)}
	}
	style := func(s string) string { return s }
	if dim {
		style = func(s string) string { return u.theme.Fg("dim", s) }
	} else if strings.HasPrefix(trimmed, "#") {
		trimmed = strings.TrimLeft(trimmed, "# ")
		style = func(s string) string { return u.theme.Fg("accent", s) }
	}
	segments := sdktui.WrapTextWithAnsi(style(trimmed), avail)
	if len(segments) == 0 {
		segments = []string{""}
	}
	out := make([]string, 0, len(segments))
	for i, segment := range segments {
		if i == 0 {
			out = append(out, u.mark(mark)+segment)
		} else {
			out = append(out, u.mark(rest)+segment)
		}
	}
	return out
}

func osReadFile(path string) ([]byte, error)     { return os.ReadFile(path) }
func jsonUnmarshal(data string, value any) error { return json.Unmarshal([]byte(data), value) }

// ---------- events ----------

func registerUIEvents(e *sdk.Extension, s *state) {
	ready := func(ctx sdk.Context) *uiState {
		return s.ui
	}
	e.OnEvent(sdk.EventMessageStart, func(ctx sdk.Context, data map[string]any) (any, error) {
		u := ready(ctx)
		if u == nil {
			return nil, nil
		}
		if m, ok := uiMessageFromData(data["message"]); ok {
			u.mu.Lock()
			u.streamStart(m)
			u.mu.Unlock()
			u.touch()
		}
		return nil, nil
	})
	e.OnEvent(sdk.EventMessageUpdate, func(ctx sdk.Context, data map[string]any) (any, error) {
		u := s.ui
		if u == nil {
			return nil, nil
		}
		m, ok := uiMessageFromData(data["message"])
		if !ok {
			return nil, nil
		}
		u.mu.Lock()
		u.streamUpdate(m)
		u.mu.Unlock()
		u.touch()
		return nil, nil
	})
	e.OnEvent(sdk.EventMessageEnd, func(ctx sdk.Context, data map[string]any) (any, error) {
		u := ready(ctx)
		if u == nil {
			return nil, nil
		}
		m, ok := uiMessageFromData(data["message"])
		if !ok {
			return nil, nil
		}
		u.mu.Lock()
		u.streamEnd(m)
		u.mu.Unlock()
		u.touch()
		return nil, nil
	})
	e.OnEvent(sdk.EventToolExecutionStart, func(ctx sdk.Context, data map[string]any) (any, error) {
		u := ready(ctx)
		if u == nil {
			return nil, nil
		}
		u.mu.Lock()
		u.toolStart(stringValue(data["toolCallId"]), stringValue(data["toolName"]))
		u.mu.Unlock()
		u.touch()
		return nil, nil
	})
	e.OnEvent(sdk.EventToolExecutionEnd, func(ctx sdk.Context, data map[string]any) (any, error) {
		u := ready(ctx)
		if u == nil {
			return nil, nil
		}
		duration := time.Duration(numberOrZero(data["durationMs"]) * float64(time.Millisecond))
		isError, _ := data["isError"].(bool)
		u.mu.Lock()
		u.toolEnd(stringValue(data["toolCallId"]), isError, duration)
		u.mu.Unlock()
		u.touch()
		return nil, nil
	})
	e.OnEvent(sdk.EventAgentStart, func(ctx sdk.Context, _ map[string]any) (any, error) {
		u := ready(ctx)
		if u == nil {
			return nil, nil
		}
		u.agentStart()
		return nil, nil
	})
	e.OnEvent(sdk.EventAgentEnd, func(ctx sdk.Context, _ map[string]any) (any, error) {
		u := ready(ctx)
		if u == nil {
			return nil, nil
		}
		u.agentEnd(0)
		return nil, nil
	})
	e.OnEvent(sdk.EventAgentSettled, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.installFooter(ctx)
		if s.ui != nil {
			s.ui.refocus()
			s.ui.touch()
		}
		return nil, nil
	})
	e.OnEvent(sdk.EventTurnEnd, func(ctx sdk.Context, _ map[string]any) (any, error) {
		u := ready(ctx)
		if u == nil {
			return nil, nil
		}
		u.touch()
		return nil, nil
	})
	e.OnEvent(sdk.EventModelSelect, func(ctx sdk.Context, _ map[string]any) (any, error) {
		u := ready(ctx)
		if u != nil {
			u.touch()
		}
		return nil, nil
	})
	e.OnEvent(sdk.EventThinkingLevelSelect, func(ctx sdk.Context, _ map[string]any) (any, error) {
		u := ready(ctx)
		if u != nil {
			u.touch()
		}
		return nil, nil
	})
}
