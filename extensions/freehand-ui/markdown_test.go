package freehandui

import (
	"strings"
	"testing"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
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

func TestFencedCodeDrawsFencesAndAnIndentedHighlightedBody(t *testing.T) {
	clearHighlightCache()
	sdk.SetHostHelpers(&sdk.HostHelpers{HighlightCode: func(code, lang string, palette []byte) ([]string, error) {
		if lang != "go" || code != "fmt.Println(1)\nreturn" {
			t.Fatalf("host asked for %q in %q", code, lang)
		}
		return []string{"\x1b[36mfmt\x1b[39m.Println(1)", "return"}, nil
	}})
	t.Cleanup(func() {
		sdk.SetHostHelpers(nil)
		clearHighlightCache()
	})

	renderer := markdownRenderer{}
	rows := renderer.markdown("", "", "```go\nfmt.Println(1)\nreturn\n```\nAfter", 60)
	plain := stripANSI(strings.Join(rows, "\n"))
	lines := strings.Split(plain, "\n")
	want := []string{"```go", "  fmt.Println(1)", "  return", "```", "", "After"}
	if len(lines) != len(want) {
		t.Fatalf("rows = %q, want %q", lines, want)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Fatalf("row %d = %q, want %q (all rows %q)", i, lines[i], want[i], lines)
		}
	}
}
