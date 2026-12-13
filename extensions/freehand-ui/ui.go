package freehandui

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
	sdktui "github.com/Pi-in-Go/PiG/extensions/sdk/tui"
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
	uiIndent     = " │    " // tool output, under the thread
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
	// Provisional marks a prompt the editor painted when Enter was pressed,
	// before the host reported the user message it actually sent.
	Provisional bool
	// Note is a harness note between turns, such as the model having edited
	// its own transcript. FreeHand draws these as a ◆ line, not as a prompt.
	Note string
	Done bool
	Took time.Duration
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
	mu sync.Mutex
	*thread
	*promptInput
	viewport

	ctx sdk.Context

	// The harness's running figures for the footer, as last published on the
	// event bus.
	cost              float64
	lastContextTokens *float64
	contextEst        *float64
	// nativePrompt is set while a native selector owns the editor slot; the
	// overlay draws nothing then, so the selector is visible.
	nativePrompt bool

	flash      string
	flashUntil time.Time
	spinStop   chan struct{}
	quit       bool
	closed     bool
	invalidate func()
	handle     *sdk.OverlayHandle
	unsubWidth func()
	unsubInput func()
	unsubTheme func()
	width      int
	// frame is the geometry and hit ranges of the last rendered body, for
	// mapping mouse events and prompt jumps back to transcript rows.
	frame      viewFrame
	dockTimer  *time.Timer
	wheelTimer *time.Timer
	wheelDelta int
	// liveDock reads the rows the host's input dock takes; nil until startUI.
	liveDock func() (int, error)
	mount    uint64
	note     string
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
	// cached is the rendered transcript, without the activity and flash rows
	// that change on their own. cacheRows is set only on the snapshot Render
	// works from, so tests and other callers see a fresh render.
}

// viewFrame records what the last body render drew: the transcript range on
// screen and the rows that belong to a user prompt or a folded run summary.
type viewFrame struct {
	total      int
	start      int
	bodyHeight int
	width      int
	maxScroll  int
	scroll     int
	users      []int
	summaries  []lineSpan
}

func newUIState() *uiState {
	// Until the host reports an editor, assume its one-row form: top border,
	// the input row, bottom border and footer.
	return &uiState{thread: &thread{tools: map[string]commandRun{}}, promptInput: &promptInput{}, viewport: viewport{dock: dock{rows: 4}}}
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
	if u.thread.setHideThinking(hide) {
		u.touch()
	}
	return true
}

// start opens the FreeHand-style full-screen transcript. It covers PiG's
// main transcript; the editor and the footer keep the rows below it, and the
// footer is replaced by the FreeHand one.
func (u *uiState) start(ctx sdk.Context) {
	if !ctx.HasUI() || ctx.Mode() != "tui" {
		return
	}
	u.ctx = ctx
	u.thread.setCwd(ctx.Cwd())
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
	u.thread.setTheme(ctx.UITheme())
	u.width = ctx.Width()
	u.height = ctx.Height()
	u.liveHeight = ctx.Height
	u.liveDock = ctx.DockHeight
	u.refreshLiveDock()
	u.thread.loadTranscript(transcriptPath(ctx))
	u.touch()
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
	// Enter, history and paste. Only the scroll keys are taken here. They are
	// raw terminal input rather than extension shortcuts: a shortcut on a
	// built-in key such as PageUp is reported as an extension conflict on
	// every startup.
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
			u.cycleDetail(true)
			return sdk.TerminalInputResult{Consume: true}
		case sdktui.MatchesKey(data, sdktui.Key.Ctrl("o")):
			u.cycleDetail(false)
			return sdk.TerminalInputResult{Consume: true}
		case sdktui.MatchesKey(data, sdktui.Key.Ctrl("t")):
			// Flip locally as well as letting PiG flip its setting: this
			// listener runs before the host keybinding, and the host has no
			// settings-changed event to redraw on.
			u.thread.toggleHideThinking()
			u.touch()
		}
		if u.scrollKey(data) {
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
		u.thread.setTheme(theme)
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
	go u.run()
}

