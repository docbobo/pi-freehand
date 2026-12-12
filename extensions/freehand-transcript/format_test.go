package transcript

import (
	"strings"
	"testing"
)

// The fixture is the file the harness writes: one message per line, with the
// fields the thread reads back. A change to the shape breaks this test first.
const fixture = `{"content":[{"text":"Hi","type":"text"}],"id":"m1","role":"user"}
{"content":[{"text":"Hello","type":"text"}],"id":"m2","role":"assistant"}
{"content":[{"text":"[exit 0, 0.0s]","type":"text"}],"id":"m3","isError":false,"role":"toolResult","toolCallId":"c1","toolName":"bash"}
{"content":"[harness] turn 1 | context 9 / 1 tokens","customType":"freehand-meter","id":"m4","role":"custom"}
`

func TestDecodeReadsEveryFixtureLine(t *testing.T) {
	entries, err := Decode(fixture)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if len(entries) != 4 {
		t.Fatalf("entries = %d, want 4", len(entries))
	}
	if got := entries[2]; got.Role != "toolResult" || got.ToolCallID != "c1" || got.ToolName != "bash" || got.IsError == nil || *got.IsError {
		t.Fatalf("tool result = %+v", got)
	}
	if got := entries[3]; got.CustomType != "freehand-meter" {
		t.Fatalf("custom type = %q, want freehand-meter", got.CustomType)
	}
}

func TestEncodeRoundTripsTheFixture(t *testing.T) {
	entries, err := Decode(fixture)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got := Encode(entries); got != fixture {
		t.Fatalf("round trip changed the file:\n%s\nwant:\n%s", got, fixture)
	}
}

// A line that is not JSON is an error the caller can show, not a silent skip.
func TestDecodeReportsTheBadLine(t *testing.T) {
	_, err := Decode(`{"id":"m1","role":"user"}` + "\n" + `not json` + "\n")
	if err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("err = %v, want a line 2 error", err)
	}
}
