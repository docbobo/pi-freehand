package freehand

import (
	wire "example.com/freehand-transcript"
	"strings"
	"testing"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

// A forced prompt bypasses PiG's section-built prompt. The sections for the
// project's context, cwd, skills and MCP servers stay out of it: FreeHand puts
// that material before the first user message instead.
func TestAppendExtraSectionsDropsBuiltInSections(t *testing.T) {
	sections := sdk.SystemPromptSections{
		{Name: "project_context", Value: "<project_context>\nrules\n</project_context>"},
		{Name: "cwd", Value: "<cwd>\n/repo\n</cwd>"},
		{Name: "skills", Value: "<skills>\n- x\n</skills>"},
		{Name: "mcp_servers", Value: "<mcp_servers>\n- docs\n</mcp_servers>"},
		{Name: "gas_city", Value: "<gas_city>\nprimed\n</gas_city>"},
	}
	options := map[string]any{"sections": &sections}
	want := "ROLE\n\n<gas_city>\nprimed\n</gas_city>"
	if got := appendExtraSections("ROLE", options); got != want {
		t.Fatalf("appendExtraSections = %q, want %q", got, want)
	}
}

func TestAppendExtraSectionsWithoutSections(t *testing.T) {
	if got := appendExtraSections("ROLE", map[string]any{}); got != "ROLE" {
		t.Fatalf("appendExtraSections = %q, want ROLE", got)
	}
}

func TestAppendExtraSectionsSkipsEmptyValues(t *testing.T) {
	sections := sdk.SystemPromptSections{{Name: "gas_city", Value: ""}}
	options := map[string]any{"sections": &sections}
	if got := appendExtraSections("ROLE", options); got != "ROLE" {
		t.Fatalf("appendExtraSections = %q, want ROLE", got)
	}
}

// The context block is one message in front of the person's first prompt, as
// upstream's context_block is.
func TestRenderContextBlock(t *testing.T) {
	in := contextInputs{
		cwd:      "/repo",
		agentDir: "/home/u/.pig/agent",
		gitRoot:  "/repo",
		files: []promptContextFile{
			{path: "/home/u/.pig/agent/AGENTS.md", content: "Be brief."},
			{path: "/repo/AGENTS.md", content: "Prefer ast-grep."},
		},
		skills: []sdk.SystemPromptSkill{
			{Name: "test", Description: "Run\nthe suite.", FilePath: "/repo/.agents/skills/test/SKILL.md"},
			{Name: "hidden", Description: "Not offered.", FilePath: "/repo/.agents/skills/hidden/SKILL.md", DisableModelInvocation: true},
		},
		mcpServers: []string{"docs", "files"},
		shell:      "bash",
		goos:       "linux",
		goarch:     "arm64",
		now:        time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC),
	}
	got := renderContextBlock(in)
	for _, want := range []string{
		"<context>\n<environment>\n",
		"cwd: /repo\n",
		"os: linux (arm64)\n",
		"shell: bash (commands run in bash -lc)\n",
		"date: 2026-12-12\n",
		"git repository: /repo\n",
		"<user_instructions path=\"/home/u/.pig/agent/AGENTS.md\">\nBe brief.\n</user_instructions>\n",
		"<project_instructions path=\"/repo/AGENTS.md\">\nPrefer ast-grep.\n</project_instructions>\n",
		"<skills>\n",
		"- test: Run the suite. (/repo/.agents/skills/test/SKILL.md)\n",
		"<mcp_servers>\n",
		"- docs\n- files\n",
		"</context>\n\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("context block missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "hidden") {
		t.Errorf("context block offered a disabled skill:\n%s", got)
	}
	if strings.Index(got, "user_instructions") > strings.Index(got, "project_instructions") {
		t.Errorf("user instructions came after project instructions:\n%s", got)
	}
}

func TestRenderContextBlockTruncatesEachFile(t *testing.T) {
	content := strings.Repeat("x", contextFileLimit+1)
	got := renderContextBlock(contextInputs{
		cwd:   "/repo",
		files: []promptContextFile{{path: "/repo/AGENTS.md", content: content}},
		now:   time.Now(),
	})
	if strings.Contains(got, strings.Repeat("x", contextFileLimit+1)) {
		t.Fatal("context file was not truncated")
	}
	want := strings.Repeat("x", contextFileLimit) + "\n…[truncated; full file: /repo/AGENTS.md]"
	if !strings.Contains(got, want) {
		t.Fatalf("truncation marker missing:\n%s", got[len(got)-200:])
	}
}

func TestRenderContextBlockWithoutExtras(t *testing.T) {
	got := renderContextBlock(contextInputs{cwd: "/repo", shell: "sh", goos: "darwin", goarch: "arm64", now: time.Now()})
	if !strings.HasPrefix(got, "<context>\n<environment>\n") || !strings.HasSuffix(got, "</context>\n\n") {
		t.Fatalf("context block = %q", got)
	}
	if strings.Contains(got, "<skills>") || strings.Contains(got, "<mcp_servers>") {
		t.Fatalf("empty lists should add no sections:\n%s", got)
	}
}

func TestPrependContextToTextAndParts(t *testing.T) {
	if got := prependContext("hello", "<context>\nx\n</context>\n\n"); got != "<context>\nx\n</context>\n\nhello" {
		t.Fatalf("string content = %q", got)
	}
	parts := []any{map[string]any{"type": "text", "text": "hello"}, map[string]any{"type": "image", "data": "AA=="}}
	got := prependContext(parts, "CTX\n")
	text := mapValue(listValue(got)[0])
	if stringValue(text["text"]) != "CTX\nhello" {
		t.Fatalf("text part = %q", stringValue(text["text"]))
	}
	if len(listValue(got)) != 2 || stringValue(mapValue(listValue(got)[1])["type"]) != "image" {
		t.Fatalf("image part was lost: %#v", got)
	}
}

func TestVisibleUserTextStripsContext(t *testing.T) {
	got := wire.VisibleUserText("<context>\n<environment>\n</environment>\n</context>\n\nFix the parser.\n")
	if got != "Fix the parser." {
		t.Fatalf("visibleUserText = %q", got)
	}
	if got := wire.VisibleUserText("plain prompt"); got != "plain prompt" {
		t.Fatalf("visibleUserText = %q", got)
	}
}

func TestInjectContextSkipsRemindersAndUsesTheFirstUserMessage(t *testing.T) {
	s := &transcript{contextPending: true}
	s.items = []map[string]any{
		{"role": "custom", "content": "primed"},
		{"role": "user", "content": "<system-reminder>\nmail\n</system-reminder>"},
		{"role": "user", "content": "Fix the parser."},
	}
	if !s.injectContextBlock("CTX\n") {
		t.Fatal("context was not injected")
	}
	if got := stringValue(s.items[2]["content"]); got != "CTX\nFix the parser." {
		t.Fatalf("first real user message = %q", got)
	}
	if got := stringValue(s.items[1]["content"]); strings.HasPrefix(got, "CTX") {
		t.Fatalf("system reminder was changed: %q", got)
	}
	if s.contextPending {
		t.Fatal("contextPending stayed true")
	}
}

func TestInjectContextLeavesAnExistingBlock(t *testing.T) {
	s := &transcript{contextPending: true}
	s.items = []map[string]any{{"role": "user", "content": "<context>\nold\n</context>\n\nhello"}}
	if s.injectContextBlock("CTX\n") {
		t.Fatal("context was injected twice")
	}
	if s.contextPending {
		t.Fatal("contextPending stayed true")
	}
}