func (u *uiState) run() {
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
	u.mu.Lock()
	nativePrompt := u.nativePrompt
	u.mu.Unlock()
	if nativePrompt {
		return nil
	}
	// The height is local SDK state, safe to read here. The dock needs a host
	// call, which renders must not make: the host waits for this frame.
	u.refreshLiveHeight()
	u.mu.Lock()
	ticket, out, cached := u.viewport.begin(width)
	u.mu.Unlock()
	if cached {
		return out
	}

	snap := u.snapshot()
	ticket.seed(&snap.cache)
	out = snap.renderBody(width, snap.height)

	u.mu.Lock()
	// The cache clamps the offset into the frame it just built: content can
	// shrink under the viewport (folding a command, a new layout).
	u.viewport.finish(ticket, snap.cache, width, out, snap.maxScroll)
	u.frame = snap.frame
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
	if !ok {
		return false
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.reportDockLocked(rows)
}

// setDockRows stores the host's dock height and invalidates the frame when it
// changed. A reported dock is authoritative: the local estimate from the
// editor text stops applying.
func (u *uiState) setDockRows(rows int) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.reportDockLocked(rows)
}

// reportDockLocked stores the host's dock height. Caller holds u.mu.
func (u *uiState) reportDockLocked(rows int) bool {
	return u.viewport.setDockRows(rows)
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
	return u.viewport.setHeight(h)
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
	// Act on the press, not the click that follows it: a summary click that
	// ran on both would walk two detail modes and land back where it started.
	if event.Type == sdk.MousePress {
		if event.Button == sdk.MouseButtonLeft {
			c.u.click(event.X, event.Y)
		}
		return sdk.RemoteComponentResult{}, nil
	}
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
	u.tail()
	u.mu.Unlock()
	u.touchGeometry()
}

func (u *uiState) touch() {
	u.mu.Lock()
	u.cache.invalidate(contentChanged)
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
	u.cache.invalidate(liveChanged)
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
	u.cache.invalidate(geometryChanged)
	f := u.invalidate
	u.mu.Unlock()
	if f != nil {
		f()
	}
}

func (u *uiState) setSize(ctx sdk.Context) {
	u.mu.Lock()
	u.width, u.height = ctx.Width(), ctx.Height()
	u.cache.invalidate(contentChanged)
	u.mu.Unlock()
}

// setNativePromptOpen steps the overlay out of the way while a native selector
// owns the editor slot: an empty frame paints nothing, so the selector is
// visible. The overlay handle's SetHidden leaves the last frame on screen.
func (u *uiState) setNativePromptOpen(open bool) {
	u.mu.Lock()
	u.nativePrompt = open
	u.mu.Unlock()
	u.touch()
}

// refreshEmptyPrompt renders an empty editor again. Restoring the editor slot
// puts the host's stock editor back, which has no "› " gutter or placeholder
// of its own; setting the same empty text asks this extension's component to
// draw the restored prompt. A draft is left alone: setting it would move the
// cursor to its end.
func (u *uiState) refreshEmptyPrompt(ctx sdk.Context) {
	// The selector's restore runs after ui_prompt_end, so give it a moment.
	time.AfterFunc(50*time.Millisecond, func() {
		text, err := ctx.GetEditorText()
		if err != nil || strings.TrimSpace(text) != "" {
			return
		}
		ctx.SetEditorText(text)
	})
}

// inputSubmitted paints a prompt the host has taken, before its user message
// exists. A prompt submitted while a run is busy is a steer or follow-up whose
// turn starts later, and one an extension sends is not the person typing, so
// neither is painted here.
func (u *uiState) inputSubmitted(text, source, behavior string) bool {
	if behavior != "" || (source != "interactive" && source != "rpc") {
		return false
	}
	if strings.TrimSpace(text) == "" {
		return false
	}
	u.thread.submittedPrompt(text)
	u.touch()
	return true
}

func (u *uiState) agentStart() {
	u.thread.startRun()
	u.mu.Lock()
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
	u.thread.endRun(took)
	u.mu.Lock()
	if u.spinStop != nil {
		close(u.spinStop)
		u.spinStop = nil
	}
	u.mu.Unlock()
	u.touch()
}

// spin advances the busy glyph while a request is in flight. It stops on its
// own if the request ends before the channel is closed, so a stale goroutine
// can never keep redrawing a quiet UI.
func (u *uiState) spin(stop chan struct{}) {
	ticker := time.NewTicker(uiClockTick)
	defer ticker.Stop()
	// The activity line moves on every tick; a running command's clock only
	// moves on the second. Rebuild the transcript for that second, not for
	// every shimmer frame.
	clock := time.NewTicker(time.Second)
	defer clock.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if !u.thread.runningNow() {
				return
			}
			u.touchLive()
		case <-clock.C:
			if !u.thread.runningNow() {
				return
			}
			if u.thread.commandRunning() {
				u.touch()
			}
		}
	}
}

