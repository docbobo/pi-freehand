package freehandui

import (
	"strings"
	"testing"

	sdktui "github.com/Pi-in-Go/PiG/extensions/sdk/tui"
)

// withHyperlinks pins the terminal capability for one test and restores it.
func withHyperlinks(t *testing.T, enabled bool) {
	t.Helper()
	previous := sdktui.GetCapabilities()
	sdktui.SetCapabilities(sdktui.TerminalCapabilities{Hyperlinks: enabled})
	t.Cleanup(func() { sdktui.SetCapabilities(previous) })
}

func TestMarkdownRendererLinksWithHyperlinkSupport(t *testing.T) {
	withHyperlinks(t, true)
	renderer := markdownRenderer{}
	rows := renderer.markdown(uiBranch, uiPipe, "[#399](https://example.com/pull/399) exit-code mapping", 120)
	plain := stripANSI(strings.Join(rows, "\n"))
	if !strings.Contains(strings.Join(rows, "\n"), "\x1b]8;;https://example.com/pull/399\x1b\\") {
		t.Fatalf("link was not drawn as an OSC 8 hyperlink: %q", rows)
	}
	if strings.Contains(plain, "https://example.com/pull/399") {
		t.Fatalf("link address was printed beside its label: %q", plain)
	}
	if !strings.Contains(plain, "#399 exit-code mapping") {
		t.Fatalf("link label was lost: %q", plain)
	}
}

func TestMarkdownRendererLinksFallBackToTheAddress(t *testing.T) {
	withHyperlinks(t, false)
	renderer := markdownRenderer{}
	rows := renderer.markdown(uiBranch, uiPipe, "[#399](https://example.com/pull/399) exit-code mapping", 120)
	plain := stripANSI(strings.Join(rows, "\n"))
	if !strings.Contains(plain, "#399 (https://example.com/pull/399) exit-code mapping") {
		t.Fatalf("link was not drawn as label and address: %q", plain)
	}
}

func TestMarkdownRendererDoesNotRepeatAnAutolinkAddress(t *testing.T) {
	withHyperlinks(t, false)
	renderer := markdownRenderer{}
	rows := renderer.markdown(uiBranch, uiPipe, "[https://example.com/x](https://example.com/x)", 120)
	plain := stripANSI(strings.Join(rows, "\n"))
	if strings.Count(plain, "https://example.com/x") != 1 {
		t.Fatalf("autolink address was repeated: %q", plain)
	}
}

// The reported break was a link in a table: the address widened the column
// and pushed the table past the thread.
func TestMarkdownRendererTableLinksWithHyperlinkSupport(t *testing.T) {
	withHyperlinks(t, true)
	renderer := markdownRenderer{}
	source := "| # | PR | State |\n|---|---|---|\n| 1 | [#399](https://example.com/pull/399) exit-code mapping | merged |"
	rows := renderer.markdown(uiBranch, uiPipe, source, 160)
	joined := strings.Join(rows, "\n")
	if !strings.Contains(joined, "\x1b]8;;https://example.com/pull/399\x1b\\") {
		t.Fatalf("table link was not drawn as an OSC 8 hyperlink: %q", rows)
	}
	plain := stripANSI(joined)
	if strings.Contains(plain, "https://example.com/pull/399") {
		t.Fatalf("table link address was printed beside its label: %q", plain)
	}
}
