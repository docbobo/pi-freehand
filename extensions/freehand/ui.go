package freehand

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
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
	uiUserRest   = " │ "
	uiBranch     = " ├─ "
	uiPipe       = " │  "
	uiPipeBlank  = " │"
	uiActivity   = " ┆" // connects the thread to the live activity line
	uiClose      = " ╰─ "
	uiIndent     = " │    "   // tool output, under the thread
	uiFailure    = " │      " // a failed command's output, one level further in
	uiInputMark  = " › "
	uiMaxInput   = 8192
	uiMaxHistory = 100
	// A command's metadata is glyph-first: a running timer for how long it
	// took, a stopped one for the timeout the model set, a door for how it
	// ended, and a folder tree for a cwd outside the session.
	uiTimerGlyph   = "\U000f051b" // md-timer_outline
	uiTimeoutGlyph = "\U000f051e" // md-timer_off_outline
	uiExitGlyph    = "\U000f0206" // md-exit_to_app
	uiCwdGlyph     = "\uef81"     // fa-folder_tree
)

const (
	uiClockTick      = 150 * time.Millisecond
	uiSizePoll       = 250 * time.Millisecond
	uiDockRefresh    = 15 * time.Millisecond
	uiStreamRender   = 40 * time.Millisecond
	uiWheelRender    = 16 * time.Millisecond
	uiHighlightRetry = 500 * time.Millisecond
)

var (
	meterElapsed = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?) min elapsed`)
	bashExit     = regexp.MustCompile(`\[exit ([0-9]+),`)
	// durationStatus matches a status field that is only a wall time, so the
	// rest of the status is how the command ended.
	durationStatus = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?(?:ns|µs|ms|s|m|h)$`)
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
	// Note is a harness note between turns, such as the model having edited
	// its own transcript. FreeHand draws these as a ◆ line, not as a prompt.
	Note string
	Done bool
	Took time.Duration
}

type uiToolState struct {
	Name       string
	Command    string
	Cwd        string
	Result     string
	Timeout    float64
	HasTimeout bool
	Done       bool
	Error      bool
	Duration   time.Duration
	Started    time.Time
}

// uiDetail is how much of a run the thread shows. Ctrl+O walks the modes in
// order, shift+Ctrl+O walks them back, and either way the ladder wraps to the
// folded summary: the summary alone, then the
// first line of each command, then every command whole, then every command
// with its output. A run of one-line commands reads the same in the first two
// modes; a script or a here-document only unfolds once the commands mode shows
// its other lines.
type uiDetail int

const (
	detailFolded   uiDetail = iota // the run summary, with a failed command's tail
	detailFirst                    // the first line of each command
	detailCommands                 // every command whole, without its output
	detailOutput                   // every command whole, with its output
)

func (d uiDetail) next() uiDetail { return (d + 1) % 4 }
func (d uiDetail) prev() uiDetail { return (d + 3) % 4 }

type uiState struct {
	mu         sync.Mutex
	ctx        sdk.Context
	cwd        string // the session directory; a command's cwd is shown relative to it
	theme      sdk.UITheme
	turns      []uiTurn
	tools      map[string]uiToolState
	streaming  *uiMessage
	running    bool
	runStart   time.Time
	phase      string // thinking, writing or tool, as FreeHand's activity line names it
	activeTool string
	detail     uiDetail // ctrl+o: the folded run, its commands, or their output

	hideThinking bool // PiG hideThinkingBlock: Ctrl+T toggles it

	flash      string
	flashUntil time.Time
	spinStop   chan struct{}
	pending    time.Duration
	input      []rune
	cursor     int
	scroll     int
	maxScroll  int
	history    []string
	histIndex  int
	quitArmed  time.Time
	quit       bool
	closed     bool
	invalidate func()
	handle     *sdk.OverlayHandle
	lastStream time.Time
	unsubWidth func()
	unsubInput func()
	unsubTheme func()
	width      int
	height     int
	dockRows   int
	dockTimer  *time.Timer
	wheelTimer *time.Timer
	wheelDelta int
	// liveDock reads the rows the host's input dock takes; nil until startUI.
	liveDock func() (int, error)
	// dockFromHost records that the host has reported the dock, so the local
	// estimate from the editor text stops overriding it.
	dockFromHost bool
	mount        uint64
	note         string
	// liveHeight reads the host's current height; nil until startUI sets it.
	liveHeight func() int
	// Render runs again for every host invalidation, including resizes and
	// theme changes. Keep the last frame so a quiet overlay costs a slice copy,
	// not a rebuild of the whole conversation.
	//
	// gen counts the changes that alter what the thread says: messages,
	// streamed text, tool state, the detail mode and the theme. geomGen counts
	// the changes that only move the viewport: the height, the dock rows and
	// the scroll offset. The transcript rows are cached under gen and width, so
	// a prompt that wraps to another row — a geometry change — re-slices the
	// cached thread instead of re-rendering every turn in it.
	gen         uint64
	geomGen     uint64
	liveGen     uint64
	frame       []string
	frameGen    uint64
	frameGeom   uint64
	frameLive   uint64
	frameW      int
	frameH      int
	frameScroll int
	// thread is the rendered transcript, without the activity and flash rows
	// that change on their own. cacheThread is set only on the snapshot Render
	// works from, so tests and other callers see a fresh render.
	thread      []string
	threadGen   uint64
	threadW     int
	cacheThread bool
}

func newUIState() *uiState {
	// Until the host reports an editor, assume its one-row form: top border,
	// the input row, bottom border and footer.
	return &uiState{tools: map[string]uiToolState{}, dockRows: 4}
}

// syncThinkingSetting reads PiG's hideThinkingBlock setting once, when the
// overlay opens. In a running session Ctrl+T owns the choice: the host has no
// settings-changed event, and a delayed state push must not undo the key the
// user just pressed.
func (u *uiState) syncThinkingSetting(ctx sdk.Context) bool {
	settings, err := ctx.GetSettings()
	if err != nil {
		return false
	}
	hide := false // PiG's default: thinking is shown
	if value, ok := settings["hideThinkingBlock"].(bool); ok {
		hide = value
	}
	u.mu.Lock()
	changed := u.hideThinking != hide
	u.hideThinking = hide
	u.mu.Unlock()
	if changed {
		u.touch()
	}
	return true
}

