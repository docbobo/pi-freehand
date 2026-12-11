package freehand

import (
	"testing"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

func TestPromptArrow(t *testing.T) {
	s := &state{}
	if got := s.promptArrow("Check unstaged changes", sdk.MarkdownTransformContext{}); got != "Check unstaged changes" {
		t.Fatalf("a state without a theme added %q", got)
	}
	s.arrow.Store("\x1b[38;2;1;2;3m› \x1b[39m")
	arrow := "\x1b[38;2;1;2;3m› \x1b[39m"
	cases := map[string]string{
		"Check unstaged changes":       arrow + "Check unstaged changes",
		"\nCheck unstaged changes":     "\n" + arrow + "Check unstaged changes",
		"# Heading":                    "# Heading",
		"- list item":                  "- list item",
		"1. numbered":                  "1. numbered",
		"> quote":                      "> quote",
		"```go\ncode\n```":             "```go\ncode\n```",
		"| a | b |":                    "| a | b |",
	}
	for in, want := range cases {
		if got := s.promptArrow(in, sdk.MarkdownTransformContext{}); got != want {
			t.Errorf("promptArrow(%q) = %q, want %q", in, got, want)
		}
	}
}
