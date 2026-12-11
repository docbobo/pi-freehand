package gchooks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSession is the narrow view of sdk.Context the extension reads.
type fakeSession struct {
	id      string
	file    string
	entries []json.RawMessage
	cwd     string
}

func (f fakeSession) GetSessionID() (string, error)          { return f.id, nil }
func (f fakeSession) GetSessionFile() (*string, error)       { return &f.file, nil }
func (f fakeSession) GetEntries() ([]json.RawMessage, error) { return f.entries, nil }
func (f fakeSession) Cwd() string                            { return f.cwd }

func TestSafeSessionID(t *testing.T) {
	cases := map[string]string{
		"abc-123_X.y": "abc-123_X.y",
		"a/b c":       "a_b_c",
		"":            "",
		"../escape":   ".._escape",
		"session:1 2": "session_1_2",
		"ünïcode":     "_n_code",
		"keep_-.dots": "keep_-.dots",
		"a?b*c|d":     "a_b_c_d",
	}
	for in, want := range cases {
		if got := safeSessionID(in); got != want {
			t.Errorf("safeSessionID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAppendSystemPrompt(t *testing.T) {
	if got := appendSystemPrompt("base", []string{"", "a", "", "b"}); got != "base\n\na\n\nb" {
		t.Errorf("append = %q", got)
	}
	if got := appendSystemPrompt("base", []string{"", ""}); got != "base" {
		t.Errorf("no additions = %q", got)
	}
	if got := appendSystemPrompt("", []string{"a"}); got != "a" {
		t.Errorf("no base = %q", got)
	}
	if got := appendSystemPrompt("", nil); got != "" {
		t.Errorf("empty = %q", got)
	}
}

func TestWriteAtomic(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "s.jsonl")
	var tmp string
	if err := writeAtomic(dst, []byte("one\n"), &tmp); err != nil {
		t.Fatal(err)
	}
	if tmp != "" {
		t.Errorf("temp path not cleared: %q", tmp)
	}
	if data, err := os.ReadFile(dst); err != nil || string(data) != "one\n" {
		t.Fatalf("read = %q, %v", data, err)
	}
	// Rewrite leaves no temp files behind.
	if err := writeAtomic(dst, []byte("two\n"), &tmp); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*.tmp.*"))
	if len(matches) != 0 {
		t.Errorf("left temp files: %v", matches)
	}
}

func TestHookEnv(t *testing.T) {
	env := hookEnv(fakeSession{id: "s1"}, "SessionStart")
	if env["GC_MANAGED_SESSION_HOOK"] != "1" || env["GC_HOOK_EVENT_NAME"] != "SessionStart" {
		t.Errorf("hook env = %v", env)
	}
	if env["GC_PROVIDER_SESSION_ID_REQUIRED"] != "pi" || env["GC_PROVIDER_SESSION_ID"] != "s1" {
		t.Errorf("provider env = %v", env)
	}
}

func TestGcFailureIsNonFatal(t *testing.T) {
	t.Setenv("GC_BIN", filepath.Join(t.TempDir(), "missing-gc"))
	if out := gc(fakeSession{}, []string{"hook", "--inject"}, nil); out != "" {
		t.Errorf("gc output = %q, want empty", out)
	}
}

func TestMirrorNoExportDir(t *testing.T) {
	t.Setenv("GC_PI_TRANSCRIPT_DIR", "")
	mirrorTranscript(fakeSession{}) // must not panic or write
}

func TestMirrorWritesEntriesAndHeader(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GC_PI_TRANSCRIPT_DIR", dir)
	entries := []json.RawMessage{
		json.RawMessage(`{"type":"message","id":"m1"}`),
		json.RawMessage(`{"type":"message","id":"m2"}`),
	}
	mirrorTranscript(fakeSession{id: "a/b c", entries: entries, cwd: "/work"})

	data, err := os.ReadFile(filepath.Join(dir, "a_b_c.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %d: %q", len(lines), data)
	}
	var header map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &header); err != nil {
		t.Fatal(err)
	}
	if header["type"] != "session" || header["id"] != "a/b c" || header["cwd"] != "/work" {
		t.Errorf("header = %v", header)
	}
	if lines[1] != string(entries[0]) || lines[2] != string(entries[1]) {
		t.Errorf("entries = %q", lines[1:])
	}
}

func TestMirrorCopiesSessionFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GC_PI_TRANSCRIPT_DIR", dir)
	src := filepath.Join(t.TempDir(), "s.jsonl")
	os.WriteFile(src, []byte("original\n"), 0o644)
	mirrorTranscript(fakeSession{id: "s1", file: src})
	data, err := os.ReadFile(filepath.Join(dir, "s1.jsonl"))
	if err != nil || string(data) != "original\n" {
		t.Fatalf("mirror = %q, %v", data, err)
	}
}

func TestStoreTakePrime(t *testing.T) {
	s := &state{prime: map[string]string{}}
	s.storePrime(fakeSession{id: "s1"}, "hello")
	if got := s.takePrime(fakeSession{id: "s1"}); got != "hello" {
		t.Errorf("take = %q", got)
	}
	if got := s.takePrime(fakeSession{id: "s1"}); got != "" {
		t.Errorf("second take = %q", got)
	}
	s.storePrime(fakeSession{id: "s1"}, "")
	if len(s.prime) != 0 {
		t.Errorf("empty prime stored: %v", s.prime)
	}
}

func TestGcBin(t *testing.T) {
	t.Setenv("GC_BIN", "/some/gc")
	if got := gcBin(); got != "/some/gc" {
		t.Errorf("gcBin = %q", got)
	}
	os.Unsetenv("GC_BIN")
	if got := gcBin(); got != "gc" {
		t.Errorf("default gcBin = %q", got)
	}
}

func TestAppendSystemPromptJoinsWithBlankLine(t *testing.T) {
	got := appendSystemPrompt("p", []string{"x"})
	if !strings.Contains(got, "p\n\nx") {
		t.Errorf("got %q", got)
	}
}

func TestMailForTurnSkipsThePrimeTurn(t *testing.T) {
	called := false
	check := func() string { called = true; return "MAIL" }
	if got := mailForTurn("PRIME", check); got != "" || called {
		t.Fatalf("mailForTurn(prime) = %q, called = %v; want empty and no check", got, called)
	}
	if got := mailForTurn("", check); got != "MAIL" || !called {
		t.Fatalf("mailForTurn(no prime) = %q, called = %v; want MAIL and a check", got, called)
	}
}
