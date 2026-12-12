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

// generation is the state a render started from; a render stores its result
// only if the same generation is still current when it finishes.
func (c *frameCache) generation() (gen, geom, live uint64) {
	return c.gen, c.geom, c.live
}

func (c *frameCache) sameGeneration(gen, geom, live uint64) bool {
	return c.gen == gen && c.geom == geom && c.live == live
}

func (c *frameCache) frameHit(width, height, scroll int) ([]string, bool) {
	f := c.frame
	if f.lines == nil || f.gen != c.gen || f.geom != c.geom || f.live != c.live ||
		f.w != width || f.h != height || f.scroll != scroll {
		return nil, false
	}
	return append([]string(nil), f.lines...), true
}

func (c *frameCache) storeFrame(lines []string, gen, geom, live uint64, width, height, scroll int) {
	c.frame = frameState{lines: lines, gen: gen, geom: geom, live: live, w: width, h: height, scroll: scroll}
}

// rowsForSnapshot hands the render the last transcript rows and the key they
// were built under.
func (c *frameCache) rowsForSnapshot() rowsState { return c.rows }

func (c *frameCache) storeRows(rows rowsState) { c.rows = rows }
