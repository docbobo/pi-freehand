package prompt_arrow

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
