package freehand

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

func message(role string, content any) map[string]any {
	return map[string]any{"role": role, "content": content}
}

func text(value string) []any {
	return []any{map[string]any{"type": "text", "text": value}}
}

func TestProjectPathFallsBackToPackageDir(t *testing.T) {
	cwd := t.TempDir()
	pkg := t.TempDir()
	local := filepath.Join(cwd, filepath.FromSlash(promptRelativePath))
	packaged := filepath.Join(pkg, filepath.FromSlash(promptRelativePath))
	if err := os.MkdirAll(filepath.Dir(packaged), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(packaged, []byte("packaged"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIG_EXT_HOST_INFO", fmt.Sprintf(`{"packageDir":%q}`, pkg))

	if got := projectPath(cwd, promptRelativePath); got != packaged {
		t.Fatalf("projectPath without a local file = %q, want %q", got, packaged)
	}

	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(local, []byte("local"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := projectPath(cwd, promptRelativePath); got != local {
		t.Fatalf("projectPath with a local file = %q, want %q", got, local)
	}
}

func TestPromptTemplateFallsBackToEmbeddedPrompt(t *testing.T) {
	t.Setenv("PIG_EXT_HOST_INFO", "")
	got := promptTemplate(t.TempDir())
	if len(got) == 0 {
		t.Fatal("promptTemplate returned nothing without a project prompt")
	}
	if !bytes.Equal(got, embeddedPrompt) {
		t.Fatal("promptTemplate did not fall back to the embedded prompt")
	}
}

// rigPath resolves a path inside the rig checkout, so these tests do not
// depend on how deep the extension sits under the repository root.
func rigPath(t *testing.T, elem ...string) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".pig", "settings.json")); err == nil {
			return filepath.Join(append([]string{dir}, elem...)...)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no .pig/settings.json above %s", dir)
		}
		dir = parent
	}
}

func TestEmbeddedPromptMatchesTheRigPrompt(t *testing.T) {
	rig, err := os.ReadFile(rigPath(t, ".pig", "freehand", "prompt.md"))
	if err != nil {
		t.Skipf("rig prompt not available: %v", err)
	}
	if !bytes.Equal(rig, embeddedPrompt) {
		t.Fatal("assets/prompt.md is stale; copy prompt.md from the extension into .pig/freehand")
	}
}

func TestParseLinesRejectsBadInput(t *testing.T) {
	lines, ok := parseLines("{\"role\":\"user\",\"content\":\"one\"}\n\n{\"role\":\"custom\",\"content\":\"two\"}\n")
	if !ok || len(lines) != 2 || stringValue(lines[1]["role"]) != "custom" {
		t.Fatalf("parseLines = %#v, %v", lines, ok)
	}
	if _, ok := parseLines("[1,2,3]"); ok {
		t.Fatal("an array line was accepted")
	}
	if _, ok := parseLines("not json"); ok {
		t.Fatal("invalid JSON was accepted")
	}
}

func TestStableIgnoresKeyOrder(t *testing.T) {
	left := map[string]any{"role": "user", "content": []any{map[string]any{"text": "hi", "type": "text"}}}
	right := map[string]any{"content": []any{map[string]any{"type": "text", "text": "hi"}}, "role": "user"}
	if stable(left) != stable(right) {
		t.Fatalf("stable differs: %s vs %s", stable(left), stable(right))
	}
}

func TestWriteTranscriptKeepsIDsUnique(t *testing.T) {
	s := &transcript{}
	s.items = []map[string]any{message("user", text("one")), message("assistant", text("two"))}
	s.ids = []string{"m1", "m1"}
	path := filepath.Join(t.TempDir(), transcriptName)
	s.writeTranscriptAt(path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for _, raw := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, stringValue(line["id"]))
	}
	if len(seen) != 2 || seen[0] == seen[1] {
		t.Fatalf("ids = %v", seen)
	}
}

