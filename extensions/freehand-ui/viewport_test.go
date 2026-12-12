package freehandui

import "testing"

func TestViewportScrollStaysInRange(t *testing.T) {
	v := &viewport{}
	v.scrollDown(5)
	if v.scroll != 0 {
		t.Fatalf("scroll below the tail = %d, want 0", v.scroll)
	}
	v.scrollUp(12)
	v.scrollDown(3)
	if v.scroll != 9 {
		t.Fatalf("scroll = %d, want 9", v.scroll)
	}
	v.tail()
	if v.scroll != 0 {
		t.Fatalf("tail left scroll at %d", v.scroll)
	}
}

func TestViewportHeightInvalidatesOnlyWhenItChanges(t *testing.T) {
	v := &viewport{}
	if !v.setHeight(40) {
		t.Fatal("first height did not change")
	}
	gen := v.cache.geom
	if v.setHeight(40) || v.cache.geom != gen {
		t.Fatal("the same height invalidated the frame")
	}
	if !v.setHeight(41) || v.cache.geom == gen {
		t.Fatal("a new height did not invalidate the frame")
	}
}

func TestViewportDockReportInvalidates(t *testing.T) {
	v := &viewport{dock: dock{rows: 4}}
	if !v.setDockRows(6) {
		t.Fatal("a new dock height did not change")
	}
	if v.setDockRows(0) {
		t.Fatal("a zero report from the host changed the dock")
	}
}

func TestViewportFinishClampsTheScroll(t *testing.T) {
	v := &viewport{height: 20, scroll: 40}
	ticket, _, _ := v.begin(80)
	v.finish(ticket, frameCache{}, 80, []string{"frame"}, 12)
	if v.scroll != 12 {
		t.Fatalf("scroll = %d, want the frame's max 12", v.scroll)
	}
}
