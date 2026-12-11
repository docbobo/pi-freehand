package freehand

import (
	"strings"
	"testing"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

func TestMeterRendersAsOneDimLine(t *testing.T) {
	content := "[harness] turn 3 | context 1,329 / 1,048,576 tokens | total in 1,329 (cached 0) out 98 | $0.00 | 0.4 min elapsed"
	lines := renderMeterLine(sdk.UITheme{}, 200, 1, content)
	if len(lines) != 1 {
		t.Fatalf("meter drew %d rows: %q", len(lines), lines)
	}
	if strings.Contains(lines[0], "[freehand-meter]") || strings.Contains(lines[0], "\n") {
		t.Fatalf("meter kept its label or newlines: %q", lines[0])
	}
	if !strings.HasPrefix(lines[0], " ") || !strings.Contains(lines[0], "turn 3") {
		t.Fatalf("meter line = %q", lines[0])
	}
	narrow := renderMeterLine(sdk.UITheme{}, 40, 1, content)
	if len(narrow) < 2 {
		t.Fatalf("meter did not wrap at 40 columns: %q", narrow)
	}
	for _, line := range narrow {
		if strings.Contains(line, "\n") || len(line) > 40 {
			t.Fatalf("wrapped row %q", line)
		}
	}
	if got := renderMeterLine(sdk.UITheme{}, 80, 1, "   "); got != nil {
		t.Fatalf("empty meter drew %q", got)
	}
}
