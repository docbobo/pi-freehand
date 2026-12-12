package freehand

import (
	"io"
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

func TestCappedBufferReadFromKeepsLimit(t *testing.T) {
	buf := &cappedBuffer{limit: 10}
	// LimitReader hides strings.Reader's WriteTo/WriteString shortcut, so the
	// copy takes cappedBuffer.ReadFrom, as os/exec's pipe reader does.
	n, err := io.Copy(buf, io.LimitReader(strings.NewReader("0123456789abcdef"), 16))
	if err != nil || n != 16 {
		t.Fatalf("copied %d, err %v", n, err)
	}
	if buf.Len() != 10 || buf.String() != "0123456789" {
		t.Fatalf("buffer = %q, want the first 10 bytes", buf.String())
	}
}