func TestFromLinesReordersRewritesAddsAndDeletes(t *testing.T) {
	s := &transcript{nextID: 3}
	originalUser := message("user", text("hello"))
	originalAssistant := message("assistant", text("hi"))
	s.items = []map[string]any{originalUser, originalAssistant}
	s.ids = []string{"m1", "m2"}

	lines, ok := parseLines(strings.Join([]string{
		`{"id":"m2"}`,
		`{"id":"m1","content":[{"type":"text","text":"hello edited"}]}`,
		`{"role":"user","content":"added"}`,
	}, "\n"))
	if !ok {
		t.Fatal("parse failed")
	}
	messages, ids, ok := s.fromLines(lines, nil, nil, t.TempDir(), sdk.Context{})
	if !ok {
		t.Fatal("fromLines rejected valid lines")
	}
	if len(messages) != 3 || len(ids) != 3 {
		t.Fatalf("messages = %d, ids = %d", len(messages), len(ids))
	}
	if stringValue(messages[0]["role"]) != "assistant" || stable(messages[0]["content"]) != stable(text("hi")) {
		t.Fatalf("reordered assistant = %#v", messages[0])
	}
	if stable(messages[1]["content"]) != stable(text("hello edited")) {
		t.Fatalf("rewritten user = %#v", messages[1])
	}
	if stringValue(messages[2]["role"]) != "user" || stable(messages[2]["content"]) != stable("added") {
		t.Fatalf("added user = %#v", messages[2])
	}
	if ids[0] != "m2" || ids[1] != "m1" {
		t.Fatalf("ids = %v", ids)
	}
}

func TestFromLinesRejectsNonTextContent(t *testing.T) {
	s := &transcript{nextID: 2}
	s.items = []map[string]any{message("user", text("hello"))}
	s.ids = []string{"m1"}
	lines, _ := parseLines(`{"role":"user","content":42}`)
	if _, _, ok := s.fromLines(lines, nil, nil, t.TempDir(), sdk.Context{}); ok {
		t.Fatal("non-text content was accepted")
	}
}

func TestRepairPairsToolsAndDropsOrphans(t *testing.T) {
	call := func(id string, name string) map[string]any {
		return map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "toolCall", "id": id, "name": name}}}
	}
	result := func(id string) map[string]any {
		return map[string]any{"role": "toolResult", "toolCallId": id, "toolName": "bash", "content": text("ok")}
	}
	messages := []map[string]any{
		call("c1", "bash"),
		result("c1"),
		result("orphan"),
		call("c2", "bash"),
	}
	out := repair(messages)
	if len(out) != 4 {
		t.Fatalf("repair returned %d messages: %#v", len(out), out)
	}
	if stringValue(out[1]["toolCallId"]) != "c1" {
		t.Fatalf("c1 result missing: %#v", out)
	}
	if stringValue(out[3]["toolCallId"]) != "c2" || out[3]["isError"] != true {
		t.Fatalf("c2 was not synthesized: %#v", out)
	}
	for _, item := range out {
		if stringValue(item["toolCallId"]) == "orphan" {
			t.Fatal("orphan result survived")
		}
	}
	encoded, _ := json.Marshal(out)
	if !strings.Contains(string(encoded), "tool result was removed") {
		t.Fatalf("synthesized result text missing: %s", encoded)
	}
}

