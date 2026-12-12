package freehandui

import (
	"strings"
	"testing"
)

func TestMarkdownRendererNeedsNoOverlay(t *testing.T) {
	renderer := markdownRenderer{}
	rows := renderer.markdown(uiBranch, uiPipe, "# One\n\nA **bold** line", 60)
	plain := stripANSI(strings.Join(rows, "\n"))
	if !strings.Contains(plain, "One") || !strings.Contains(plain, "A bold line") {
		t.Fatalf("renderer lost the prose: %q", plain)
	}
	if strings.Contains(plain, "# One") || strings.Contains(plain, "**") {
		t.Fatalf("renderer left Markdown source in the rows: %q", plain)
	}
}
