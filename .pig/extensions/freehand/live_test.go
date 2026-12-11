package freehand

import (
	"io"
	"strings"
	"testing"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

func TestLiveTailKeepsLastLines(t *testing.T) {
	tail := &liveTail{}
	_, _ = tail.Write([]byte("one\ntwo\nthree\nfour\n"))
	lines := tail.lastLines(3)
	if len(lines) != 3 || lines[0] != "two" || lines[1] != "three" || lines[2] != "four" {
		t.Fatalf("lastLines = %q", lines)
	}
}

func TestLiveTailTreatsCarriageReturnsAsLineEnds(t *testing.T) {
	tail := &liveTail{}
	_, _ = tail.Write([]byte("10%\r50%\r100% done\n"))
	lines := tail.lastLines(3)
	if len(lines) != 1 || lines[0] != "100% done" {
		t.Fatalf("lastLines = %q", lines)
	}
}

func TestLiveTailKeepsOnlyItsWindow(t *testing.T) {
	tail := &liveTail{}
	_, _ = tail.Write([]byte(strings.Repeat("a", liveTailBytes)))
	_, _ = tail.Write([]byte("\nthe end\n"))
	tail.mu.Lock()
	size := len(tail.data)
	tail.mu.Unlock()
	if size > liveTailBytes {
		t.Fatalf("tail kept %d bytes, limit %d", size, liveTailBytes)
	}
	lines := tail.lastLines(1)
	if len(lines) != 1 || lines[0] != "the end" {
		t.Fatalf("lastLines = %q", lines)
	}
}

func TestRunningCallDrawsItsLastThreeLines(t *testing.T) {
	b := newBashRun()
	tail := beginLiveTail("a")
	_, _ = tail.Write([]byte("first\nsecond\nthird\nfourth\n"))
	b.start("a", "sleep 5")
	lines := b.callLines(sdk.UITheme{}, 80, 0, "a", "sleep 5")
	if len(lines) != 4 {
		t.Fatalf("running call = %q, want the command and three output rows", lines)
	}
	if !strings.Contains(lines[0], "sleep 5") {
		t.Fatalf("first row = %q", lines[0])
	}
	for i, want := range []string{"second", "third", "fourth"} {
		if !strings.Contains(lines[i+1], want) {
			t.Fatalf("row %d = %q, want %q", i+1, lines[i+1], want)
		}
		if !strings.Contains(lines[i+1], bashPipe) {
			t.Fatalf("row %d = %q, want the output pipe", i+1, lines[i+1])
		}
	}
	if strings.Contains(strings.Join(lines, "\n"), "first") {
		t.Fatalf("the oldest line was drawn: %q", lines)
	}

	endLiveTail("a")
	b.end("a", false, false)
	if lines := b.callLines(sdk.UITheme{}, 80, 0, "a", "sleep 5"); len(lines) != 0 {
		t.Fatalf("finished call drew %q", lines)
	}
}

func TestRefreshTailsRedrawsOnlyOnNewOutput(t *testing.T) {
	b := newBashRun()
	b.mu.Lock()
	call := &bashCall{id: "a", command: "sleep 5"}
	b.calls = append(b.calls, call)
	b.byID["a"] = call
	b.mu.Unlock()
	redraws := 0
	b.remember("a", func() { redraws++ })

	if !b.refreshTails() || redraws != 0 {
		t.Fatalf("no output yet: running=%v redraws=%d", true, redraws)
	}
	tail := beginLiveTail("a")
	_, _ = tail.Write([]byte("working\n"))
	if !b.refreshTails() || redraws != 1 {
		t.Fatalf("after output: redraws=%d, want 1", redraws)
	}
	if !b.refreshTails() || redraws != 1 {
		t.Fatalf("unchanged output redrew: redraws=%d", redraws)
	}
	_, _ = tail.Write([]byte("more\n"))
	if !b.refreshTails() || redraws != 2 {
		t.Fatalf("new output: redraws=%d, want 2", redraws)
	}

	b.end("a", false, false)
	if b.refreshTails() {
		t.Fatal("a finished call still counted as running")
	}
	endLiveTail("a")
}

func TestRunBashCommandTailingPublishesOutputWhileRunning(t *testing.T) {
	tail := &liveTail{}
	done := make(chan string, 1)
	go func() {
		output, _, _, _ := runBashCommandTailing(t.TempDir(), "printf 'hello\\n'; sleep 0.5; printf 'bye\\n'", 5*time.Second, nil, tail)
		done <- output
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if lines := tail.lastLines(1); len(lines) == 1 && lines[0] == "hello" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the running command's output never reached the tail")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case output := <-done:
		if !strings.Contains(output, "hello") || !strings.Contains(output, "bye") {
			t.Fatalf("output = %q", output)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the command did not finish")
	}
}

func TestCappedBufferReadFromKeepsLimitAndTail(t *testing.T) {
	tail := &liveTail{}
	buf := &cappedBuffer{limit: 10, tail: tail}
	// LimitReader hides strings.Reader's WriteTo/WriteString shortcut, so the
	// copy takes cappedBuffer.ReadFrom, as os/exec's pipe reader does.
	n, err := io.Copy(buf, io.LimitReader(strings.NewReader("0123456789abcdef"), 16))
	if err != nil || n != 16 {
		t.Fatalf("copied %d, err %v", n, err)
	}
	if buf.Len() != 10 || buf.String() != "0123456789" {
		t.Fatalf("buffer = %q, want the first 10 bytes", buf.String())
	}
	tail.mu.Lock()
	got := string(tail.data)
	tail.mu.Unlock()
	if got != "0123456789abcdef" {
		t.Fatalf("tail = %q, want every chunk", got)
	}
}

func TestTurnBlockDrawsTheRunningCallsTail(t *testing.T) {
	b := newBashRun()
	b.start("a", "ls")
	b.end("a", false, false)
	tail := beginLiveTail("b")
	b.start("b", "sleep 5")
	_, _ = tail.Write([]byte("one\ntwo\nthree\n"))

	for _, expanded := range []bool{false, true} {
		lines := b.resultLines(sdk.UITheme{}, 80, 0, "a", "ls", "", nil, expanded)
		want := []string{"ls", bashPipe, "sleep 5", "one", "two", "three"}
		if len(lines) < len(want) {
			t.Fatalf("expanded=%v block = %q", expanded, lines)
		}
		for i, text := range want {
			if !strings.Contains(lines[i], text) {
				t.Fatalf("expanded=%v row %d = %q, want %q", expanded, i, lines[i], text)
			}
		}
	}
	endLiveTail("b")
	b.end("b", false, false)
}

func TestRenderersDrawNothingOnAStaleContext(t *testing.T) {
	b := newBashRun()
	b.start("a", "ls")
	lines, err := b.renderCall(sdk.Context{}, map[string]any{"command": "ls"}, sdk.ToolRenderContext{ToolCallID: "a"}, 80)
	if err != nil || len(lines) != 0 {
		t.Fatalf("renderCall on a stale context = %q, err %v", lines, err)
	}
	lines, err = b.renderResult(sdk.Context{}, sdk.ToolRenderResult{}, sdk.ToolRenderResultOptions{}, sdk.ToolRenderContext{ToolCallID: "a"}, 80)
	if err != nil || len(lines) != 0 {
		t.Fatalf("renderResult on a stale context = %q, err %v", lines, err)
	}
}

func TestRefreshTailsStopsWhenTheContextIsStale(t *testing.T) {
	b := newBashRun()
	b.mu.Lock()
	call := &bashCall{id: "a", command: "sleep 5"}
	b.calls = append(b.calls, call)
	b.byID["a"] = call
	b.mu.Unlock()
	b.rememberCtx("a", sdk.Context{})
	redraws := 0
	b.remember("a", func() { redraws++ })
	tail := beginLiveTail("a")
	defer endLiveTail("a")
	_, _ = tail.Write([]byte("working\n"))
	if b.refreshTails() {
		t.Fatal("the ticker kept going on a stale context")
	}
	if redraws != 0 {
		t.Fatalf("redrew %d times through a stale context", redraws)
	}
}