// flashLines show the confirmation of a key that changed the view for a
// couple of seconds, like FreeHand's flash, so a toggle with nothing to expand
// in sight still answers.
func (u *uiState) flashLines(width int) []string {
	if u.flash == "" || !time.Now().Before(u.flashUntil) {
		return nil
	}
	return []string{u.md().mark(uiPipe) + u.theme.Fg("dim", truncateLine(u.flash, max(1, width-sdktui.VisibleWidth(uiPipe))))}
}

func (u *uiState) setMeter(seconds time.Duration) {
	u.thread.setMeter(seconds)
	u.touchLive()
}

func (u *uiState) touchLocked() {
	u.cache.invalidate(contentChanged)
	if u.invalidate != nil {
		f := u.invalidate
		go f()
	}
}

// touchGeometryLocked is touchGeometry for a caller that holds u.mu.
func (u *uiState) touchGeometryLocked() {
	u.cache.invalidate(geometryChanged)
	if u.invalidate != nil {
		f := u.invalidate
		go f()
	}
}

// scrollKey handles the viewport's own keys: the prompt jumps, PageUp and
// PageDown. The host editor keeps every other key.
func (u *uiState) scrollKey(data string) bool {
	switch {
	case sdktui.MatchesKey(data, sdktui.Key.Alt("up")):
		return u.jumpPrompt(-1)
	case sdktui.MatchesKey(data, sdktui.Key.Alt("down")):
		return u.jumpPrompt(1)
	case sdktui.MatchesKey(data, sdktui.Key.Alt("end")):
		return u.jumpPrompt(0)
	case sdktui.MatchesKey(data, sdktui.Key.PageUp):
		u.mu.Lock()
		u.scrollUp(10)
		u.touchGeometryLocked()
		u.mu.Unlock()
		return true
	case sdktui.MatchesKey(data, sdktui.Key.PageDown):
		u.mu.Lock()
		u.scrollDown(10)
		u.touchGeometryLocked()
		u.mu.Unlock()
		return true
	}
	return false
}

// ---------- input ----------

// moveCursorVertical keeps the old call shape for tests and the input loop;
// the input module itself takes the width it needs for wrapping.
func (u *uiState) moveCursorVertical(delta int) {
	u.promptInput.moveCursorVertical(delta, u.width)
}