func TestAdoptEditedTranscriptRewritesAddsAndReorders(t *testing.T) {
	dir := t.TempDir()
	s := &transcript{nextID: 4}
	s.items = []map[string]any{
		message("user", text("hello")),
		message("assistant", text("hi")),
		message("user", text("second")),
	}
	s.ids = []string{"m1", "m2", "m3"}
	path := filepath.Join(dir, transcriptName)
	s.writeTranscriptAt(path)
	edited := strings.Join([]string{
		`{"role":"user","content":"INJECTED"}`,
		`{"id":"m3"}`,
		`{"id":"m1","content":[{"type":"text","text":"hello edited"}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if !s.adoptIfEditedAt(path, dir, nil, sdk.Context{}) {
		t.Fatal("edit was not adopted")
	}
	if len(s.items) < 4 {
		t.Fatalf("items = %d", len(s.items))
	}
	if stable(s.items[0]["content"]) != stable("INJECTED") {
		t.Fatalf("added line = %#v", s.items[0])
	}
	if stable(s.items[1]["content"]) != stable(text("second")) {
		t.Fatalf("reordered line = %#v", s.items[1])
	}
	if stable(s.items[2]["content"]) != stable(text("hello edited")) {
		t.Fatalf("rewritten line = %#v", s.items[2])
	}
	for _, item := range s.items[:3] {
		if stable(item["content"]) == stable(text("hi")) {
			t.Fatal("deleted line survived")
		}
	}
	seen := map[string]bool{}
	for _, id := range s.ids {
		if seen[id] {
			t.Fatalf("duplicate id %s", id)
		}
		seen[id] = true
	}
	if !strings.Contains(stable(s.items[len(s.items)-1]["content"]), "loaded your edited transcript") {
		t.Fatalf("adoption note missing: %#v", s.items[len(s.items)-1])
	}
}

func TestAddedImageIsReadFromDisk(t *testing.T) {
	dir := t.TempDir()
	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4}
	if err := os.WriteFile(filepath.Join(dir, "shot.png"), png, 0o644); err != nil {
		t.Fatal(err)
	}
	s := &transcript{nextID: 1}
	line := map[string]any{"role": "user", "content": []any{map[string]any{"type": "image", "path": "shot.png"}}}
	built := s.addedMessageAt(line, dir, sdk.Context{})
	if built == nil || stringValue(built["role"]) != "user" {
		t.Fatalf("built = %#v", built)
	}
	parts := listValue(built["content"])
	if len(parts) != 1 {
		t.Fatalf("parts = %#v", parts)
	}
	part := mapValue(parts[0])
	if stringValue(part["type"]) != "image" || stringValue(part["mimeType"]) != "image/png" || stringValue(part["data"]) == "" {
		t.Fatalf("image part = %#v", part)
	}
}

func TestRestoreLastGoodKeepsThePrompt(t *testing.T) {
	s := &transcript{nextID: 4}
	s.lastGood = []map[string]any{message("user", text("earlier"))}
	s.extraSinceGood = []map[string]any{message("user", text("to be rejected"))}
	s.editedPending = true
	s.restoreLastGood("HTTP 400 invalid transcript")
	if s.editedPending {
		t.Fatal("editedPending was not cleared")
	}
	encoded := stable(s.items)
	if !strings.Contains(encoded, "earlier") || !strings.Contains(encoded, "to be rejected") {
		t.Fatalf("restored items = %s", encoded)
	}
	if strings.Contains(encoded, "EDIT THAT FAILS") {
		t.Fatalf("rejected edit survived: %s", encoded)
	}
	if !strings.Contains(encoded, "last accepted transcript was restored") {
		t.Fatalf("restore note missing: %s", encoded)
	}
}

func TestMeterUsesFreeHandFields(t *testing.T) {
	got := meterText(1, "1,234 / 200,000 tokens", totals{input: 10, cacheRead: 2, output: 5, cost: 0.01}, 0)
	want := "[harness] turn 1 | context 1,234 / 200,000 tokens | total in 10 (cached 2) out 5 | $0.01 | 0.0 min elapsed"
	if got != want {
		t.Fatalf("meter = %q, want %q", got, want)
	}
}

func TestPromptResolvesPlaceholdersOnlyInteractively(t *testing.T) {
	template := "stored in {transcript_path}. Add {image_part}."
	printed := renderPrompt(template, "/tmp/session.freehand-transcript.jsonl", "print")
	if strings.Contains(printed, "{transcript_path}") || strings.Contains(printed, "{image_part}") {
		t.Fatalf("placeholders remain: %q", printed)
	}
	if strings.Contains(printed, "This is an interactive session") {
		t.Fatalf("print run got the interactive note: %q", printed)
	}
	interactive := renderPrompt(template, "/tmp/session.freehand-transcript.jsonl", "tui")
	if !strings.Contains(interactive, "This is an interactive session") {
		t.Fatalf("interactive run has no note: %q", interactive)
	}
}

func TestTotalsFromEntriesRestoresSpend(t *testing.T) {
	entries := []json.RawMessage{
		json.RawMessage(`{"type":"message","message":{"role":"user","content":"hi"}}`),
		json.RawMessage(`{"type":"message","message":{"role":"assistant","usage":{"input":10,"cacheRead":2,"cacheWrite":1,"output":5,"cost":{"total":0.01}}}}`),
		json.RawMessage(`{"type":"message","message":{"role":"toolResult","usage":{"input":100,"output":100,"cost":{"total":9}}}}`),
		json.RawMessage(`{"type":"message","message":{"role":"assistant","usage":{"input":20,"cacheRead":3,"cacheWrite":0,"output":7,"cost":{"total":0.02}}}}`),
	}
	total := totalsFromEntries(entries)
	if total.input != 30 || total.cacheRead != 5 || total.cacheWrite != 1 || total.output != 12 || total.cost != 0.03 {
		t.Fatalf("totals = %#v", total)
	}
}

func TestTextSizeLeavesOutImageData(t *testing.T) {
	textOnly := []map[string]any{{"role": "user", "content": text("hello")}}
	withImage := []map[string]any{{"role": "user", "content": []any{
		map[string]any{"type": "text", "text": "hello"},
		map[string]any{"type": "image", "data": strings.Repeat("x", 4000), "mimeType": "image/png"},
	}}}
	textChars, textImages := textSize(messageList(textOnly))
	imageChars, imageCount := textSize(messageList(withImage))
	if textImages != 0 || imageCount != 1 {
		t.Fatalf("images = %d, %d", textImages, imageCount)
	}
	if imageChars >= textChars+4000 {
		t.Fatalf("image data was counted: text=%d image=%d", textChars, imageChars)
	}
	if imageChars <= textChars {
		t.Fatalf("the image part itself was not counted: text=%d image=%d", textChars, imageChars)
	}
}

func TestEstimateTokensScalesTheTextAndCountsImages(t *testing.T) {
	before := []map[string]any{{"role": "user", "content": text("one two three four five six")}}
	after := []map[string]any{{"role": "user", "content": text("one two")}}
	t0 := 9600.0
	estimate := estimateTokens(&t0, before, after)
	if estimate == nil || *estimate <= 0 || *estimate >= t0 {
		t.Fatalf("estimate = %v", estimate)
	}
	if estimateTokens(nil, before, after) != nil {
		t.Fatal("estimate without a previous measurement was not nil")
	}
	imageAfter := []map[string]any{{"role": "user", "content": []any{map[string]any{"type": "image", "data": "x"}}}}
	imageEstimate := estimateTokens(&t0, before, imageAfter)
	if imageEstimate == nil || *imageEstimate < imageTokensEst {
		t.Fatalf("image estimate = %v", imageEstimate)
	}
}

func TestContextFigureShowsTheDropAfterAnEdit(t *testing.T) {
	last, estimate := 9761.0, 2510.0
	if got, want := contextFigure(&last, &estimate, 1048576), "9,761 → ≈2,510 (-74%) / 1,048,576 tokens"; got != want {
		t.Fatalf("figure = %q, want %q", got, want)
	}
	if got, want := contextFigure(&last, nil, 1048576), "9,761 / 1,048,576 tokens"; got != want {
		t.Fatalf("figure = %q, want %q", got, want)
	}
	if got, want := percentChange(9761, 2510), "-74%"; got != want {
		t.Fatalf("percent = %q", got)
	}
	if got, want := percentChange(100, 110), "+10%"; got != want {
		t.Fatalf("percent = %q", got)
	}
}

func TestLastPromptFromEntries(t *testing.T) {
	entries := []json.RawMessage{
		json.RawMessage(`{"type":"message","message":{"role":"assistant","usage":{"input":10,"cacheRead":20,"cacheWrite":30,"output":5}}}`),
		json.RawMessage(`{"type":"message","message":{"role":"assistant","usage":{"input":1,"cacheRead":2,"cacheWrite":3,"output":4}}}`),
		json.RawMessage(`{"type":"message","message":{"role":"user","usage":{"input":999,"cacheRead":999,"cacheWrite":999}}}`),
	}
	last := lastPromptFromEntries(entries)
	if last == nil || *last != 6 {
		t.Fatalf("last = %v", last)
	}
}
