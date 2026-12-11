package freehand

import (
	"sync"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

// workingLine is the FreeHand-style line shown above the editor while a run
// is going: the host's braille spinner, then Thinking… or Working…, the
// elapsed time, an estimate of the streamed output tokens, and the interrupt
// hint. It is a widget, so it sits where FreeHand's loader sits, and it is
// redrawn on a 500 ms tick so the spinner moves.
const workingKey = "freehand-working"

var workingFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

type workingLine struct {
	mu      sync.Mutex
	running bool
	began   time.Time
	chars   int
	tools   int
	frame   int
	stop    chan struct{}
}

func newWorkingLine() *workingLine { return &workingLine{} }

// start begins a run: reset the counters, draw the first frame, and animate.
func (w *workingLine) start(ctx sdk.Context) {
	w.mu.Lock()
	if w.stop != nil {
		close(w.stop)
	}
	w.running = true
	w.began = time.Now()
	w.chars = 0
	w.tools = 0
	w.frame = 0
	stop := make(chan struct{})
	w.stop = stop
	w.mu.Unlock()
	w.draw(ctx)
	go w.animate(ctx, stop)
}

// finish ends the run and clears the widget.
func (w *workingLine) finish(ctx sdk.Context) {
	w.mu.Lock()
	w.running = false
	if w.stop != nil {
		close(w.stop)
		w.stop = nil
	}
	w.mu.Unlock()
	_ = ctx.SetWidget(workingKey, []string{})
}

// delta counts streamed characters; the token figure is an estimate, as the
// providers that send usage do so only with the finished message.
func (w *workingLine) delta(data map[string]any) {
	event, _ := data["assistantMessageEvent"].(map[string]any)
	if event == nil {
		return
	}
	kind := stringValue(event["type"])
	if kind != "text_delta" && kind != "thinking_delta" && kind != "toolcall_delta" {
		return
	}
	n := len(stringValue(event["delta"]))
	w.mu.Lock()
	w.chars += n
	w.mu.Unlock()
}

func (w *workingLine) toolStart() {
	w.mu.Lock()
	w.tools++
	w.mu.Unlock()
}

func (w *workingLine) toolEnd() {
	w.mu.Lock()
	if w.tools > 0 {
		w.tools--
	}
	w.mu.Unlock()
}

func (w *workingLine) animate(ctx sdk.Context, stop chan struct{}) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			w.mu.Lock()
			w.frame++
			w.mu.Unlock()
			w.draw(ctx)
		}
	}
}

func (w *workingLine) draw(ctx sdk.Context) {
	w.mu.Lock()
	if !w.running {
		w.mu.Unlock()
		return
	}
	frame := workingFrames[w.frame%len(workingFrames)]
	label := "Thinking…"
	if w.tools > 0 {
		label = "Working…"
	}
	elapsed := time.Since(w.began)
	tokens := w.chars / 4
	w.mu.Unlock()

	theme := ctx.UITheme()
	line := theme.Fg("accent", frame) + " " + label +
		theme.Fg("dim", "  "+workingElapsed(elapsed)+" · ↓ "+itoa(tokens)+" tokens · esc to interrupt")
	// The widget is padded horizontally like a transcript row, so the rows
	// carry no leading space of their own; the tree blocks have the same pad.
	_ = ctx.SetWidget(workingKey, []string{theme.Fg("dim", "┆"), line})
}

func workingElapsed(d time.Duration) string {
	seconds := max(0, int(d.Seconds()))
	if seconds < 60 {
		return itoa(seconds) + "s"
	}
	minutes, seconds := seconds/60, seconds%60
	if minutes < 60 {
		return itoa(minutes) + "m " + itoa(seconds) + "s"
	}
	hours, minutes := minutes/60, minutes%60
	return itoa(hours) + "h " + itoa(minutes) + "m"
}
