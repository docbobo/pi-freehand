package freehandui

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
	sdktui "github.com/Pi-in-Go/PiG/extensions/sdk/tui"
)

func TestExitDumpRendersTheWholeThread(t *testing.T) {
	u := newUIState()
	u.width = 60
	u.scroll = 20
	u.turns = []uiTurn{
		{HasUser: true, Prompt: "the first prompt", Done: true, Took: time.Second},
		{HasUser: true, Prompt: "the last prompt", Done: true, Took: time.Second},
	}
	var out bytes.Buffer
	if err := u.writeExitDump(&out, true); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out.String(), "\x1b[3J\x1b[H\x1b[2J") {
		t.Fatalf("replacing exit dump did not clear the host transcript: %q", out.String())
	}
	got := stripANSI(out.String())
	for _, want := range []string{"the first prompt", "the last prompt"} {
		if !strings.Contains(got, want) {
			t.Errorf("exit dump lost %q:\n%s", want, got)
		}
	}
	for _, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
		if width := sdktui.VisibleWidth(line); width > 60 {
			t.Errorf("exit dump line is %d cells wide, want at most 60: %q", width, line)
		}
	}
}

func TestExitDumpWithoutReplacementKeepsTheScreen(t *testing.T) {
	u := newUIState()
	u.width = 60
	u.turns = []uiTurn{{HasUser: true, Prompt: "kept prompt", Done: true, Took: time.Second}}
	var out bytes.Buffer
	if err := u.writeExitDump(&out, false); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(out.String(), "\x1b[3J") {
		t.Fatalf("an exit dump that should not replace the transcript cleared it: %q", out.String())
	}
	if !strings.Contains(stripANSI(out.String()), "kept prompt") {
		t.Fatalf("exit dump lost the thread: %q", out.String())
	}
}

func TestScrollingReachesEarlierLines(t *testing.T) {
	u := newUIState()
	for i := 0; i < 30; i++ {
		u.turns = append(u.turns, uiTurn{HasUser: true, Prompt: "turn " + itoa(i), Done: true})
	}
	bottom := strings.Join(u.render(80, 10), "\n")
	if !strings.Contains(bottom, "turn 29") || strings.Contains(bottom, "turn 20") {
		t.Fatalf("bottom viewport did not show the latest turn:\n%s", bottom)
	}
	u.scrollUp(21)
	older := strings.Join(u.render(80, 10), "\n")
	if strings.Contains(older, "turn 29") || !strings.Contains(older, "turn 23") {
		t.Fatalf("scrolled viewport did not show an earlier turn:\n%s", older)
	}
}

func TestOverlayBodyLeavesHostDockRows(t *testing.T) {
	u := newUIState()
	u.height = 20
	// Default dock: the editor's top border, one content row, its bottom
	// border and the footer.
	if got := len(u.renderBody(80, 20)); got != 16 {
		t.Fatalf("overlay body rows = %d, want 16: the host dock owns the last 4", got)
	}
	u.dock.rows = 6 // a three-line prompt: two more content rows
	if got := len(u.renderBody(80, 20)); got != 14 {
		t.Fatalf("overlay body rows = %d, want 14", got)
	}
}

func TestScrollClampsWhenContentShrinks(t *testing.T) {
	u := newUIState()
	u.mount = 1
	u.width, u.height = 80, 20
	u.turns = []uiTurn{{
		HasUser:  true,
		Messages: []uiMessage{{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: strings.Repeat("line\n", 100)}}}},
	}}
	c := &overlayComponent{u: u, mount: 1}
	u.scroll = 500 // the expanded transcript was scrolled far up
	first := c.Render(80)
	if u.scroll >= 500 {
		t.Fatalf("scroll stayed outside the shorter transcript: %d", u.scroll)
	}
	// The old bug: the stored offset stayed out of range, so scrolling down
	// drew the same clamped frame and the view appeared frozen.
	u.scrollDown(1)
	second := c.Render(80)
	if slices.Equal(first, second) {
		t.Fatal("scrolling after the transcript shrank did not redraw")
	}
}

