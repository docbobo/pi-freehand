package freehandui

// cacheKind names what changed, so callers do not have to know which counter
// moves. Content changes the thread's rows; geometry moves only the viewport;
// live changes only the activity line.
type cacheKind int

const (
	contentChanged cacheKind = iota
	geometryChanged
	liveChanged
)

// frameCache keeps the last frame and the last rendered transcript rows. The
// overlay repaints on every host invalidation, including resizes and theme
// changes, so a quiet overlay must cost a slice copy rather than a rebuild of
// the whole conversation. Keys are private: callers say what changed.
type frameCache struct {
	gen, geom, live uint64

	frame frameState
	rows  rowsState

	// cacheRows is set only on the Render snapshot; tests and other callers
	// see a fresh render.
	cacheRows bool
}

type frameState struct {
	lines           []string
	gen, geom, live uint64
	w, h, scroll    int
}

type rowsState struct {
	lines []string
	gen   uint64
	w     int
}

func (c *frameCache) invalidate(kind cacheKind) {
	switch kind {
	case contentChanged:
		c.gen++
	case geometryChanged:
		c.geom++
	case liveChanged:
		c.live++
	}
}

// renderTicket is what a render started from: the generations and the
// transcript rows it may reuse. It is opaque to the caller.
type renderTicket struct {
	gen, geom, live uint64
	rows            rowsState
}

// begin returns the cached frame when it is still current, or a ticket for a
// draw to fill in.
func (c *frameCache) begin(width, height, scroll int) (renderTicket, []string, bool) {
	f := c.frame
	if f.lines != nil && f.gen == c.gen && f.geom == c.geom && f.live == c.live &&
		f.w == width && f.h == height && f.scroll == scroll {
		return renderTicket{}, append([]string(nil), f.lines...), true
	}
	return renderTicket{gen: c.gen, geom: c.geom, live: c.live, rows: c.rows}, nil, false
}

// seed gives a render snapshot the generations and rows the ticket started
// from, so the row cache can answer without rebuilding the thread.
func (t renderTicket) seed(c *frameCache) {
	c.gen, c.geom, c.live = t.gen, t.geom, t.live
	c.rows, c.cacheRows = t.rows, true
}

// finish stores what the draw produced, unless the content generation moved
// while it ran, and clamps the scroll into the frame it just built.
func (c *frameCache) finish(t renderTicket, drawn frameCache, width, height, scroll int, out []string, maxScroll int) int {
	if maxScroll < scroll {
		scroll = maxScroll
	}
	if c.gen == t.gen {
		c.rows = drawn.rows
		if c.geom == t.geom && c.live == t.live {
			c.frame = frameState{lines: out, gen: t.gen, geom: t.geom, live: t.live, w: width, h: height, scroll: scroll}
		}
	}
	return scroll
}

func (c *frameCache) storeRows(rows rowsState) { c.rows = rows }
