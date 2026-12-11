package freehand

import "testing"

func TestDropEmptyAbort(t *testing.T) {
	empty := map[string]any{
		"role":         "assistant",
		"stopReason":   "aborted",
		"content":      []any{map[string]any{"type": "text", "text": ""}},
		"errorMessage": "Operation aborted",
	}
	dropEmptyAbort(empty)
	if empty["stopReason"] != "stop" {
		t.Fatalf("stopReason = %v, want stop", empty["stopReason"])
	}
	if _, ok := empty["errorMessage"]; ok {
		t.Fatal("errorMessage was kept")
	}

	withText := map[string]any{
		"stopReason":   "aborted",
		"content":      []any{map[string]any{"type": "text", "text": "half an answer"}},
		"errorMessage": "Operation aborted",
	}
	dropEmptyAbort(withText)
	if withText["stopReason"] != "aborted" || withText["errorMessage"] != "Operation aborted" {
		t.Fatalf("a message with text changed: %v", withText)
	}

	stopped := map[string]any{"stopReason": "stop", "content": []any{}}
	dropEmptyAbort(stopped)
	if stopped["stopReason"] != "stop" {
		t.Fatalf("a stopped message changed: %v", stopped)
	}
	dropEmptyAbort(nil)
}
