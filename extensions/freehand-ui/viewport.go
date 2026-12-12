package freehandui

// viewport is the part of the overlay that places the transcript: the terminal
// height, the dock rows below it, the scroll offset and the frame cache. uiState
// embeds it, so the overlay reads and writes these fields where it always has;
// the scroll methods and the frame cache's bookkeeping live here.
type viewport struct {
	cache     frameCache
	dock      dock
	height    int
	scroll    int
	maxScroll int
}

func (v *viewport) scrollUp(n int) {
	v.scroll += n
}

func (v *viewport) scrollDown(n int) {
	v.scroll = max(0, v.scroll-n)
}

// begin starts a render: the cached frame when it still matches, or a ticket
// the caller fills in with finish. It is called under the overlay's lock.
func (v *viewport) begin(width int) (renderTicket, []string, bool) {
	return v.cache.begin(width, v.height, v.scroll)
}

// finish stores what a render drew and clamps the scroll into it.
func (v *viewport) finish(t renderTicket, drawn frameCache, width int, out []string, maxScroll int) {
	v.scroll = v.cache.finish(t, drawn, width, v.height, v.scroll, out, maxScroll)
}

// setHeight stores the terminal height. It reports whether the height changed.
func (v *viewport) setHeight(h int) bool {
	if v.height == h {
		return false
	}
	v.height = h
	v.cache.invalidate(geometryChanged)
	return true
}

// setDockRows stores the host's dock height. It reports whether it changed.
func (v *viewport) setDockRows(rows int) bool {
	_, changed := v.dock.report(rows)
	if changed {
		v.cache.invalidate(geometryChanged)
	}
	return changed
}

// tail puts the view back at the live end of the transcript.
func (v *viewport) tail() {
	v.scroll = 0
}
