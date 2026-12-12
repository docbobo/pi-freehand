package transcript

import "testing"

func TestSplitCdPrefixNamesTheDirectory(t *testing.T) {
	dir, rest, ok := SplitCdPrefix("cd build && make test")
	if !ok || dir != "build" || rest != "make test" {
		t.Fatalf("SplitCdPrefix = %q, %q, %v", dir, rest, ok)
	}
}

func TestSplitCdPrefixLeavesOtherCommands(t *testing.T) {
	if _, _, ok := SplitCdPrefix("ls && cd x"); ok {
		t.Fatal("a command without a leading cd was split")
	}
	if _, _, ok := SplitCdPrefix("cd -P && ls"); ok {
		t.Fatal("a cd option was read as a directory")
	}
}

func TestVisibleUserTextStripsTheContextBlock(t *testing.T) {
	if got := VisibleUserText("<context>env</context>\n\nHi"); got != "Hi" {
		t.Fatalf("VisibleUserText = %q, want Hi", got)
	}
	if got := VisibleUserText("plain"); got != "plain" {
		t.Fatalf("VisibleUserText = %q, want plain", got)
	}
}