func TestThemeTokensExistInTheme(t *testing.T) {
	data, err := os.ReadFile(rigPath(t, ".pig", "themes", "freehand.json"))
	if err != nil {
		t.Fatalf("reading the rig theme: %v", err)
	}
	var theme struct {
		Colors map[string]string `json:"colors"`
	}
	if err := json.Unmarshal(data, &theme); err != nil {
		t.Fatalf("parsing the rig theme: %v", err)
	}
	if len(theme.Colors) == 0 {
		t.Fatal("the rig theme has no colors")
	}
	token := regexp.MustCompile(`\.(?:Fg|Bg)\("([^"]+)"`)
	for _, name := range []string{"ui.go", "footer.go"} {
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		for _, match := range token.FindAllStringSubmatch(string(source), -1) {
			if _, ok := theme.Colors[match[1]]; !ok {
				t.Errorf("%s uses theme token %q, which the theme does not define", name, match[1])
			}
		}
	}
}

func TestQueueFullErrorIsRetried(t *testing.T) {
	if !retriableOverlayError(errors.New("ui_error: focused input queue is full")) {
		t.Fatal("a full overlay queue was not retried")
	}
	if retriableOverlayError(errors.New("overlay is not mounted")) {
		t.Fatal("an unrelated overlay error was retried")
	}
}

func TestWheelBurstAccumulatesBeforeScrolling(t *testing.T) {
	u := newUIState()
	u.mount = 1
	c := &overlayComponent{u: u, mount: 1}
	c.HandleMouse(sdk.MouseEvent{Type: sdk.MouseWheel, WheelDelta: -3})
	c.HandleMouse(sdk.MouseEvent{Type: sdk.MouseWheel, WheelDelta: -2})
	if u.scroll != 0 {
		t.Fatalf("wheel moved the transcript before the burst settled: scroll=%d", u.scroll)
	}
	u.mu.Lock()
	if u.wheelTimer != nil {
		u.wheelTimer.Stop()
		u.wheelTimer = nil
	}
	u.mu.Unlock()
	u.flushWheel()
	if u.scroll != 5 {
		t.Fatalf("wheel burst scroll=%d, want 5", u.scroll)
	}

	c.HandleMouse(sdk.MouseEvent{Type: sdk.MouseWheel, WheelDelta: 2})
	u.mu.Lock()
	if u.wheelTimer != nil {
		u.wheelTimer.Stop()
		u.wheelTimer = nil
	}
	u.mu.Unlock()
	u.flushWheel()
	if u.scroll != 3 {
		t.Fatalf("wheel down scroll=%d, want 3", u.scroll)
	}
}

// A tree navigation returns to the live tail; the overlay itself stays up,
// so there is no resume or unhide to exercise.

func TestNavigationReturnsToTheTail(t *testing.T) {
	u := newUIState()
	u.scroll = 7
	u.scrollToTail()
	if u.scroll != 0 {
		t.Fatalf("navigation kept scroll=%d", u.scroll)
	}
}

func TestRenderFollowsHeightOnlyResize(t *testing.T) {
	u := newUIState()
	u.mount = 1
	u.width, u.height = 80, 20
	u.turns = []uiTurn{{
		HasUser:  true,
		Messages: []uiMessage{{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: strings.Repeat("line\n", 100)}}}},
	}}
	host := 20
	u.liveHeight = func() int { return host }
	c := &overlayComponent{u: u, mount: 1}
	if got := len(c.Render(80)); got != 20-u.dock.rows {
		t.Fatalf("tall frame = %d rows, want %d", got, 20-u.dock.rows)
	}
	host = 10
	if got := len(c.Render(80)); got != 10-u.dock.rows {
		t.Fatalf("after shrinking height the frame = %d rows, want %d", got, 10-u.dock.rows)
	}
}

func TestHeightOfSurvivesStaleContext(t *testing.T) {
	if got := heightOf(func() int { panic("sdk: stale session") }); got != 0 {
		t.Fatalf("stale height read = %d, want 0", got)
	}
	if got := heightOf(func() int { return 31 }); got != 31 {
		t.Fatalf("height read = %d, want 31", got)
	}
}

func TestSetLiveHeightInvalidatesFrame(t *testing.T) {
	u := newUIState()
	u.height, u.cache.geom = 20, 7
	if u.setLiveHeight(20) {
		t.Fatal("same height reported a change")
	}
	if u.cache.geom != 7 {
		t.Fatalf("same height bumped geomGen to %d", u.cache.geom)
	}
	if !u.setLiveHeight(12) {
		t.Fatal("a new height was not reported")
	}
	if u.height != 12 || u.cache.geom != 8 {
		t.Fatalf("after resize height=%d geomGen=%d, want 12 and 8", u.height, u.cache.geom)
	}
}

// stepSize runs one watcher poll whose height reader reports h, or panics when
// the context is stale.