func (u *uiState) handleInput(data string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	// Bracketed paste: insert its body as one edit.
	if strings.HasPrefix(data, "\x1b[200~") && strings.HasSuffix(data, "\x1b[201~") {
		text := strings.TrimSuffix(strings.TrimPrefix(data, "\x1b[200~"), "\x1b[201~")
		u.insert(strings.ReplaceAll(text, "\r\n", "\n"))
		u.scroll = 0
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
				u.scroll = 0
				u.touchLocked()
				return false
			}
		}
	}
	switch {
	case sdktui.MatchesKey(data, sdktui.Key.PageUp):
		u.applyScrollLocked(10)
		return false
	case sdktui.MatchesKey(data, sdktui.Key.PageDown):
		u.applyScrollLocked(-10)
		return false
	case sdktui.MatchesKey(data, sdktui.Key.Escape), sdktui.MatchesKey(data, sdktui.Key.Ctrl("c")):
		// While a request is in flight, both keys stop it instead of
		// editing the prompt or arming the quit.
		if u.thread.runningNow() && len(u.input) == 0 {
			u.ctx.Abort()
			u.note = "stopped"
			u.touchLocked()
			return false
		}
		if sdktui.MatchesKey(data, sdktui.Key.Escape) && u.thread.runningNow() {
			u.ctx.Abort()
			u.note = "stopped"
			u.touchLocked()
			return false
		}
	}
	action, handled := u.promptInput.handleKey(data, u.width)
	if !handled {
		u.touchLocked()
		return false
	}
	u.scroll = 0
	switch action {
	case inputSubmit:
		u.submitLocked()
		if u.quit {
			return true
		}
	case inputAbort:
		u.ctx.Abort()
		u.note = "stopped"
	case inputQuit:
		u.quit = true
		return true
	case inputQuitArm:
		u.note = "press ctrl+c again to quit"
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

func (u *uiState) submitLocked() {
	text, ok := u.promptInput.take()
	if !ok {
		u.scroll = 0
		u.note = ""
		return
	}
	u.scroll, u.note = 0, ""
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

// ---------- rendering ----------

// snapshot copies the state Render needs, so a long render never holds the
// mutex the input handler needs. PiG closes a focused component whose input
// queue fills, and the queue fills when a long render blocks that handler.
func (u *uiState) snapshot() *uiState {
	u.mu.Lock()
	c := &uiState{
		thread:      u.thread.snapshot(),
		promptInput: u.promptInput.snapshot(),
		note:        u.note,
		flash:       u.flash,
		flashUntil:  u.flashUntil,
		width:       u.width,
		viewport:    u.viewport,
	}
	u.mu.Unlock()
	return c
}

// measureDock updates the rows PiG's dock draws below the overlay: the
// editor's top border, its visible content rows, its bottom border and the
// footer. The editor wraps its text itself, so read it and lay it out the way
// the editor does instead of guessing a fixed height.
func (u *uiState) measureDock(width int) bool {
	u.mu.Lock()
	height, fromHost := u.height, u.dock.fromHost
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
	rows := u.dock.measure(text, width, height)
	u.mu.Lock()
	defer u.mu.Unlock()
	_, changed := u.dock.estimate(rows)
	if changed {
		u.cache.invalidate(geometryChanged)
	}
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

// growDockForPaste raises the dock for a paste before the host editor sees it.
// The later measurement lowers it again if the block replaced existing text.
func (u *uiState) growDockForPaste(data string) {
	u.mu.Lock()
	fromHost := u.dock.fromHost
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
	_, grew := u.dock.grow(rows)
	if grew {
		u.cache.invalidate(geometryChanged)
	}
	u.mu.Unlock()
	if grew {
		u.touchGeometry()
	}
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
	bodyHeight := height - u.dock.rows
	if bodyHeight < 1 {
		bodyHeight = 1
	}
	// While the thread overflows, the last column holds the scrollbar and the
	// one before it stays blank, so lay the transcript out without either:
	// drawing it at the full width and then painting the track over it hid the
	// last character of every wrapped line. maxScroll from the previous frame
	// picks the width on all but the frame where overflow starts or stops.
	contentWidth := width
	if u.maxScroll > 0 && width >= 10 {
		contentWidth = width - scrollbarColumns
	}
	lines := u.conversationLines(contentWidth)
	if contentWidth == width && len(lines) > bodyHeight && width >= 10 {
		contentWidth = width - scrollbarColumns
		lines = u.conversationLines(contentWidth)
	} else if contentWidth != width && len(lines) <= bodyHeight {
		contentWidth = width
		lines = u.conversationLines(contentWidth)
	}
	scroll := u.scroll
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
	u.frame = viewFrame{
		total:      len(lines),
		start:      start,
		bodyHeight: bodyHeight,
		width:      width,
		maxScroll:  maxScroll,
		scroll:     scroll,
		users:      u.userRows,
		summaries:  u.summarySpans,
	}
	if maxScroll > 0 && width >= 10 {
		body = u.scrollbar(body, width, bodyHeight, maxScroll, scroll)
	}
	return body
}

// scrollbarColumns is the room the scrollbar needs: one blank column beside
// the text, then the track itself.
const scrollbarColumns = 2

// scrollbar paints a one-column track and thumb in the body's last column,
// leaving the column beside it blank. renderBody lays the transcript out two
// columns narrower while the track is shown, so neither touches text.
func (u *uiState) scrollbar(body []string, width, bodyHeight, maxScroll, scroll int) []string {
	thumb, top := scrollbarThumb(bodyHeight, maxScroll, scroll)
	track := u.theme.Fg("borderMuted", "│")
	thumbs := u.theme.Fg("dim", "┃")
	content := width - 2
	for i := range body {
		glyph := track
		if i >= top && i < top+thumb {
			glyph = thumbs
		}
		body[i] = padVisible(truncateLine(body[i], content), content) + " " + glyph
	}
	return body
}

// scrollbarThumb returns the thumb's height and its first row. scroll counts
// from the live tail, so row 0 of the thumb is the oldest line.
func scrollbarThumb(bodyHeight, maxScroll, scroll int) (height, top int) {
	total := maxScroll + bodyHeight
	if total <= 0 || bodyHeight <= 0 {
		return 0, 0
	}
	height = bodyHeight * bodyHeight / total
	if height < 1 {
		height = 1
	}
	if height > bodyHeight {
		height = bodyHeight
	}
	travel := bodyHeight - height
	if travel <= 0 || maxScroll <= 0 {
		return height, 0
	}
	top = (maxScroll - scroll) * travel / maxScroll
	return height, top
}

// scrollbarScroll maps a click at row y on the scrollbar to a scroll offset,
// putting the thumb's centre at the click and clamping at both ends.
func scrollbarScroll(f viewFrame, y int) int {
	height, _ := scrollbarThumb(f.bodyHeight, f.maxScroll, f.scroll)
	travel := f.bodyHeight - height
	if travel <= 0 || f.maxScroll <= 0 {
		return 0
	}
	top := y - height/2
	if top < 0 {
		top = 0
	}
	if top > travel {
		top = travel
	}
	return f.maxScroll - top*f.maxScroll/travel
}

// click handles a left press inside the overlay. A press on the scrollbar
// moves the view; a press on a folded run summary walks the detail modes
// without leaving the reader's place in the thread.
func (u *uiState) click(x, y int) bool {
	u.mu.Lock()
	f := u.frame
	if f.total == 0 || f.bodyHeight <= 0 || y < 0 || y >= f.bodyHeight || x < 0 || x >= f.width {
		u.mu.Unlock()
		return false
	}
	if f.maxScroll > 0 && x >= f.width-1 && f.width >= 10 {
		u.scroll = scrollbarScroll(f, y)
		u.touchGeometryLocked()
		u.mu.Unlock()
		return true
	}
	line := f.start + y
	onSummary := false
	for _, span := range f.summaries {
		if line >= span.start && line < span.end {
			onSummary = true
			break
		}
	}
	u.mu.Unlock()
	if onSummary {
		u.cycleDetailAt(false, true)
		return true
	}
	return false
}

// jumpPrompt moves the view to a user prompt: the previous one, the next one,
// or the last one. scroll counts from the tail, so a prompt at row r is the
// top of the view when scroll is total-bodyHeight-r.
func (u *uiState) jumpPrompt(direction int) bool {
	u.mu.Lock()
	f := u.frame
	if f.maxScroll <= 0 || len(f.users) == 0 {
		u.mu.Unlock()
		return false
	}
	top := f.start
	target := -1
	switch direction {
	case -1:
		for i := len(f.users) - 1; i >= 0; i-- {
			if f.users[i] < top {
				target = f.users[i]
				break
			}
		}
	case 1:
		for _, row := range f.users {
			if row > top {
				target = row
				break
			}
		}
	default:
		target = f.users[len(f.users)-1]
	}
	if target < 0 {
		u.mu.Unlock()
		return false
	}
	u.scroll = max(0, min(f.maxScroll, f.total-f.bodyHeight-target))
	u.touchGeometryLocked()
	u.mu.Unlock()
	return true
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

// uiInputRow is one visual row of the editor: the rune range it shows. A hard
// line break is not part of any row.
type uiInputRow struct {
	start, end int
}

// transcriptLines draws the turns, notes and receipts. Its result is cached
// on the Render snapshot: the rows do not change when only the dock height or
// the scroll offset moves.
func (u *uiState) transcriptLines(width int) []string {
	if u.cache.cacheRows && u.cache.rows.lines != nil && u.cache.rows.gen == u.cache.gen && u.cache.rows.w == width {
		return append([]string(nil), u.cache.rows.lines...)
	}
	lines := u.thread.transcriptLines(width)
	if u.cache.cacheRows {
		u.cache.storeRows(rowsState{lines: lines, gen: u.cache.gen, w: width})
	}
	return lines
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

var editedTranscriptRe = regexp.MustCompile(`^loaded your edited transcript \(([^)]*)\)\.?$`)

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
	u.cycleDetailAt(back, false)
}

// cycleDetailAt is cycleDetail for a caller that wants the view to stay where
// it is, as a click on a run summary does. Folding shrinks the content under
// the offset, so the next frame clamps it into the thread.
func (u *uiState) cycleDetailAt(back, keepScroll bool) {
	flash, folded := u.thread.cycleDetail(back)
	u.mu.Lock()
	if folded && !keepScroll {
		u.scroll = 0
	}
	u.flash = flash
	u.flashUntil = time.Now().Add(2 * time.Second)
	u.touchLocked()
	u.mu.Unlock()
	time.AfterFunc(2*time.Second, u.touchLive)
}

func osReadFile(path string) ([]byte, error)     { return os.ReadFile(path) }
func jsonUnmarshal(data string, value any) error { return json.Unmarshal([]byte(data), value) }

// ---------- events ----------

func registerUIEvents(e *sdk.Extension, host *uiHost) {
	e.OnEvent(sdk.EventMessageStart, func(ctx sdk.Context, data map[string]any) (any, error) {
		u := host.get()
		if u == nil {
			return nil, nil
		}
		if m, ok := uiMessageFromData(data["message"]); ok {
			u.applyStreamStart(m)
		}
		return nil, nil
	})
	e.OnEvent(sdk.EventMessageUpdate, func(ctx sdk.Context, data map[string]any) (any, error) {
		u := host.get()
		if u == nil {
			return nil, nil
		}
		m, ok := uiMessageFromData(data["message"])
		if !ok {
			return nil, nil
		}
		u.applyStreamUpdate(m)
		return nil, nil
	})
	e.OnEvent(sdk.EventMessageEnd, func(ctx sdk.Context, data map[string]any) (any, error) {
		u := host.get()
		if u == nil {
			return nil, nil
		}
		m, ok := uiMessageFromData(data["message"])
		if !ok {
			return nil, nil
		}
		u.applyStreamEnd(m)
		return nil, nil
	})
	e.OnEvent(sdk.EventToolExecutionStart, func(ctx sdk.Context, data map[string]any) (any, error) {
		u := host.get()
		if u == nil {
			return nil, nil
		}
		id, name := stringValue(data["toolCallId"]), stringValue(data["toolName"])
		args := mapValue(data["args"])
		command := stringValue(args["command"])
		cwd := stringValue(args["cwd"])
		timeout, hasTimeout := numberValue(args["timeout_s"])
		if !hasTimeout || timeout <= 0 {
			hasTimeout = false
		}
		u.applyToolStart(id, name, command, cwd, timeout, hasTimeout)
		return nil, nil
	})
	e.OnEvent(sdk.EventToolExecutionUpdate, func(ctx sdk.Context, data map[string]any) (any, error) {
		u := host.get()
		if u == nil {
			return nil, nil
		}
		output := ""
		if result := mapValue(data["partialResult"]); result != nil {
			output = messageText(uiMessage{Blocks: uiBlocks(result["content"])})
		}
		u.applyToolUpdate(stringValue(data["toolCallId"]), output)
		return nil, nil
	})
	e.OnEvent(sdk.EventToolExecutionEnd, func(ctx sdk.Context, data map[string]any) (any, error) {
		u := host.get()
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
		u.applyToolEnd(stringValue(data["toolCallId"]), isError, duration, output)
		return nil, nil
	})
	e.OnEvent(sdk.EventAgentStart, func(ctx sdk.Context, _ map[string]any) (any, error) {
		u := host.get()
		if u == nil {
			return nil, nil
		}
		u.agentStart()
		return nil, nil
	})
	e.OnEvent(sdk.EventAgentEnd, func(ctx sdk.Context, _ map[string]any) (any, error) {
		u := host.get()
		if u == nil {
			return nil, nil
		}
		u.agentEnd(0)
		return nil, nil
	})
	e.OnEvent(sdk.EventAgentSettled, func(ctx sdk.Context, _ map[string]any) (any, error) {
		if u := host.get(); u != nil {
			u.touch()
		}
		return nil, nil
	})
	e.OnEvent(sdk.EventTurnEnd, func(ctx sdk.Context, _ map[string]any) (any, error) {
		u := host.get()
		if u == nil {
			return nil, nil
		}
		u.touch()
		return nil, nil
	})
}

// Each host event is applied by one method here, which also decides how much of
// the frame it invalidates. The handlers in registerUIEvents only call these.
func (u *uiState) applyStreamStart(m uiMessage) {
	u.streamStart(m)
	u.touch()
}

func (u *uiState) applyStreamUpdate(m uiMessage) {
	if u.streamUpdate(m) {
		u.touch()
	}
}

func (u *uiState) applyStreamEnd(m uiMessage) {
	u.streamEnd(m)
	u.touch()
}

func (u *uiState) applyToolStart(id, name, command, cwd string, timeout float64, hasTimeout bool) {
	u.toolStart(id, name, command, cwd, timeout, hasTimeout)
	u.touch()
}

func (u *uiState) applyToolUpdate(id, output string) {
	u.toolUpdate(id, output)
	u.touch()
}

func (u *uiState) applyToolEnd(id string, isError bool, duration time.Duration, output string) {
	u.toolEnd(id, isError, duration, output)
	u.touch()
}

func (u *uiState) applyNote(text string) {
	u.addNote(text)
	u.touch()
}

// applyScrollLocked moves the view by n lines (negative is down) and redraws.
// Caller holds u.mu.
func (u *uiState) applyScrollLocked(n int) {
	if n > 0 {
		u.scrollUp(n)
	} else {
		u.scrollDown(-n)
	}
	u.touchLocked()
}