// startUI opens the FreeHand-style full-screen transcript. It covers PiG's
// main transcript but leaves the editor and footer below it to the host.
func (s *state) startUI(ctx sdk.Context) {
	if !active(ctx) || !ctx.HasUI() || ctx.Mode() != "tui" {
		return
	}
	u := s.ui
	if u == nil {
		return
	}
	u.ctx = ctx
	u.cwd = ctx.Cwd()
	if !u.syncThinkingSetting(ctx) {
		// Settings are replicated after the extension registers. Retry once
		// rather than opening with the wrong visibility.
		time.AfterFunc(250*time.Millisecond, func() { u.syncThinkingSetting(ctx) })
	}
	// PiG draws its Working loader in the dock. The overlay ends above the
	// dock instead of covering the whole screen, so that loader would sit
	// under the thread while FreeHand draws its own activity line. Hide it:
	// the FreeHand line replaces PiG's spinner.
	ctx.SetWorkingVisible(false)
	setHighlightWake(u.touch)
	u.theme = ctx.UITheme()
	u.width = ctx.Width()
	u.height = ctx.Height()
	u.liveHeight = ctx.Height
	u.liveDock = ctx.DockHeight
	u.refreshLiveDock()
	u.loadTranscript(transcriptPath(ctx))
	unsub, err := ctx.OnWidthChange(func(c sdk.Context, _ int) {
		u.setSize(c)
		u.touch()
		u.scheduleDockRefresh()
	})
	if err != nil {
		u.note = "resize: " + err.Error()
	} else {
		u.unsubWidth = unsub
	}
	// The overlay does not capture the keyboard, so PiG's editor keeps typing,
	// Enter, history and paste. Only the scroll keys are taken here.
	if unsub, err := ctx.OnTerminalInput(func(data string) sdk.TerminalInputResult {
		// Raw listeners receive Kitty key releases too. Acting on one runs
		// the shortcut twice: ctrl+o flips back to its old state, a page key
		// jumps twice, and Enter or Escape hides and immediately restores
		// the overlay.
		if sdktui.IsKeyRelease(data) {
			return sdk.TerminalInputResult{}
		}
		u.mu.Lock()
		active := u.handle != nil && !u.closed
		u.mu.Unlock()
		if !active {
			return sdk.TerminalInputResult{}
		}
		// This runs before the editor inserts a paste. Reserve the rows the
		// paste will add now, or the overlay renders one frame at its old
		// height and paints over the first rows of the pasted block.
		u.growDockForPaste(data)
		// The host editor owns typing, and this handler runs before it sees
		// the chunk. Re-measure the dock once it has: a prompt that wraps to
		// another row must shrink the transcript by that row, and re-rendering
		// here would measure the text from before the key.
		u.scheduleDockRefresh()
		switch {
		case sdktui.MatchesKey(data, sdktui.Key.CtrlShift("o")):
			u.mu.Lock()
			u.cycleDetail(true)
			u.flashUntil = time.Now().Add(2 * time.Second)
			time.AfterFunc(2*time.Second, u.touchLive)
			u.touchLocked()
			u.mu.Unlock()
			return sdk.TerminalInputResult{Consume: true}
		case sdktui.MatchesKey(data, sdktui.Key.Ctrl("o")):
			u.mu.Lock()
			u.cycleDetail(false)
			u.flashUntil = time.Now().Add(2 * time.Second)
			time.AfterFunc(2*time.Second, u.touchLive)
			u.touchLocked()
			u.mu.Unlock()
			return sdk.TerminalInputResult{Consume: true}
		case sdktui.MatchesKey(data, sdktui.Key.Ctrl("t")):
			// Flip locally as well as letting PiG flip its setting: this
			// listener runs before the host keybinding, and the host has no
			// settings-changed event to redraw on.
			u.mu.Lock()
			u.hideThinking = !u.hideThinking
			u.touchLocked()
			u.mu.Unlock()
		case sdktui.MatchesKey(data, sdktui.Key.PageUp):
			u.mu.Lock()
			u.scrollUp(10)
			u.touchGeometryLocked()
			u.mu.Unlock()
			return sdk.TerminalInputResult{Consume: true}
		case sdktui.MatchesKey(data, sdktui.Key.PageDown):
			u.mu.Lock()
			u.scrollDown(10)
			u.touchGeometryLocked()
			u.mu.Unlock()
			return sdk.TerminalInputResult{Consume: true}
		}
		return sdk.TerminalInputResult{}
	}); err != nil {
		u.mu.Lock()
		u.note = "input: " + err.Error()
		u.mu.Unlock()
	} else {
		u.mu.Lock()
		u.unsubInput = unsub
		u.mu.Unlock()
	}
	if unsub, err := ctx.OnThemeChange(func(_ sdk.Context, theme sdk.UITheme) {
		clearHighlightCache()
		u.mu.Lock()
		u.theme = theme
		u.mu.Unlock()
		u.touch()
	}); err != nil {
		u.mu.Lock()
		u.note = "theme: " + err.Error()
		u.mu.Unlock()
	} else {
		u.mu.Lock()
		u.unsubTheme = unsub
		u.mu.Unlock()
	}
	u.scheduleDockRefresh()
	go u.watchSize()
	go u.run(s)
}

func (u *uiState) run(s *state) {
	// PiG closes a remote overlay when its message queue fills ("focused
	// input queue is full"), which takes the full-screen UI down with it.
	// Mount again on a fresh queue rather than leaving the session on PiG's
	// transcript; the state and the transcript are unchanged.
	delay := 50 * time.Millisecond
	for {
		u.mu.Lock()
		u.mount++
		mount := u.mount
		u.closed = false
		u.handle = nil
		u.invalidate = nil
		u.mu.Unlock()
		u.scheduleDockRefresh()
		comp := &overlayComponent{u: u, mount: mount}
		_, err := u.ctx.Custom(comp, sdk.RemoteOverlayOptions{
			Overlay: true,
			OnHandle: func(h *sdk.OverlayHandle) {
				u.mu.Lock()
				current := u.mount == mount
				if current {
					u.handle = h
				}
				u.mu.Unlock()
			},
			OverlayOptions: &sdk.OverlayOptions{
				Width:     sdk.OverlayPercent(100),
				MaxHeight: sdk.OverlayPercent(100),
				Anchor:    "top-left",
				Margin:    &sdk.OverlayMargin{All: intPtr(0)},
				// Leave the host editor focused. A capturing overlay drains a
				// modal input lease that posts one message per key plus one
				// invalidation per message; a paste overruns the SDK's 64-entry
				// queue and closes the overlay with "focused input queue is full".
				NonCapturing: true,
			},
		})
		u.mu.Lock()
		quit := u.quit
		u.closed = true
		u.handle = nil
		u.invalidate = nil
		u.mu.Unlock()
		if quit {
			break
		}
		if retriableOverlayError(err) {
			time.Sleep(delay)
			delay = min(time.Second, delay*2)
			continue
		}
		if err != nil {
			u.ctx.Notify("freehand: "+err.Error(), "error")
		}
		break
	}
	u.mu.Lock()
	if u.dockTimer != nil {
		u.dockTimer.Stop()
		u.dockTimer = nil
	}
	if u.wheelTimer != nil {
		u.wheelTimer.Stop()
		u.wheelTimer = nil
	}
	quit := u.quit
	unsubWidth, unsubInput, unsubTheme := u.unsubWidth, u.unsubInput, u.unsubTheme
	u.unsubWidth, u.unsubInput, u.unsubTheme = nil, nil, nil
	u.mu.Unlock()
	if unsubInput != nil {
		unsubInput()
	}
	if unsubWidth != nil {
		unsubWidth()
	}
	if unsubTheme != nil {
		unsubTheme()
	}
	if quit {
		u.ctx.Shutdown()
	}
}

// retriableOverlayError reports the close the host makes when its queue to a
// remote overlay fills. The overlay can be mounted again on a fresh queue.
func retriableOverlayError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "input queue is full")
}

func intPtr(n int) *int { return &n }

type overlayComponent struct {
	u     *uiState
	mount uint64
}

func (c *overlayComponent) current() bool {
	c.u.mu.Lock()
	defer c.u.mu.Unlock()
	return c.u.mount == c.mount
}

func (c *overlayComponent) Render(width int) []string {
	if !c.current() {
		return nil
	}
	u := c.u
	// The height is local SDK state, safe to read here. The dock needs a host
	// call, which renders must not make: the host waits for this frame.
	u.refreshLiveHeight()
	u.mu.Lock()
	if u.frameGen == u.gen && u.frameGeom == u.geomGen && u.frameLive == u.liveGen && u.frameW == width && u.frameH == u.height && u.frameScroll == u.scroll {
		out := append([]string(nil), u.frame...)
		u.mu.Unlock()
		return out
	}
	gen, geom, live := u.gen, u.geomGen, u.liveGen
	thread, threadGen, threadW := u.thread, u.threadGen, u.threadW
	u.mu.Unlock()

	snap := u.snapshot()
	snap.cacheThread = true
	snap.thread, snap.threadGen, snap.threadW = thread, threadGen, threadW
	out := snap.renderBody(width, snap.height)

	u.mu.Lock()
	// Content can shrink under the viewport (folding a command, a new
	// layout). Clamp the stored offset to what this frame can show, or
	// every later scroll stays outside the range and draws the same frame.
	if snap.maxScroll < u.scroll {
		u.scroll = snap.maxScroll
	}
	if u.gen == gen {
		u.thread, u.threadGen, u.threadW = snap.thread, snap.threadGen, snap.threadW
		if u.geomGen == geom && u.liveGen == live {
			u.frame, u.frameGen, u.frameGeom, u.frameLive = out, gen, geom, live
			u.frameW, u.frameH, u.frameScroll = width, u.height, u.scroll
		}
	}
	u.mu.Unlock()
	return out
}

// refreshLiveHeight takes the local terminal height. The SDK records height
// changes without notifying extensions, so only a read on each render draws a
// height-only resize.
func (u *uiState) refreshLiveHeight() bool {
	if u.liveHeight == nil {
		return false
	}
	if h := heightOf(u.liveHeight); h > 0 {
		return u.setLiveHeight(h)
	}
	return false
}

// refreshLiveDock asks the host for its dock height. It is a host call, so
// only the poller and the start-up path run it, never Render: the host waits
// for a frame while Render runs, and the call would wait for the host.
func (u *uiState) refreshLiveDock() bool {
	if u.liveDock == nil {
		return false
	}
	rows, ok := dockHeightOf(u.liveDock)
	return ok && u.setDockRows(rows)
}

// dockHeightOf reads the host's dock height without letting a stale context,
// or a host that cannot report it, panic the caller.
func dockHeightOf(read func() (int, error)) (rows int, ok bool) {
	defer func() { _ = recover() }()
	rows, err := read()
	return rows, err == nil
}

