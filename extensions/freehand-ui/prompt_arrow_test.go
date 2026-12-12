package freehandui

import "testing"

func TestMayNeedCompletion(t *testing.T) {
	cases := []struct {
		name       string
		text       string
		known      bool
		completion *completion
		data       string
		want       bool
	}{
		{"plain key without @", "hello", true, nil, "a", false},
		{"space without @", "hello", true, nil, " ", false},
		{"@ opens the list", "hello ", true, nil, "@", true},
		{"text already holds @", "see @ui", true, nil, "i", true},
		{"open list keeps refreshing", "hello", true, &completion{}, "a", true},
		{"unknown text refreshes", "", false, nil, "a", true},
		{"backspace refreshes", "hello", true, nil, "\x7f", true},
		{"arrow refreshes", "hello", true, nil, "\x1b[A", true},
		{"paste refreshes", "hello", true, nil, "pasted", true},
	}
	for _, tc := range cases {
		e := &promptArrowEditor{text: tc.text, known: tc.known, completion: tc.completion}
		if got := e.mayNeedCompletion(tc.data); got != tc.want {
			t.Errorf("%s: mayNeedCompletion(%q) = %v, want %v", tc.name, tc.data, got, tc.want)
		}
	}
}

func TestEnterReportsThePrompt(t *testing.T) {
	var got []string
	e := &promptArrowEditor{text: "Hi", known: true, submitted: func(text string) { got = append(got, text) }}
	e.reportSubmit("\r")
	e.reportSubmit("\n") // ctrl+j opens a line, it does not submit
	e.reportSubmit("\x1b[13;2u")
	if len(got) != 1 || got[0] != "Hi" {
		t.Fatalf("submitted %q, want one %q", got, "Hi")
	}
}

func TestEnterOnAnEmptyPromptReportsNothing(t *testing.T) {
	var got []string
	e := &promptArrowEditor{text: "  ", known: true, submitted: func(text string) { got = append(got, text) }}
	e.reportSubmit("\r")
	if len(got) != 0 {
		t.Fatalf("submitted %q, want nothing", got)
	}
}

func TestHostCommandsAreLeftToTheHost(t *testing.T) {
	var got []string
	e := &promptArrowEditor{text: "/help", known: true, submitted: func(text string) { got = append(got, text) }}
	e.reportSubmit("\r")
	e.text = "/skill:tdd write it first"
	e.reportSubmit("\r")
	if len(got) != 1 || got[0] != "/skill:tdd write it first" {
		t.Fatalf("submitted %q, want just the skill activation", got)
	}
}

func TestChunkWithPromptAndEnterReportsBoth(t *testing.T) {
	var got []string
	e := &promptArrowEditor{text: "Hi", known: true, submitted: func(text string) { got = append(got, text) }}
	e.reportSubmit(" there\r")
	if len(got) != 1 || got[0] != "Hi there" {
		t.Fatalf("submitted %q, want %q", got, "Hi there")
	}
}
