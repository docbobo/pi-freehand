package freehandui

import "testing"

func TestFrameCacheReusesTheSameFrame(t *testing.T) {
	c := frameCache{}
	ticket, _, cached := c.begin(80, 20, 0)
	if cached {
		t.Fatal("empty cache reported a hit")
	}
	rows := rowsState{lines: []string{"row"}, gen: ticket.gen, w: 80}
	drawn := frameCache{rows: rows, cacheRows: true}
	if got := c.finish(ticket, drawn, 80, 20, 0, []string{"frame"}, 10); got != 0 {
		t.Fatalf("scroll = %d, want 0", got)
	}

	_, out, cached := c.begin(80, 20, 0)
	if !cached || len(out) != 1 || out[0] != "frame" {
		t.Fatalf("same frame = %v (cached %v), want [frame]", out, cached)
	}
	if len(c.rows.lines) != 1 || c.rows.lines[0] != "row" {
		t.Fatalf("rows = %v, want the drawn rows", c.rows)
	}

	if _, _, cached := c.begin(80, 20, 3); cached {
		t.Fatal("a different scroll reused the frame")
	}
	if _, _, cached := c.begin(79, 20, 0); cached {
		t.Fatal("a different width reused the frame")
	}
}

func TestFrameCacheDropsAFrameWhoseGenerationMoved(t *testing.T) {
	c := frameCache{}
	ticket, _, _ := c.begin(80, 20, 0)
	c.invalidate(contentChanged)
	drawn := frameCache{rows: rowsState{lines: []string{"stale"}}}
	c.finish(ticket, drawn, 80, 20, 0, []string{"stale frame"}, 10)
	if _, _, cached := c.begin(80, 20, 0); cached {
		t.Fatal("a frame drawn across a content change was stored")
	}
	if len(c.rows.lines) != 0 {
		t.Fatalf("stale rows were stored: %v", c.rows.lines)
	}
}

func TestFrameCacheClampsTheScroll(t *testing.T) {
	c := frameCache{}
	ticket, _, _ := c.begin(80, 20, 40)
	drawn := frameCache{}
	if got := c.finish(ticket, drawn, 80, 20, 40, []string{"frame"}, 12); got != 12 {
		t.Fatalf("scroll = %d, want the frame's max 12", got)
	}
	if got := c.finish(ticket, drawn, 80, 20, 5, []string{"frame"}, 12); got != 5 {
		t.Fatalf("scroll = %d, want the requested 5", got)
	}
}