// setDockRows stores the host's dock height and invalidates the frame when it
// changed. A reported dock is authoritative: the local estimate from the
// editor text stops applying.
func (u *uiState) setDockRows(rows int) bool {
	if rows <= 0 { // the host reports 0 when it cannot describe the dock
		return false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.dockFromHost = true
	return u.setGeometryLocked(&u.dockRows, rows)
}

// heightOf reads the host height without letting a stale context, such as one
// replaced by a reload, panic the caller.
func heightOf(read func() int) (h int) {
	defer func() { _ = recover() }()
	return read()
}

// setLiveHeight stores the host height and invalidates the frame when it
// changed. It reports whether the height changed.
func (u *uiState) setLiveHeight(h int) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.setGeometryLocked(&u.height, h)
}

// setGeometryLocked stores one measured dimension and invalidates the frame
// when it changed. Caller holds u.mu.
func (u *uiState) setGeometryLocked(field *int, value int) bool {
	if *field == value {
		return false
	}
	*field = value
	u.geomGen++
	return true
}

// watchSize polls the host height. The SDK records height_change without
// telling extensions, and a height-only resize reaches no width handler, so
// nothing would redraw the overlay at the new size until some other event came
// along.
func (u *uiState) watchSize() {
	ticker := time.NewTicker(uiSizePoll)
	defer ticker.Stop()
	for range ticker.C {
		if !u.sizeStep() {
			return
		}
	}
}

// sizeStep polls the host height once. It reports whether the watcher should
// keep running: a quit, or a UI that never installed a height reader, ends it.
func (u *uiState) sizeStep() bool {
	u.mu.Lock()
	quit, read := u.quit, u.liveHeight
	u.mu.Unlock()
	if quit || read == nil {
		return false
	}
	// Both are polled even when the first reports a change, or a dock move
	// riding along with a resize waits another tick.
	heightChanged := u.refreshLiveHeight()
	dockChanged := u.refreshLiveDock()
	if heightChanged || dockChanged {
		u.touchGeometry()
	}
	return true
}

func (c *overlayComponent) HandleInput(data string) (sdk.RemoteComponentResult, error) {
	if !c.current() {
		return sdk.RemoteComponentResult{}, nil
	}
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
	// A trackpad sends a burst of wheel events, and the host renders the
	// component after every one. Leave scroll and the frame alone until the
	// burst settles: each event then hits the cached frame instead of
	// rebuilding the transcript, so the overlay's 64-message input queue
	// drains instead of filling and closing the overlay.
	c.u.mu.Lock()
	if delta < 0 {
		c.u.wheelDelta += -delta
	} else {
		c.u.wheelDelta -= delta
	}
	if c.u.wheelTimer == nil {
		c.u.wheelTimer = time.AfterFunc(uiWheelRender, c.u.flushWheel)
	}
	c.u.mu.Unlock()
	return sdk.RemoteComponentResult{}, nil
}

// flushWheel applies the wheel delta a burst accumulated.
func (u *uiState) flushWheel() {
	u.mu.Lock()
	u.wheelTimer = nil
	delta := u.wheelDelta
	u.wheelDelta = 0
	if delta > 0 {
		u.scrollUp(delta)
	} else if delta < 0 {
		u.scrollDown(-delta)
	}
	u.touchLocked()
	u.mu.Unlock()
}

func (c *overlayComponent) SetInvalidate(f func()) {
	c.u.mu.Lock()
	if c.u.mount == c.mount {
		c.u.invalidate = f
	}
	c.u.mu.Unlock()
}

func (c *overlayComponent) Dispose() {
	c.u.mu.Lock()
	if c.u.mount != c.mount {
		c.u.mu.Unlock()
		return
	}
	c.u.closed = true
	c.u.invalidate = nil
	c.u.mu.Unlock()
}

// scrollToTail drops any scroll offset, putting the view at the live tail.
func (u *uiState) scrollToTail() {
	u.mu.Lock()
	u.scroll = 0
	u.mu.Unlock()
	u.touchGeometry()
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

// touchLive redraws the activity and flash rows without invalidating the
// transcript cache. The busy ticker and the flash timers change only those, so
// a request in flight does not re-render every turn six times a second.
func (u *uiState) touchLive() {
	u.mu.Lock()
	u.liveGen++
	f := u.invalidate
	u.mu.Unlock()
	if f != nil {
		f()
	}
}

// touchGeometry invalidates the frame without the transcript cache, for a
// change that only moves the viewport (a resize or a dock row).
func (u *uiState) touchGeometry() {
	u.mu.Lock()
	u.geomGen++
	f := u.invalidate
	u.mu.Unlock()
	if f != nil {
		f()
	}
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
	u.phase = "thinking"
	u.activeTool = ""
	u.note = ""
	if u.spinStop == nil {
		stop := make(chan struct{})
		u.spinStop = stop
		go u.spin(stop)
	}
	u.mu.Unlock()
	u.touch()
}

func (u *uiState) agentEnd(took time.Duration) {
	u.mu.Lock()
	u.running = false
	u.phase = ""
	u.activeTool = ""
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
	u.touch()
}

// spin advances the busy glyph while a request is in flight. It stops on its
// own if the request ends before the channel is closed, so a stale goroutine
// can never keep redrawing a quiet UI.
func (u *uiState) spin(stop chan struct{}) {
	ticker := time.NewTicker(uiClockTick)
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
			u.mu.Unlock()
			u.touchLive()
		}
	}
}

