package freehand

import (
	wire "example.com/freehand-transcript"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunBashCommandReportsExitAndOutput(t *testing.T) {
	output, code, killed, _ := runBashCommand(t.TempDir(), "printf hi; exit 3", "", 5*time.Second, nil)
	if !strings.Contains(output, "hi") || code != 3 || killed {
		t.Fatalf("output=%q code=%d killed=%v", output, code, killed)
	}
}

func TestRunBashCommandKillsAtTimeout(t *testing.T) {
	started := time.Now()
	_, _, killed, seconds := runBashCommand(t.TempDir(), "sleep 5", "", 100*time.Millisecond, nil)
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
	output, code, killed, _ := runBashCommand(directory, "pwd", "", 5*time.Second, nil)
	if code != 0 || killed || strings.TrimSpace(output) != directory {
		t.Fatalf("pwd in %q = %q, code %d, killed %v", directory, output, code, killed)
	}
}

func TestSplitCdPrefix(t *testing.T) {
	accepted := []struct {
		command   string
		directory string
		rest      string
	}{
		{"cd /tmp && ls", "/tmp", "ls"},
		{"  cd build; make -j", "build", "make -j"},
		{`cd "my dir" && ls`, "my dir", "ls"},
		{`cd 'single dir' ; ls`, "single dir", "ls"},
		{`cd ./a\ b && ls`, "./a b", "ls"},
		{"cd ~/src && ls", "~/src", "ls"},
		{"cd /tmp && \\\n  ls", "/tmp", "ls"},
		{"cd /tmp && printf 'a && b'", "/tmp", "printf 'a && b'"},
	}
	for _, test := range accepted {
		directory, rest, ok := wire.SplitCdPrefix(test.command)
		if !ok || directory != test.directory || rest != test.rest {
			t.Errorf("wire.SplitCdPrefix(%q) = %q, %q, %v; want %q, %q, true",
				test.command, directory, rest, ok, test.directory, test.rest)
		}
	}

	rejected := []string{
		"",
		"cd",
		"cd /tmp",
		"cd /tmp && ",
		"cd /tmp || ls",
		`cd "$HOME" && ls`,
		"cd $(pwd) && ls",
		"cd - && ls",
		"cd -- && ls",
		"cd -P /tmp && ls",
		"cd -- /tmp && ls",
		"cd ~root && ls",
		"cd #comment && ls",
		"cd /tmp >/dev/null && ls",
		`cd '~/src' && ls`,
		"echo cd /tmp && ls",
	}
	for _, command := range rejected {
		if directory, rest, ok := wire.SplitCdPrefix(command); ok {
			t.Errorf("wire.SplitCdPrefix(%q) = %q, %q, true; want translation refused",
				command, directory, rest)
		}
	}
}

func TestResolveBashInvocationAppliesALeadingCd(t *testing.T) {
	session := t.TempDir()
	sub := filepath.Join(session, "sub")
	if err := os.MkdirAll(filepath.Join(sub, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}

	directory, command, previous, err := resolveBashInvocation(session, "", "cd sub && pwd")
	if err != nil || directory != sub || command != "pwd" || previous != session {
		t.Fatalf("resolveBashInvocation = %q, %q, %q, %v; want %q, %q, %q",
			directory, command, previous, err, sub, "pwd", session)
	}

	// The cd is relative to cwd when both are given, as it would be in bash.
	directory, command, previous, err = resolveBashInvocation(session, "sub", "cd nested; pwd")
	if err != nil || directory != filepath.Join(sub, "nested") || command != "pwd" || previous != sub {
		t.Fatalf("resolveBashInvocation with cwd = %q, %q, %q, %v", directory, command, previous, err)
	}

	// An absolute cd ignores both.
	directory, command, previous, err = resolveBashInvocation(session, "sub", "cd /tmp && pwd")
	if err != nil || directory != "/tmp" || command != "pwd" || previous != sub {
		t.Fatalf("resolveBashInvocation absolute = %q, %q, %q, %v", directory, command, previous, err)
	}
}

func TestResolveBashInvocationLeavesOtherCommandsAlone(t *testing.T) {
	session := t.TempDir()
	for _, command := range []string{"pwd", "cd missing && pwd", `cd "$HOME" && pwd`} {
		directory, got, previous, err := resolveBashInvocation(session, "", command)
		if err != nil || directory != session || got != command || previous != "" {
			t.Errorf("resolveBashInvocation(%q) = %q, %q, %q, %v; want the command untouched in %q",
				command, directory, got, previous, err, session)
		}
	}
	if _, _, _, err := resolveBashInvocation(session, "missing", "pwd"); err == nil {
		t.Fatal("a missing cwd parameter was accepted")
	}
}

func TestResolvedCdPrefixRunsInThatDirectory(t *testing.T) {
	session := t.TempDir()
	sub := filepath.Join(session, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	directory, command, previous, err := resolveBashInvocation(session, "", "cd sub && pwd")
	if err != nil {
		t.Fatal(err)
	}
	output, code, killed, _ := runBashCommand(directory, command, previous, 5*time.Second, nil)
	if code != 0 || killed || strings.TrimSpace(output) != sub {
		t.Fatalf("pwd after cd = %q, code %d, killed %v; want %q", output, code, killed, sub)
	}
	output, code, killed, _ = runBashCommand(directory, `printf '%s\n' "$OLDPWD"`, previous, 5*time.Second, nil)
	if code != 0 || killed || strings.TrimSpace(output) != session {
		t.Fatalf("OLDPWD after cd = %q, code %d, killed %v; want %q", output, code, killed, session)
	}
}

func TestResolvedCdPrefixKeepsTheLogicalDirectory(t *testing.T) {
	session := t.TempDir()
	real := filepath.Join(session, "real", "deep")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(session, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	directory, command, previous, err := resolveBashInvocation(session, "", "cd link && pwd")
	if err != nil {
		t.Fatal(err)
	}
	output, code, _, _ := runBashCommand(directory, command, previous, 5*time.Second, nil)
	if code != 0 || strings.TrimSpace(output) != link {
		t.Fatalf("pwd through the link = %q, code %d; want %q", output, code, link)
	}

	// bash keeps its logical position, so cd .. lands beside the link.
	directory, command, previous, err = resolveBashInvocation(session, "", "cd link && cd .. && pwd")
	if err != nil {
		t.Fatal(err)
	}
	output, code, _, _ = runBashCommand(directory, command, previous, 5*time.Second, nil)
	if code != 0 || strings.TrimSpace(output) != session {
		t.Fatalf("pwd after cd .. = %q, code %d; want %q", output, code, session)
	}
}

func TestOutputTailKeepsTheLastLines(t *testing.T) {
	if got := outputTail("one\ntwo\nthree\nfour\n", 3); got != "two\nthree\nfour" {
		t.Fatalf("outputTail = %q, want the last three lines", got)
	}
	if got := outputTail("one\n", 3); got != "one" {
		t.Fatalf("outputTail short = %q", got)
	}
	if got := outputTail("", 3); got != "" {
		t.Fatalf("outputTail empty = %q", got)
	}
}

func TestRunBashCommandStreamsTheTail(t *testing.T) {
	updates := make(chan string, 8)
	done := make(chan struct{})
	var code int
	var killed bool
	go func() {
		defer close(done)
		_, code, killed, _ = runBashCommandWithUpdates(t.TempDir(),
			"printf 'one\\ntwo\\nthree\\nfour\\n'; sleep 0.6", "", 5*time.Second, nil,
			func(tail string) {
				select {
				case updates <- tail:
				default:
				}
			})
	}()
	select {
	case got := <-updates:
		if got != "two\nthree\nfour" {
			t.Fatalf("streamed tail = %q, want the last three lines", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no streamed tail before the command finished")
	}
	<-done
	if code != 0 || killed {
		t.Fatalf("command ended code %d, killed %v", code, killed)
	}
}
