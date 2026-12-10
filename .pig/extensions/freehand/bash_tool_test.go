package freehand

import (
	"strings"
	"testing"
	"time"
)

func TestRunBashCommandReportsExitAndOutput(t *testing.T) {
	output, code, killed, _ := runBashCommand(t.TempDir(), "printf hi; exit 3", 5*time.Second, nil)
	if !strings.Contains(output, "hi") || code != 3 || killed {
		t.Fatalf("output=%q code=%d killed=%v", output, code, killed)
	}
}

func TestRunBashCommandKillsAtTimeout(t *testing.T) {
	started := time.Now()
	_, _, killed, seconds := runBashCommand(t.TempDir(), "sleep 5", 100*time.Millisecond, nil)
	if !killed || seconds > 3 {
		t.Fatalf("killed=%v seconds=%.2f", killed, seconds)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
}

func TestMiddleTruncateKeepsBothEnds(t *testing.T) {
	text := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	out := middleTruncate(text, 20, "/tmp/full.txt")
	if !strings.HasPrefix(out, strings.Repeat("a", 10)) || !strings.HasSuffix(out, strings.Repeat("a", 10)) {
		t.Fatalf("truncated = %q", out)
	}
	if !strings.Contains(out, "20 chars truncated; full output: /tmp/full.txt") {
		t.Fatalf("truncated = %q", out)
	}
	if middleTruncate("short", 20, "") != "short" {
		t.Fatal("short text was changed")
	}
}