// doing is what the model is doing right now, as FreeHand's activity line
// names it: running the command under way, writing, or thinking.
func (u *uiState) doing() string {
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
// model is doing, for how long, and — as in FreeHand's input area — the
// command under way with its own clock beneath it. FreeHand keeps this block in
// the input area; here it is the last part of the transcript, above the host's
// editor.
func (u *uiState) activityLines(width int) []string {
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
	lines := []string{u.mark(uiActivity), truncateLine(head+u.theme.Fg("dim", trail), width)}
	// Keep the command row even while there is no command: FreeHand's label
	// then stays put when thinking turns into running and back, instead of
	// moving up and down a row every time.
	command := ""
	if st, ok := u.tools[u.activeTool]; ok && !st.Done && isCommandTool(st.Name) && st.Command != "" {
		shown, cwd := st.Command, st.Cwd
		if st.Name == "bash" {
			shown, cwd = shownCommand(u.cwd, cwd, shown)
		}
		clock := " · " + uiTimerGlyph + " " + formatTook(time.Since(st.Started))
		if where := shownCwd(u.cwd, cwd); where != "" {
			clock += " · " + uiCwdGlyph + "  " + where
		}
		glyph := promptGlyph(st.Name, shown)
		room := max(12, width-sdktui.VisibleWidth(uiPipe)-sdktui.VisibleWidth(glyph)-sdktui.VisibleWidth(clock))
		first := strings.SplitN(shown, "\n", 2)[0]
		command = u.mark(uiPipe) + u.theme.Fg("accent", glyph) +
			truncateLine(cleanText(first), room) + u.theme.Fg("dim", clock)
	}
	return append(lines, command)
}

// shimmer lights a moving band of the doing word, the way FreeHand's activity
// line does: a highlight about nine letters a second, at least three seconds a
// pass. The theme exposes named colours, so the band is accent against dim
// rather than upstream's continuous grey-to-white gradient.
func (u *uiState) shimmer(text string, elapsed time.Duration) string {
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

// flashLines show the confirmation of a key that changed the view for a
// couple of seconds, like FreeHand's flash, so a toggle with nothing to expand
// in sight still answers.
func (u *uiState) flashLines(width int) []string {
	if u.flash == "" || !time.Now().Before(u.flashUntil) {
		return nil
	}
	return []string{u.mark(uiPipe) + u.theme.Fg("dim", truncateLine(u.flash, max(1, width-sdktui.VisibleWidth(uiPipe))))}
}

func (u *uiState) currentTurn() *uiTurn {
	if len(u.turns) == 0 {
		u.turns = append(u.turns, uiTurn{})
	}
	return &u.turns[len(u.turns)-1]
}

func (u *uiState) addUser(text string) {
	text = visibleUserText(text)
	if strings.TrimSpace(text) == "" {
		return
	}
	t := u.currentTurn()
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

// addNote appends a harness note after the current turn. It comes from the
// transcript loader, so it is display state, not model input.
func (u *uiState) addNote(text string) {
	u.mu.Lock()
	u.addNoteLocked(text)
	u.mu.Unlock()
}

func (u *uiState) addNoteLocked(text string) {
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

func (u *uiState) streamStart(m uiMessage) {
	if m.Role != "assistant" {
		return
	}
	copy := m
	u.streaming = &copy
	u.phase = "thinking"
}

// streamUpdate records one partial message and reports whether the frame
// should be rebuilt. A provider can send many deltas a second; rendering every
// one would keep the overlay worker busy and let PiG's 64-message queue fill.
// The final message end always renders, so the last token is never lost.
func (u *uiState) streamUpdate(m uiMessage) bool {
	if m.Role != "assistant" {
		return false
	}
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

func (u *uiState) streamEnd(m uiMessage) {
	u.streaming = nil
	u.addMessage(m)
}

func (u *uiState) toolStart(id, name string) {
	if id == "" {
		return
	}
	st := u.tools[id]
	st.Name, st.Started = name, time.Now()
	st.Done, st.Error = false, false
	u.tools[id] = st
	u.activeTool = id
	u.phase = "tool"
}

func (u *uiState) toolEnd(id string, isError bool, duration time.Duration, output string) {
	if id == "" {
		return
	}
	st := u.tools[id]
	st.Done, st.Error, st.Duration = true, isError, duration
	if output != "" {
		st.Result = output
	}
	u.tools[id] = st
	if u.activeTool == id {
		u.activeTool = ""
	}
	u.phase = "thinking"
}

func (u *uiState) setMeter(seconds time.Duration) {
	u.pending = seconds
	u.touchLive()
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

// touchGeometryLocked is touchGeometry for a caller that holds u.mu.
func (u *uiState) touchGeometryLocked() {
	u.geomGen++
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

// scrollBy scrolls the transcript and redraws. It is called from an extension
// shortcut, which PiG runs before the alternate screen's PageUp/PageDown
// viewport listener can take the key and scroll PiG's own transcript.
func (u *uiState) scrollBy(n int) {
	u.mu.Lock()
	if n > 0 {
		u.scrollUp(n)
	} else {
		u.scrollDown(-n)
	}
	u.touchGeometryLocked()
	u.mu.Unlock()
}

// ---------- rendering ----------

// snapshot copies the state Render needs, so a long render never holds the
// mutex the input handler needs. PiG closes a focused component whose input
// queue fills, and the queue fills when a long render blocks that handler.
func (u *uiState) snapshot() *uiState {
	u.mu.Lock()
	defer u.mu.Unlock()
	c := &uiState{
		gen:        u.gen,
		geomGen:    u.geomGen,
		liveGen:    u.liveGen,
		cwd:        u.cwd,
		theme:      u.theme,
		tools:      make(map[string]uiToolState, len(u.tools)),
		input:      append([]rune(nil), u.input...),
		cursor:     u.cursor,
		scroll:     u.scroll,
		note:       u.note,
		running:    u.running,
		runStart:   u.runStart,
		phase:      u.phase,
		activeTool: u.activeTool,
		detail:     u.detail,

		hideThinking: u.hideThinking,

		flash:      u.flash,
		flashUntil: u.flashUntil,
		width:      u.width,
		height:     u.height,
		dockRows:   u.dockRows,
		turns:      make([]uiTurn, len(u.turns)),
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

// measureDock updates the rows PiG's dock draws below the overlay: the
// editor's top border, its visible content rows, its bottom border and the
// footer. The editor wraps its text itself, so read it and lay it out the way
// the editor does instead of guessing a fixed height.
func (u *uiState) measureDock(width int) bool {
	u.mu.Lock()
	height, fromHost := u.height, u.dockFromHost
	u.mu.Unlock()
	if fromHost {
		return false
	}
	if width <= 0 || height <= 0 {
		return false
	}
	text, err := u.ctx.GetEditorText()
	if err != nil {
		return false
	}
	// prompt-arrow draws "› " before the first row and gives the editor a
	// width two cells narrower; the editor keeps one more cell for the cursor.
	content := editorRows(text, max(1, width-3), editorLineLimit(height))
	content += completionRows(text)
	rows := content + 3 // top border, content, bottom border, footer
	u.mu.Lock()
	changed := u.dockRows != rows
	if changed {
		u.dockRows = rows
		u.geomGen++
	}
	u.mu.Unlock()
	return changed
}

// scheduleDockRefresh re-measures the editor after the host has handled the
// input chunk this handler runs before. One timer covers a burst of keys; the
// measurement reads whatever text is there when it fires, and a key that does
// not change the dock's row count causes no render at all.
func (u *uiState) scheduleDockRefresh() {
	u.mu.Lock()
	if u.dockTimer == nil && !u.closed {
		u.dockTimer = time.AfterFunc(uiDockRefresh, u.refreshDock)
	}
	u.mu.Unlock()
}

func (u *uiState) refreshDock() {
	u.mu.Lock()
	u.dockTimer = nil
	width, closed := u.width, u.closed
	u.mu.Unlock()
	if closed {
		return
	}
	if u.measureDock(width) {
		u.touchGeometry()
	}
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

// growDockForPaste raises the dock for a paste before the host editor sees it.
// The later measurement lowers it again if the block replaced existing text.
func (u *uiState) growDockForPaste(data string) {
	u.mu.Lock()
	fromHost := u.dockFromHost
	u.mu.Unlock()
	if fromHost {
		return
	}
	body, ok := bracketedPasteBody(data)
	if !ok {
		return
	}
	text, err := u.ctx.GetEditorText()
	if err != nil {
		return
	}
	u.mu.Lock()
	width, height := u.width, u.height
	u.mu.Unlock()
	if width <= 0 || height <= 0 {
		return
	}
	rows := pasteDockRows(text, body, width, height)
	u.mu.Lock()
	grew := rows > u.dockRows
	if grew {
		u.dockRows = rows
	}
	u.mu.Unlock()
	if grew {
		u.touchGeometry()
	}
}

// completionRows is the extra dock height an open completion list adds. The
// overlay must end above it, or the menu it is offering is hidden behind the
// transcript. prompt-arrow's @ list shows up to eight paths and a position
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

// renderBody draws the transcript above the rows the host dock owns.
func (u *uiState) renderBody(width, height int) []string {
	if width <= 0 {
		width = 100
	}
	if height <= 0 {
		height = 24
	}
	u.width, u.height = width, height
	lines := u.conversationLines(width)
	scroll := u.scroll

	bodyHeight := height - u.dockRows
	if bodyHeight < 1 {
		bodyHeight = 1
	}
	maxScroll := max(0, len(lines)-bodyHeight)
	if scroll > maxScroll {
		scroll = maxScroll
	}
	u.maxScroll = maxScroll
	end := len(lines) - scroll
	start := end - bodyHeight
	if start < 0 {
		start = 0
	}
	body := append([]string(nil), lines[start:end]...)
	for len(body) < bodyHeight {
		body = append(body, "")
	}
	for i := range body {
		body[i] = sdktui.TruncateToWidth(body[i], width, "", false)
	}
	return body
}

// render draws the overlay's frame: the transcript rows above the host dock.
func (u *uiState) render(width, height int) []string {
	return u.renderBody(width, height)
}

// exitLines renders the whole FreeHand thread for the terminal's scrollback.
// The overlay lives on the alternate screen, and PiG's fullscreen exit would
// otherwise print the host transcript that was underneath it.
func (u *uiState) exitLines(width int) []string {
	snap := u.snapshot()
	if width <= 0 {
		width = snap.width
	}
	if width <= 0 {
		width = 100
	}
	lines := snap.transcriptLines(width)
	for i := range lines {
		lines[i] = truncateLine(lines[i], width)
	}
	return lines
}

// writeExitDump writes the FreeHand thread as the session's last output. It is
// called from session_shutdown after PiG's fullscreen renderer has stopped and
// restored the terminal, so the lines land in the same scrollback the host's
// transcript would have used. replace clears the host's transcript dump first;
// without it the console shows PiG's UI above FreeHand's thread.
func (u *uiState) writeExitDump(w io.Writer, replace bool) error {
	u.mu.Lock()
	width := u.width
	u.mu.Unlock()
	lines := u.exitLines(width)
	if len(lines) == 0 {
		return nil
	}
	var out strings.Builder
	if replace {
		// PiG printed its own transcript while leaving fullscreen. Erase the
		// screen and the scrollback it went into, so only FreeHand remains.
		out.WriteString("\x1b[3J\x1b[H\x1b[2J")
	}
	for _, line := range lines {
		out.WriteString(line)
		out.WriteByte('\n')
	}
	_, err := io.WriteString(w, out.String())
	return err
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

// thinkingLines draws a visible thinking run as PiG does: italic in the theme's
// thinkingText, hanging from the thread's branch marks. A hidden run draws
// nothing at all.
func (u *uiState) thinkingLines(text string, width int) []string {
	raw := strings.Split(strings.TrimRight(cleanText(text), "\n"), "\n")
	out := make([]string, 0, len(raw))
	for i, line := range raw {
		mark := uiPipe
		if i == 0 {
			mark = uiBranch
		}
		if strings.TrimSpace(line) == "" {
			out = append(out, u.mark(mark))
			continue
		}
		styled := u.theme.Italic(u.theme.Fg("thinkingText", line))
		out = append(out, u.wrapStyled(mark, uiPipe, styled, width)...)
	}
	return out
}

func (u *uiState) conversationLines(width int) []string {
	lines := u.transcriptLines(width)
	lines = append(lines, u.activityLines(width)...)
	lines = append(lines, u.flashLines(width)...)
	if len(lines) > 2000 {
		lines = lines[len(lines)-2000:]
	}
	return lines
}

// transcriptLines draws the turns, notes and receipts. Its result is cached
// on the Render snapshot: the rows do not change when only the dock height or
// the scroll offset moves.
func (u *uiState) transcriptLines(width int) []string {
	if u.cacheThread && u.thread != nil && u.threadGen == u.gen && u.threadW == width {
		return append([]string(nil), u.thread...)
	}
	lines := make([]string, 0, 128)
	for i := range u.turns {
		t := &u.turns[i]
		if t.Note != "" {
			lines = append(lines, u.noteLines(t.Note, width)...)
			lines = append(lines, "")
			// The note can arrive while the turn it belongs to is still open,
			// so its messages must render after it, not be skipped with it.
		}
		if t.HasUser {
			if reminder, ok := systemReminderText(t.Prompt); ok {
				lines = append(lines, u.systemReminderLines(reminder, width)...)
			} else {
				lines = append(lines, u.userLines(t.Prompt, width)...)
			}
			lines = append(lines, u.mark(uiPipeBlank))
		}
		pending := make([]uiBlock, 0, 4)
		flush := func() bool {
			if len(pending) == 0 {
				return false
			}
			lines = append(lines, u.summaryLine(pending, width)...)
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
						lines = append(lines, u.mark(uiPipeBlank))
					}
					lines = append(lines, u.thinkingLines(b.Text, width)...)
					lines = append(lines, u.mark(uiPipeBlank))
				case "text":
					if strings.TrimSpace(b.Text) == "" {
						continue
					}
					if flush() {
						// A run summary and the prose that follows it are
						// separate steps on the thread, with a pipe row
						// between them.
						lines = append(lines, u.mark(uiPipeBlank))
					}
					lines = append(lines, u.markdown(uiBranch, uiPipe, b.Text, width)...)
					lines = append(lines, u.mark(uiPipeBlank))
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
						lines = append(lines, u.mark(uiPipeBlank))
					}
					lines = append(lines, u.thinkingLines(b.Text, width)...)
					lines = append(lines, u.mark(uiPipeBlank))
				} else if b.Kind == "text" && strings.TrimSpace(b.Text) != "" {
					if flush() {
						lines = append(lines, u.mark(uiPipeBlank))
					}
					lines = append(lines, u.markdown(uiBranch, uiPipe, b.Text, width)...)
					lines = append(lines, u.mark(uiPipeBlank))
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
			blank := u.mark(uiPipeBlank)
			if len(lines) == 0 || lines[len(lines)-1] != blank {
				lines = append(lines, blank)
			}
			took := "Done"
			if t.Took > 0 {
				took = "Worked for " + formatTook(t.Took)
			}
			line := u.theme.Fg("success", "✓") + " " + u.theme.Fg("dim", took)
			lines = append(lines, u.wrap(uiClose, uiIndent, line, width, false)...)
			lines = append(lines, "")
		}
	}
	// A turn whose only output is tools still gets its summary while it runs.
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if u.cacheThread {
		u.thread, u.threadGen, u.threadW = lines, u.gen, width
	}
	return lines
}

var editedTranscriptRe = regexp.MustCompile(`^loaded your edited transcript \(([^)]*)\)\.?$`)

// noteLines draw a harness note the way FreeHand draws a context edit: a ◆
// line with a bold label and a dim detail, outside the thread.
func (u *uiState) noteLines(text string, width int) []string {
	text = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "[harness] "))
	if match := editedTranscriptRe.FindStringSubmatch(text); match != nil {
		detail := strings.ReplaceAll(match[1], " -> ", " → ")
		line := " ◆ " + u.theme.Bold("The model edited its own context") + u.theme.Fg("dim", " · "+detail)
		return u.wrap("", "", line, width, false)
	}
	// Other harness notes (a transcript that could not be parsed, an image
	// that could not be read) say what happened, without claiming an edit.
	return u.wrap(" ◆ ", "   ", u.theme.Fg("dim", text), width, false)
}

// systemReminderRe matches a message the harness injects between turns, such
// as Gas City's deferred mail reminder. It arrives in the user role, but it is
// not something the person typed.
var systemReminderRe = regexp.MustCompile(`(?s)^\s*<system-reminder>\s*(.*?)\s*</system-reminder>\s*$`)

func systemReminderText(text string) (string, bool) {
	match := systemReminderRe.FindStringSubmatch(text)
	if match == nil {
		return "", false
	}
	return match[1], true
}

// systemReminderLines draw an injected reminder as a dim note in the thread
// instead of the shaded band a typed prompt gets, so it cannot be mistaken for
// your own message.
func (u *uiState) systemReminderLines(text string, width int) []string {
	out := []string{
		u.mark(uiPipeBlank),
		u.mark(uiPipe) + u.theme.Fg("warning", "◇ system reminder"),
	}
	for _, line := range strings.Split(strings.TrimRight(cleanText(text), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			out = append(out, u.mark(uiPipeBlank))
			continue
		}
		out = append(out, u.wrap(uiPipe, uiPipe, u.theme.Fg("dim", line), width, false)...)
	}
	return out
}

// userLines draw what you sent: a shaded band across the full width, as
// FreeHand sets a person's words apart from the thread. What you write is
// Markdown like the model's prose (a prompt is often a whole document), so it
// is rendered rather than shown as source; the prose keeps the band's weight.
// The folded thread keeps a very long prompt's start, its end and a count of
// what is left out; Ctrl+O, which unfolds the commands, unfolds the prompt too.
func (u *uiState) userLines(text string, width int) []string {
	text = cleanText(text)
	raw := strings.Split(strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n"), "\n")
	if u.detail == detailFolded {
		raw = cutPrompt(raw)
	}
	rendered := u.markdownBlock(uiUserMark, uiUserRest, strings.Join(raw, "\n"), width, u.theme.Bold)
	out := make([]string, 0, len(rendered))
	for _, row := range rendered {
		out = append(out, u.theme.Bg("userMessageBg", padVisible(row, width)))
	}
	if len(out) == 0 {
		out = append(out, u.theme.Bg("userMessageBg", padVisible(u.mark(uiUserMark), width)))
	}
	return out
}

// cutPrompt keeps the start and the end of a prompt too long for the band,
// with a count of what is left out between them. The markers of a fenced block
// are dropped from the kept lines: one left at the seam would open a block that
// swallows the rest of the summary, so its code shows as ordinary text instead.
func cutPrompt(raw []string) []string {
	if len(raw) <= 12 {
		return raw
	}
	cut := make([]string, 0, 12)
	keep := func(lines []string) {
		for _, line := range lines {
			if _, _, fence := fenceAt(line); fence {
				continue
			}
			cut = append(cut, line)
		}
	}
	keep(raw[:6])
	cut = append(cut, fmt.Sprintf("… %d more lines", len(raw)-9))
	keep(raw[len(raw)-3:])
	return cut
}

func padVisible(line string, width int) string {
	return line + strings.Repeat(" ", max(0, width-sdktui.VisibleWidth(line)))
}

// formatTook is FreeHand's tui.duration: whole seconds, zero-padded minutes
// within an hour, and hours past that.
func formatTook(took time.Duration) string {
	seconds := int(took.Seconds())
	switch {
	case seconds < 60:
		return fmt.Sprintf("%ds", seconds)
	case seconds < 3600:
		return fmt.Sprintf("%dm %02ds", seconds/60, seconds%60)
	default:
		return fmt.Sprintf("%dh %02dm", seconds/3600, seconds%3600/60)
	}
}

// isCommandTool reports whether a call is drawn as a command on the thread:
// bash's shell command, and codemode, which runs tools from a script and is
// shown the same way.
func isCommandTool(name string) bool {
	return name == "bash" || name == "codemode"
}

// scriptFailed reports whether a codemode result says the script did not
// finish, whether or not PiG marked the tool result as an error.
func scriptFailed(result string) bool {
	return strings.HasPrefix(strings.TrimSpace(cleanText(result)), "Script failed")
}

// promptGlyph is the prompt a command line carries: Nerd Font's magnifier for
// a search, its document for a file read, its folder for a directory listing,
// its console for any other shell command, and its code square for a codemode
// script, whose first line stands in for the whole script. A git command gets
// its own mark for the subcommand: diff, commit, branch and merge each have
// one, and every other git subcommand falls back to the plain git mark. The
// GitHub CLI gets the GitHub mark. The glyph follows the same classification
// the run summary uses, so a search reads as a search in both places, and git
// grep keeps the magnifier. Two spaces keep the command off the glyph's edge.
func promptGlyph(name, command string) string {
	if name == "codemode" {
		return "  "
	}
	if first, _ := commandHead(command); first == "gh" {
		return "  "
	}
	if glyph, ok := gitGlyph(command); ok {
		return glyph
	}
	switch commandKind(command) {
	case "search":
		return "󰍉  "
	case "read":
		return "󰈙  "
	case "list":
		return "  "
	default:
		return "󰆍  "
	}
}

// gitGlyph is the prompt a git command line carries. git grep is a search, not
// a git operation, so it falls through to commandKind's magnifier. A command
// with no subcommand, or one whose subcommand this does not know, gets the
// plain git mark.
func gitGlyph(command string) (string, bool) {
	if first, _ := commandHead(command); first != "git" {
		return "", false
	}
	sub := gitSubcommand(command)
	switch sub {
	case "diff":
		return "  ", true
	case "commit":
		return "  ", true
	case "branch":
		return "  ", true
	case "merge":
		return "  ", true
	case "grep":
		return "", false
	default:
		return "  ", true
	}
}

// commandLanguage names the language a command line is written in: shell for
// bash, JavaScript for a codemode script.
func commandLanguage(name string) string {
	if name == "codemode" {
		return "javascript"
	}
	return "bash"
}

// bashParts split a bash result into its output, whether it succeeded, and
// the status FreeHand puts at the right of the call ("2.0s", "exit 1 · 2.0s").
func bashParts(result string) (body string, ok bool, status string) {
	result = strings.TrimRight(result, "\n")
	tail := result
	if i := strings.LastIndex(result, "\n"); i >= 0 {
		if candidate := result[i+1:]; strings.HasPrefix(strings.TrimSpace(candidate), "[") {
			body, tail = result[:i], candidate
		}
	}
	if !strings.HasPrefix(strings.TrimSpace(tail), "[") {
		return result, false, ""
	}
	fields := strings.Split(strings.Trim(strings.TrimSpace(tail), "[]"), ", ")
	if len(fields) == 0 {
		return body, false, ""
	}
	ok = fields[0] == "exit 0"
	if ok {
		fields = fields[1:]
	}
	return body, ok, strings.Join(fields, " · ")
}

// codemodeParts split a codemode result into its output, whether the script
// completed, and the status at the right of the call ("0.1s", "failed · 0.1s").
// The result opens with "Script completed" or "Script failed", a wall time,
// then the output after "Output:". A script that fails keeps the partial
// output and its "Script error:" tail, which is what the thread shows.
func codemodeParts(result string) (body string, ok bool, status string) {
	lines := strings.Split(strings.TrimRight(cleanText(result), "\n"), "\n")
	head := strings.TrimSpace(lines[0])
	if !strings.HasPrefix(head, "Script completed") && !strings.HasPrefix(head, "Script failed") {
		return strings.TrimRight(cleanText(result), "\n"), false, ""
	}
	ok = strings.HasPrefix(head, "Script completed")
	wall := ""
	start := 1
	for start < len(lines) {
		trimmed := strings.TrimSpace(lines[start])
		fields := strings.Fields(trimmed)
		if len(fields) == 4 && fields[0] == "Wall" && fields[1] == "time" && fields[3] == "seconds" {
			wall = fields[2] + "s"
			start++
			continue
		}
		if trimmed == "Output:" {
			start++
		}
		break
	}
	body = strings.TrimLeft(strings.TrimRight(strings.Join(lines[start:], "\n"), "\n"), "\n")
	status = wall
	if !ok {
		status = "failed"
		if wall != "" {
			status += " · " + wall
		}
	}
	return body, ok, status
}

// commandStatusParts split a bash or codemode status into how long the
// command ran and how it ended: "2.0s", "exit 1 · 2.0s", "failed · 0.1s" or
// "killed after 120s timeout". A field that is only a duration is the former;
// every other field is the latter.
func commandStatusParts(status string) (took, ending string) {
	for _, part := range strings.Split(status, " · ") {
		if part == "" {
			continue
		}
		if durationStatus.MatchString(part) {
			took = part
			continue
		}
		ending = strings.TrimPrefix(part, "exit ")
	}
	return took, ending
}

// responseLanguage names the language of what a command returned, when it has
// one: a JSON value (what most codemode scripts return), a unified diff, or a
// file a tool read, whose path gives its type.
func responseLanguage(body string, call uiBlock) string {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return ""
	}
	// A codemode result is the script's return value, often a JSON object with
	// a console block after it, so the opening bracket is the reliable sign.
	if first := trimmed[0]; first == '{' || first == '[' {
		return "json"
	}
	if strings.HasPrefix(trimmed, "diff --git ") {
		return "diff"
	}
	if call.Name == "read" {
		if lang, ok := sdk.GetLanguageFromPath(stringValue(call.Args["path"])); ok {
			return lang
		}
	}
	if call.Name == "bash" {
		return readCommandLanguage(stringValue(call.Args["command"]))
	}
	return ""
}

// readCommandLanguage names the language of a file a shell command prints
// whole — `cat`, `head`, `tail`, `bat` — taking the last command of the line
// and the first argument with a known extension. A search's hits and a test's
// log are not a file's contents, so they return "".
func readCommandLanguage(command string) string {
	segment := command
	for _, sep := range []string{"&&", "||", ";", "|", "\n"} {
		if i := strings.LastIndex(segment, sep); i >= 0 {
			segment = segment[i+len(sep):]
		}
	}
	words := strings.Fields(segment)
	if len(words) == 0 {
		return ""
	}
	switch words[0] {
	case "cat", "bat", "head", "tail", "nl", "less", "more":
	default:
		return ""
	}
	for _, word := range words[1:] {
		if strings.HasPrefix(word, "-") || strings.ContainsAny(word, "<>|&$`") {
			continue
		}
		if lang, ok := sdk.GetLanguageFromPath(word); ok {
			return lang
		}
	}
	return ""
}

// outputLines draw a command's response under the thread. A language we can
// name goes through the host's highlighter; everything else stays dim.
func (u *uiState) outputLines(lines []string, lang, lead string, width int) []string {
	room := width - sdktui.VisibleWidth(lead)
	if lang != "" {
		lines = highlightCode(strings.Join(lines, "\n"), lang, u.theme)
	}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if lang == "" {
			line = u.theme.Fg("dim", cleanText(line))
		}
		out = append(out, u.mark(lead)+truncateLine(line, room))
	}
	return out
}

// tailLines keeps the end of a failed command's output, where the reason is,
// and counts what it left out first.
func tailLines(body string, limit int, hint string) []string {
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	if len(lines) <= limit {
		return lines
	}
	head := []string{fmt.Sprintf("… +%d earlier lines%s", len(lines)-limit+1, hint)}
	return append(head, lines[len(lines)-(limit-1):]...)
}

// cycleDetail is ctrl+o, and shift+ctrl+o going back: it walks the detail
// modes and says what the thread now shows. Folding shortens the transcript, so
// the old offset can be far outside it; the view returns to the live tail, as a
// terminal does after a redraw. A terminal that cannot tell shift+ctrl+o from
// ctrl+o sends the same byte, so there it simply advances.
func (u *uiState) cycleDetail(back bool) {
	if back {
		u.detail = u.detail.prev()
	} else {
		u.detail = u.detail.next()
	}
	if u.detail == detailFolded {
		u.scroll = 0
	}
	u.flash = u.detailFlash()
}

// detailFlash names the mode the thread is in and how to leave it: ctrl+o
// advances, shift+ctrl+o goes back.
func (u *uiState) detailFlash() string {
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

func (u *uiState) summaryLine(pending []uiBlock, width int) []string {
	names := make([]string, 0, len(pending))
	scripts := 0
	others := make([]uiBlock, 0, 2)
	active := false
	failed := make([]uiBlock, 0, 2)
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
		if !st.Done {
			active = true
		}
		if isCommandTool(call.Name) && (st.Error || scriptFailed(st.Result)) {
			failed = append(failed, call)
		}
	}
	out := make([]string, 0, 4)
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
		out = append(out, u.wrapStyled(uiBranch, u.theme.Fg("borderMuted", uiPipe), styled, width)...)
	}
	for _, call := range others {
		out = append(out, u.otherToolDetail(call, width)...)
	}
	if len(names) == 0 && scripts == 0 {
		return out
	}
	if u.detail != detailFolded {
		for _, call := range pending {
			if isCommandTool(call.Name) {
				out = append(out, u.commandDetail(call, false, u.detail, width)...)
			}
		}
		return out
	}
	for i, call := range failed {
		if i >= 3 {
			break
		}
		out = append(out, u.commandDetail(call, true, detailFolded, width)...)
	}
	if len(failed) > 3 {
		more := fmt.Sprintf("… and %d more failed", len(failed)-3)
		if width >= 56 {
			more += " (ctrl+o for every command)"
		} else {
			more += " (ctrl+o)"
		}
		out = append(out, u.mark(uiIndent)+u.theme.Fg("dim", more))
	}
	return out
}

// otherToolDetail draws a call that is not bash the way FreeHand's result()
// does: the tool and its arguments as a branch, then the first lines of what
// it returned.
func (u *uiState) otherToolDetail(call uiBlock, width int) []string {
	st := u.tools[call.ID]
	args, _ := json.Marshal(call.Args)
	shown := cleanText(string(args))
	if shown == "" || shown == "null" {
		shown = "{}"
	}
	head := u.mark(uiBranch) + u.theme.Bold(call.Name) + "(" +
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
			out = append(out, u.mark(uiIndent)+truncateLine(line, width-sdktui.VisibleWidth(uiIndent)))
		}
	}
	return out
}

// commandDetail is one command under its run's summary — a shell command or a
// codemode script. With *failed* it is a failure, showing the end of its
// output. Otherwise *mode* decides how much of the command follows: the first
// mode keeps its later lines folded, the commands mode unfolds them, and the
// output mode adds the response.
func (u *uiState) commandDetail(call uiBlock, failed bool, mode uiDetail, width int) []string {
	st := u.tools[call.ID]
	command := st.Command
	if command == "" {
		if call.Name == "codemode" {
			command = stringValue(call.Args["code"])
		} else {
			command = stringValue(call.Args["command"])
		}
	}
	command = cleanText(command)
	cwd := st.Cwd
	if call.Name == "bash" {
		// The tool applies a leading cd as the invocation's directory. Draw
		// the command it actually runs and name that directory in the
		// metadata, where a cwd argument is already shown.
		command, cwd = shownCommand(u.cwd, cwd, command)
	}
	lines := strings.Split(strings.TrimRight(command, "\n"), "\n")
	// The command itself is code too: a shell command reads as bash, a script
	// as JavaScript. The host colors it in the same palette as a code block.
	styled := highlightCode(command, commandLanguage(call.Name), u.theme)
	if len(styled) != len(lines) {
		styled = lines
	}
	first := ""
	if len(lines) > 0 {
		first = styled[0]
	}
	body, ok, status := "", false, ""
	if call.Name == "codemode" {
		body, ok, status = codemodeParts(st.Result)
	} else {
		body, ok, status = bashParts(st.Result)
	}
	// The status names how long the command ran and how it ended; the two
	// draw apart, each behind its own glyph.
	took, ending := "", ""
	if st.Done {
		took, ending = commandStatusParts(status)
	}
	if took == "" && st.Duration > 0 {
		took = formatTook(st.Duration)
	}
	// FreeHand marks how a failed command ended in the error color, a running
	// one in the accent, and a successful one dim.
	statusRole := "dim"
	if !st.Done {
		statusRole = "accent"
	} else if failed || st.Error || !ok {
		statusRole = "error"
	}
	lead := uiPipe + "  "
	if failed {
		lead = uiIndent
	}
	out := make([]string, 0, 8)
	head := u.mark(lead) + u.theme.Fg("accent", promptGlyph(call.Name, command)) + first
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
	if took != "" {
		meta = append(meta, u.theme.Fg("dim", uiTimerGlyph+" "+took))
	}
	if st.HasTimeout {
		meta = append(meta, u.theme.Fg("dim", uiTimeoutGlyph+" "+formatTook(time.Duration(st.Timeout*float64(time.Second)))))
	}
	if !st.Done {
		meta = append(meta, u.theme.Fg("accent", "running"))
	} else if ending != "" {
		meta = append(meta, u.theme.Fg(statusRole, uiExitGlyph+"  "+ending))
	}
	if where := shownCwd(u.cwd, cwd); where != "" {
		meta = append(meta, u.theme.Fg("dim", uiCwdGlyph+"  "+where))
	}
	metaText := strings.Join(meta, u.theme.Fg("dim", " · "))
	tailSep := " · "
	if showCount {
		// The count keeps the single leading space it has always had.
		tailSep = " "
	}
	if metaText != "" && sdktui.VisibleWidth(head)+sdktui.VisibleWidth(tailSep)+sdktui.VisibleWidth(metaText) <= width {
		head += u.theme.Fg("dim", tailSep) + metaText
		metaText = ""
	}
	out = append(out, truncateLine(head, width))
	// The first mode keeps one line per command: the rest of a script or a
	// here-document waits for the commands mode.
	rest := failed || mode == detailCommands || mode == detailOutput
	for i, line := range lines[1:] {
		if !rest || line == "" {
			break
		}
		out = append(out, u.mark(lead+"  ")+truncateLine(styled[i+1], width-sdktui.VisibleWidth(lead)-2))
	}
	if metaText != "" {
		indent := u.mark(lead + "   ")
		out = append(out, u.wrapStyled(indent, indent, metaText, width)...)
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
		lead := uiIndent
		if failed {
			lead = uiFailure
		}
		out = append(out, u.outputLines(all, lang, lead, width)...)
	}
	return out
}

// shownCommand is the bash command and working directory the thread draws. The
// tool treats a leading "cd DIR &&" or "cd DIR;" as the invocation's directory,
// so the thread shows the rest of the command and lets shownCwd name the
// directory beside it instead of echoing a cd that bash will not run. Like
// shownCwd it is called once per command on every frame, so it compares paths
// and does not stat them.
func shownCommand(session, requested, command string) (string, string) {
	target, rest, ok := splitCdPrefix(command)
	if !ok {
		return command, requested
	}
	base, err := cwdPath(session, requested)
	if err != nil {
		return command, requested
	}
	directory, err := cwdPath(base, target)
	if err != nil {
		return command, requested
	}
	return rest, directory
}

// shownCwd names a tool call's cwd for the thread: the session directory is
// implicit and empty, a directory under it reads relative to it, and anything
// else stays as the model wrote it. It is called once per command on every
// frame, so it compares paths and does not stat them.
func shownCwd(session, dir string) string {
	if dir == "" || session == "" {
		return dir
	}
	resolved := dir
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(session, resolved)
	}
	resolved = filepath.Clean(resolved)
	if resolved == filepath.Clean(session) {
		return ""
	}
	if rel, err := filepath.Rel(session, resolved); err == nil &&
		rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return rel
	}
	return dir
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

var (
	uiKinds = []struct{ kind, doing, did, one, many string }{
		{"search", "Searching for", "Searched for", "pattern", "patterns"},
		{"read", "Reading", "Read", "file", "files"},
		{"list", "Listing", "Listed", "directory", "directories"},
		{"run", "Running", "Ran", "shell command", "shell commands"},
		{"script", "Running", "Ran", "script", "scripts"},
	}
	writePattern = regexp.MustCompile(`(?m)(?:^|\s)(?:>>?|tee\b|sed\s+(?:-\w+\s+)*-i)|\s-(?:delete|exec)\b`)
	// commandSplit breaks a shell line at its operators. It is a package
	// variable, not a MustCompile in commandKind: the folded run summary calls
	// commandKind once per command on every frame, and compiling there cost
	// more than the classification itself.
	commandSplit = regexp.MustCompile(`\s*(?:&&|\|\||;|\||\n)\s*`)
)

// commandHead names the first command in a shell line, skipping the directory
// changes and environment assignments that only set up the commands after
// them. The second word is empty when the command has no argument.
func commandHead(command string) (first, second string) {
	for _, seg := range commandSplit.Split(strings.TrimSpace(command), -1) {
		words := strings.Fields(seg)
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "cd", "export", "set", "source", ".", "pushd", "popd":
			continue
		}
		if len(words) >= 2 {
			return words[0], words[1]
		}
		return words[0], ""
	}
	return "", ""
}

// gitSubcommand names the git subcommand in a shell line, skipping git's
// global options and the arguments they take. It is empty when the line is not
// a git command or carries no subcommand.
func gitSubcommand(command string) string {
	first, _ := commandHead(command)
	if first != "git" {
		return ""
	}
	for _, seg := range commandSplit.Split(strings.TrimSpace(command), -1) {
		words := strings.Fields(seg)
		if len(words) == 0 || words[0] != "git" {
			continue
		}
		for i := 1; i < len(words); i++ {
			word := words[i]
			if strings.HasPrefix(word, "-") {
				switch word {
				case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env":
					i++
				}
				continue
			}
			return word
		}
		return ""
	}
	return ""
}

func commandKind(command string) string {
	if writePattern.MatchString(command) {
		return "run"
	}
	first, second := commandHead(command)
	if first == "git" && second == "grep" {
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

func summaryText(commands []string, active bool) string {
	return summaryTextWithTools(commands, 0, 0, active)
}

// summaryTextWithTools names a folded run: the shell commands sorted into
// FreeHand's kinds, the codemode scripts that ran beside them, and the other
// tools used in the same breath.
func summaryTextWithTools(commands []string, scripts, other int, active bool) string {
	counts := map[string]int{}
	for _, command := range commands {
		counts[commandKind(command)]++
	}
	counts["script"] += scripts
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

// mark paints a structural glyph: the thread recedes into the theme's border
// tone, while the prompt arrow keeps the accent. Trailing spaces stay
// unpainted so the frame is free of useless escapes.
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

func (u *uiState) markdown(first, rest, text string, width int) []string {
	return u.markdownBlock(first, rest, text, width, nil)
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
func (u *uiState) wrap(first, rest, text string, width int, dim bool) []string {
	if dim {
		text = u.theme.Fg("dim", text)
	}
	return u.wrapStyled(first, rest, text, width)
}

// wrapStyled is wrap for text that already carries ANSI styles. The existing
// wrapper counts cells and never cuts an escape sequence.
func (u *uiState) wrapStyled(first, rest, text string, width int) []string {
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
			out = append(out, u.mark(mark))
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
			out = append(out, u.mark(prefix)+segment)
		}
	}
	if len(out) == 0 {
		out = append(out, u.mark(rest))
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
func (u *uiState) markdownBlock(first, rest, text string, width int, prose func(string) string) []string {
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
		out = append(out, u.wrapStyled(head+pad, rest+pad+strings.Repeat(" ", hang), body, width)...)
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
			code := strings.Join(raw[start:i], "\n")
			if code != "" {
				for _, highlighted := range highlightCode(code, lang, u.theme) {
					emit(line, highlighted, 0)
				}
			}
			continue
		}
		if i+1 < len(raw) && isTableRow(line) && isTableSeparator(raw[i+1]) {
			tableStart := i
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
			table := u.markdownTable(mark+pad, rest+pad, header, aligns, rows, width)
			if len(table) == 0 {
				// Too narrow for borders: keep the rows rather than dropping them.
				for _, rawLine := range raw[tableStart : i+1] {
					out = append(out, u.wrapStyled(mark+pad, rest+pad, u.inline(rawLine), width)...)
				}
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
				out = append(out, u.mark(rest))
			}
			continue
		case headingLevel(trimmed) > 0:
			level := headingLevel(trimmed)
			body = strings.TrimSpace(trimmed[level:])
			body = u.inline(body)
			body = u.theme.Fg("mdHeading", body)
			// As PiG draws them: an H1 is underlined and bold, every deeper
			// heading only bold, all of it in the mdHeading colour.
			if level == 1 {
				body = u.theme.Underline(u.theme.Bold(body))
			} else {
				body = u.theme.Bold(body)
			}
		case isRule(trimmed):
			body = u.theme.Fg("mdHr", "---")
		case isBullet(trimmed):
			hang = len("- ")
			body = u.theme.Fg("mdListBullet", "- ") + prose(u.inline(trimmed[2:]))
		case isNumbered(trimmed):
			n, item := splitNumbered(trimmed)
			hang = len(n) + len(". ")
			body = u.theme.Fg("mdListBullet", n+". ") + prose(u.inline(item))
		case strings.HasPrefix(trimmed, ">"):
			quote := strings.TrimSpace(strings.TrimPrefix(trimmed, ">"))
			body = u.theme.Fg("mdQuoteBorder", "│ ") + u.theme.Fg("mdQuote", prose(u.inline(quote)))
		default:
			body = prose(u.inline(line))
		}
		emit(line, body, hang)
	}
	if len(out) == 0 {
		out = append(out, u.mark(rest))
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
// fits the available width.
func (u *uiState) markdownTable(first, rest string, header []string, aligns []int, rows [][]string, width int) []string {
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
				out[i] = u.inline(cells[i])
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
	}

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
	border := func(text string) string { return u.theme.Fg("mdCodeBlockBorder", text) }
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

	headerStyle := func(text string) string { return u.theme.Fg("mdHeading", text) }
	bodyStyle := func(text string) string { return text }
	out := []string{
		u.mark(first) + edge("╭", "┬", "╮"),
		u.mark(rest) + line(headerCells, headerStyle),
		u.mark(rest) + edge("├", "┼", "┤"),
	}
	for _, row := range bodyCells {
		out = append(out, u.mark(rest)+line(row, bodyStyle))
	}
	out = append(out, u.mark(rest)+edge("╰", "┴", "╯"))
	return out
}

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
// `code`, ~~strike~~ and [text](url). Links are shown as text and address, as
// FreeHand's terminal renderer does, instead of as an OSC 8 hyperlink.
func (u *uiState) inline(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if text[i] == '\\' && i+1 < len(text) {
			b.WriteByte(text[i+1])
			i += 2
			continue
		}
		if strings.HasPrefix(text[i:], "**") {
			if end := strings.Index(text[i+2:], "**"); end >= 0 {
				b.WriteString(u.theme.Bold(u.inline(text[i+2 : i+2+end])))
				i += 2 + end + 2
				continue
			}
		}
		if strings.HasPrefix(text[i:], "~~") {
			if end := strings.Index(text[i+2:], "~~"); end >= 0 {
				b.WriteString(u.theme.Strikethrough(u.inline(text[i+2 : i+2+end])))
				i += 2 + end + 2
				continue
			}
		}
		if text[i] == '`' {
			if end := strings.IndexByte(text[i+1:], '`'); end >= 0 {
				b.WriteString(u.theme.Fg("mdCode", text[i+1:i+1+end]))
				i += 1 + end + 1
				continue
			}
		}
		if (text[i] == '*' || text[i] == '_') && (i == 0 || !isWordByte(text[i-1])) {
			marker := text[i]
			if end := strings.IndexByte(text[i+1:], marker); end > 0 {
				b.WriteString(u.theme.Italic(u.inline(text[i+1 : i+1+end])))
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
						b.WriteString(u.theme.Underline(u.theme.Fg("mdLink", u.inline(label))))
						b.WriteString(" (")
						b.WriteString(u.theme.Fg("mdLinkUrl", url))
						b.WriteString(")")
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

func isWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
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
		render := u.streamUpdate(m)
		u.mu.Unlock()
		if render {
			u.touch()
		}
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
		id, name := stringValue(data["toolCallId"]), stringValue(data["toolName"])
		u.toolStart(id, name)
		if args := mapValue(data["args"]); args != nil {
			st := u.tools[id]
			st.Command = stringValue(args["command"])
			st.Cwd = stringValue(args["cwd"])
			if timeout, ok := numberValue(args["timeout_s"]); ok && timeout > 0 {
				st.Timeout, st.HasTimeout = timeout, true
			}
			u.tools[id] = st
		}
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
		result := mapValue(data["result"])
		output := ""
		if result != nil {
			output = messageText(uiMessage{Blocks: uiBlocks(result["content"])})
		}
		u.mu.Lock()
		u.toolEnd(stringValue(data["toolCallId"]), isError, duration, output)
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
}
