package freehandui

import "testing"

func TestDiffLineRoles(t *testing.T) {
	cases := map[string]string{
		"+++ b/main.go":   "dim",
		"--- a/main.go":   "dim",
		"@@ -1,3 +1,4 @@": "accent",
		"+added":          "success",
		"-removed":        "error",
		" context":        "dim",
	}
	for line, want := range cases {
		if got := diffLineRole(line); got != want {
			t.Errorf("diffLineRole(%q) = %q, want %q", line, got, want)
		}
	}
}

func TestLooksLikeDiffNeedsAnUnambiguousMarker(t *testing.T) {
	if !looksLikeDiff([]string{"a", "diff --git a/x b/x", "index 1..2"}) {
		t.Fatal("a git diff header was not recognised")
	}
	if !looksLikeDiff([]string{"x", "@@ -1 +1 @@"}) {
		t.Fatal("a hunk header without a git header was not recognised")
	}
	if looksLikeDiff([]string{"+1 passed", "-1 failed", "3 total"}) {
		t.Fatal("a tally with leading signs was mistaken for a diff")
	}
}
