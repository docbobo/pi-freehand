package freehand

import (
	"io"
	"os"
	"path/filepath"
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

func TestBashWorkingDirectoryKeepsTheSessionDirectoryByDefault(t *testing.T) {
	session := t.TempDir()
	for _, requested := range []string{"", "   "} {
		if got, err := bashWorkingDirectory(session, requested); err != nil || got != session {
			t.Fatalf("bashWorkingDirectory(%q) = %q, %v; want %q", requested, got, err, session)
		}
	}
}

func TestBashWorkingDirectoryResolvesRelativeAndAbsolutePaths(t *testing.T) {
	session := t.TempDir()
	nested := filepath.Join(session, "extensions", "freehand")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := bashWorkingDirectory(session, "extensions/freehand"); err != nil || got != nested {
		t.Fatalf("relative cwd = %q, %v; want %q", got, err, nested)
	}
	if got, err := bashWorkingDirectory(session, nested+"/"); err != nil || got != nested {
		t.Fatalf("absolute cwd = %q, %v; want %q", got, err, nested)
	}
}

func TestBashWorkingDirectoryExpandsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := bashWorkingDirectory(t.TempDir(), "~"); err != nil || got != home {
		t.Fatalf("~ = %q, %v; want %q", got, err, home)
	}
	if got, err := bashWorkingDirectory(t.TempDir(), "~/sub"); err != nil || got != filepath.Join(home, "sub") {
		t.Fatalf("~/sub = %q, %v; want %q", got, err, filepath.Join(home, "sub"))
	}
}

func TestBashWorkingDirectoryRejectsAMissingOrFileDirectory(t *testing.T) {
	session := t.TempDir()
	if _, err := bashWorkingDirectory(session, "no-such-dir"); err == nil ||
		!strings.Contains(err.Error(), "does not exist") || !strings.Contains(err.Error(), "not run") {
		t.Fatalf("missing cwd error = %v", err)
	}
	file := filepath.Join(session, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := bashWorkingDirectory(session, "file.txt"); err == nil ||
		!strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("file cwd error = %v", err)
	}
}

func TestRunBashCommandRunsInTheGivenDirectory(t *testing.T) {
	directory := t.TempDir()
	output, code, killed, _ := runBashCommand(directory, "pwd", 5*time.Second, nil)
	if code != 0 || killed || strings.TrimSpace(output) != directory {
		t.Fatalf("pwd in %q = %q, code %d, killed %v", directory, output, code, killed)
	}
}