func TestSizeStepFollowsHeightChange(t *testing.T) {
	u := newUIState()
	u.height = 20
	touched := 0
	u.invalidate = func() { touched++ }
	if !stepSize(u, 20) {
		t.Fatal("watcher stopped while the UI was open")
	}
	if touched != 0 || u.height != 20 {
		t.Fatalf("same height: touched=%d height=%d, want 0 and 20", touched, u.height)
	}
	if !stepSize(u, 12) {
		t.Fatal("watcher stopped after a resize")
	}
	if u.height != 12 || touched != 1 {
		t.Fatalf("after resize height=%d touched=%d, want 12 and 1", u.height, touched)
	}
}

func TestSizeStepIgnoresUnknownHeight(t *testing.T) {
	u := newUIState()
	u.height = 20
	touched := 0
	u.invalidate = func() { touched++ }
	if !stepSize(u, 0) {
		t.Fatal("watcher stopped on an unknown height")
	}
	if u.height != 20 || touched != 0 {
		t.Fatalf("unknown height: height=%d touched=%d, want 20 and 0", u.height, touched)
	}
	if !stepSize(u, -3) {
		t.Fatal("watcher stopped on a negative height")
	}
	if u.height != 20 {
		t.Fatalf("negative height stored: %d", u.height)
	}
	// One row is a legal terminal; only zero and below mean "not reported".
	if !stepSize(u, 1) {
		t.Fatal("watcher stopped on a one-row terminal")
	}
	if u.height != 1 || touched != 1 {
		t.Fatalf("one-row height: height=%d touched=%d, want 1 and 1", u.height, touched)
	}
}

func TestSizeStepStopsWhenClosed(t *testing.T) {
	u := newUIState()
	u.quit = true
	if stepSize(u, 20) {
		t.Fatal("watcher kept polling after quit")
	}
	u = newUIState()
	if u.sizeStep() {
		t.Fatal("watcher kept polling with no height reader")
	}
}

// The watcher runs off the render path, so nothing else would notice it
// looping forever. One poll after quit must end it.

func TestWatchSizeStopsOnQuit(t *testing.T) {
	u := newUIState()
	u.quit = true
	done := make(chan struct{})
	go func() {
		u.watchSize()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("watchSize kept polling after quit")
	}
}

// A host that has not reported a height leaves the overlay at its last size,
// and a one-row terminal is still a real size.

func TestRenderIgnoresUnreportedHeight(t *testing.T) {
	u := newUIState()
	u.mount = 1
	u.width, u.height = 80, 20
	u.turns = []uiTurn{{
		HasUser:  true,
		Messages: []uiMessage{{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: strings.Repeat("line\n", 100)}}}},
	}}
	c := &overlayComponent{u: u, mount: 1}
	u.liveHeight = func() int { return 0 }
	if got := len(c.Render(80)); got != 20-u.dock.rows {
		t.Fatalf("unreported height rendered %d rows, want %d", got, 20-u.dock.rows)
	}
	u.liveHeight = func() int { return 1 }
	if got := len(c.Render(80)); got != 1 {
		t.Fatalf("one-row terminal rendered %d rows, want 1", got)
	}
}

// The frame cache keys on the generation, so a transcript that changed under
// the same size must draw the new content.

func TestRenderRebuildsWhenTranscriptChanges(t *testing.T) {
	u := newUIState()
	u.mount = 1
	u.width, u.height = 80, 20
	u.turns = []uiTurn{{
		HasUser:  true,
		Messages: []uiMessage{{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: "first answer"}}}},
	}}
	c := &overlayComponent{u: u, mount: 1}
	first := c.Render(80)
	u.turns[0].Messages[0].Blocks[0].Text = "second answer"
	u.touch()
	second := c.Render(80)
	if slices.Equal(first, second) {
		t.Fatal("a changed transcript drew the cached frame")
	}
	if joined := strings.Join(second, "\n"); !strings.Contains(joined, "second answer") {
		t.Fatalf("new text missing from the frame:\n%s", joined)
	}
}

// A host that reports its dock sets the frame height exactly, and its report
// outranks the local estimate from the editor text.

func TestRenderDoesNotCallTheHost(t *testing.T) {
	u := newUIState()
	u.mount = 1
	u.width, u.height = 80, 20
	u.liveDock = func() (int, error) {
		panic("host call from Render")
	}
	c := &overlayComponent{u: u, mount: 1}
	c.Render(80)
}

func stepSize(u *uiState, h int) bool {
	u.liveHeight = func() int { return h }
	return u.sizeStep()
}
