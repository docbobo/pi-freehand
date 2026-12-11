package freehand

import (
	"testing"
	"time"
)

func TestWorkingElapsed(t *testing.T) {
	cases := map[time.Duration]string{
		0:                           "0s",
		9 * time.Second:             "9s",
		59 * time.Second:            "59s",
		61 * time.Second:            "1m 1s",
		125 * time.Second:           "2m 5s",
		2*time.Hour + 3*time.Minute: "2h 3m",
	}
	for d, want := range cases {
		if got := workingElapsed(d); got != want {
			t.Errorf("workingElapsed(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestWorkingCountsOnlyDeltas(t *testing.T) {
	w := newWorkingLine()
	for _, event := range []map[string]any{
		{"type": "text_delta", "delta": "abcdefgh"},
		{"type": "thinking_delta", "delta": "1234"},
		{"type": "toolcall_delta", "delta": "12"},
		{"type": "text_start"},
		{"type": "text_end", "content": "ignored"},
	} {
		w.delta(map[string]any{"assistantMessageEvent": event})
	}
	if w.chars != 14 {
		t.Fatalf("chars = %d, want 14", w.chars)
	}
	w.toolStart()
	w.toolStart()
	w.toolEnd()
	if w.tools != 1 {
		t.Fatalf("tools = %d, want 1", w.tools)
	}
	w.toolEnd()
	w.toolEnd()
	if w.tools != 0 {
		t.Fatalf("tools = %d, want 0", w.tools)
	}
}
