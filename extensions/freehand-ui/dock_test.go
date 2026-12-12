package freehandui

import (
	"strings"
	"testing"
)

func TestEditorRowsFollowsWrappingAndTheVisibleWindow(t *testing.T) {
	if got := editorRows("", 60, 5); got != 1 {
		t.Fatalf("empty editor rows = %d, want 1", got)
	}
	if got := editorRows("a\nb\nc", 60, 5); got != 3 {
		t.Fatalf("three lines = %d, want 3", got)
	}
	if got := editorRows(strings.Repeat("x", 120), 60, 5); got != 2 {
		t.Fatalf("120 cells at width 60 = %d rows, want 2", got)
	}
	if got := editorRows(strings.Repeat("x", 60*20), 60, 9); got != 9 {
		t.Fatalf("long prompt = %d rows, want the 9-row window", got)
	}
}

func TestCompletionRowsAreReserved(t *testing.T) {
	cases := map[string]int{
		"":                0,
		"hello @mai":      9,
		"/":               6,
		"/help":           6,
		"/help topic":     0,
		"mail me @ lunch": 0,
	}
	for text, want := range cases {
		if got := completionRows(text); got != want {
			t.Errorf("completionRows(%q) = %d, want %d", text, got, want)
		}
	}
}

func TestBracketedPasteBody(t *testing.T) {
	cases := []struct {
		data string
		body string
		ok   bool
	}{
		{"\x1b[200~line one\rline two\x1b[201~", "line one\rline two", true},
		{"\x1b[200~\x1b[201~", "", true},
		{"a", "", false},
		{"\x1b[200~unterminated", "", false},
	}
	for _, tc := range cases {
		body, ok := bracketedPasteBody(tc.data)
		if body != tc.body || ok != tc.ok {
			t.Errorf("bracketedPasteBody(%q) = %q, %v; want %q, %v", tc.data, body, ok, tc.body, tc.ok)
		}
	}
}

func TestPasteReservesTheEditorsRows(t *testing.T) {
	// Three pasted lines into an empty editor: three content rows and the
	// dock's borders and footer.
	if got := pasteDockRows("", "line one\rline two\rline three", 100, 30); got != 6 {
		t.Errorf("three-line paste rows = %d, want 6", got)
	}
	// Appending keeps the line count of a paste inserted at the cursor.
	if got := pasteDockRows("hello", "one\ntwo", 100, 30); got != 5 {
		t.Errorf("paste after text rows = %d, want 5", got)
	}
	// A block taller than the editor's window is capped like the editor.
	if got := pasteDockRows("", strings.Repeat("x", 100*20), 100, 30); got != 12 {
		t.Errorf("long paste rows = %d, want the 9-row window plus the dock", got)
	}
}

func TestRenderTakesTheHostsDockHeight(t *testing.T) {
	u := newUIState()
	u.mount = 1
	u.width, u.height = 80, 20
	u.dock.rows = 4
	u.turns = []uiTurn{{
		HasUser:  true,
		Messages: []uiMessage{{Role: "assistant", Blocks: []uiBlock{{Kind: "text", Text: strings.Repeat("line\n", 100)}}}},
	}}
	if !u.setDockRows(9) {
		t.Fatal("a 9-row dock was not stored")
	}
	c := &overlayComponent{u: u, mount: 1}
	if got := len(c.Render(80)); got != 20-9 {
		t.Fatalf("frame = %d rows, want %d for a 9-row dock", got, 20-9)
	}
	if u.measureDock(80) {
		t.Fatal("the estimate overrode the host's dock")
	}
	if u.dock.rows != 9 {
		t.Fatalf("estimate changed the host dock to %d", u.dock.rows)
	}
}

// Render runs while the host is blocked waiting for the frame, so a host call
// from it would wait for a loop that waits for Render. The dock must come from
// the poller, never from inside Render.

func TestRenderKeepsTheEstimateWithoutAHostDock(t *testing.T) {
	u := newUIState()
	u.mount = 1
	u.width, u.height = 80, 20
	u.dock.rows = 4
	u.liveDock = func() (int, error) { return 0, nil }
	c := &overlayComponent{u: u, mount: 1}
	if got := len(c.Render(80)); got != 20-4 {
		t.Fatalf("frame = %d rows, want %d with no host dock", got, 20-4)
	}
	if u.dock.fromHost {
		t.Fatal("a zero dock was taken as a report")
	}
}

func TestSizeStepRedrawsOnADockChange(t *testing.T) {
	u := newUIState()
	u.height, u.dock.rows = 20, 4
	u.liveHeight = func() int { return 20 }
	dock := 4
	u.liveDock = func() (int, error) { return dock, nil }
	touched := 0
	u.invalidate = func() { touched++ }
	if !u.sizeStep() || touched != 0 {
		t.Fatalf("quiet tick touched=%d, want 0", touched)
	}
	dock = 11 // a selector took the editor slot
	if !u.sizeStep() {
		t.Fatal("watcher stopped on a dock change")
	}
	if touched != 1 || u.dock.rows != 11 {
		t.Fatalf("touched=%d dockRows=%d, want 1 and 11", touched, u.dock.rows)
	}
}

func TestSetDockRowsRejectsAnUnreportedDock(t *testing.T) {
	u := newUIState()
	u.dock.rows = 4
	if u.setDockRows(0) || u.setDockRows(-2) {
		t.Fatal("an unreported dock counted as a change")
	}
	if u.dock.fromHost || u.dock.rows != 4 {
		t.Fatalf("unreported dock stored: fromHost=%v rows=%d", u.dock.fromHost, u.dock.rows)
	}
}

func TestSetDockRowsAcceptsOneRow(t *testing.T) {
	u := newUIState()
	u.dock.rows = 4
	if !u.setDockRows(1) {
		t.Fatal("a one-row dock was not reported")
	}
	if u.dock.rows != 1 || !u.dock.fromHost {
		t.Fatalf("one-row dock: rows=%d fromHost=%v, want 1 and true", u.dock.rows, u.dock.fromHost)
	}
}
