package freehand

import (
	"testing"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

// A forced prompt bypasses PiG's section-built prompt, so the handler must
// carry the project's context files itself; otherwise AGENTS.md never reaches
// the model.
func TestAppendExtraSectionsCarriesProjectContext(t *testing.T) {
	options := map[string]any{
		"contextFiles": []any{
			map[string]any{"path": "/repo/AGENTS.md", "content": "Prefer ast-grep."},
			map[string]any{"path": "/repo/CLAUDE.md", "content": "Be brief."},
		},
	}
	want := "ROLE\n\n<project_context>\nProject-specific instructions and guidelines:\n\n" +
		"<project_instructions path=\"/repo/AGENTS.md\">\nPrefer ast-grep.\n</project_instructions>\n\n" +
		"<project_instructions path=\"/repo/CLAUDE.md\">\nBe brief.\n</project_instructions>\n</project_context>"
	if got := appendExtraSections("ROLE", options); got != want {
		t.Fatalf("appendExtraSections = %q, want %q", got, want)
	}
}

func TestAppendExtraSectionsCarriesSDKContextFiles(t *testing.T) {
	options := map[string]any{
		"contextFiles": []sdk.SystemPromptContextFile{{Path: "/repo/AGENTS.md", Content: "rules"}},
	}
	want := "ROLE\n\n<project_context>\nProject-specific instructions and guidelines:\n\n" +
		"<project_instructions path=\"/repo/AGENTS.md\">\nrules\n</project_instructions>\n</project_context>"
	if got := appendExtraSections("ROLE", options); got != want {
		t.Fatalf("appendExtraSections = %q, want %q", got, want)
	}
}

// An extension-authored project_context section wins over the reconstructed one,
// so the handler never sends the project's files twice.
func TestAppendExtraSectionsKeepsAnAuthoredProjectContext(t *testing.T) {
	sections := sdk.SystemPromptSections{{Name: "project_context", Value: "<project_context>\nauthored\n</project_context>"}}
	options := map[string]any{
		"sections":     &sections,
		"contextFiles": []any{map[string]any{"path": "/repo/AGENTS.md", "content": "rules"}},
	}
	want := "ROLE\n\n<project_context>\nauthored\n</project_context>"
	if got := appendExtraSections("ROLE", options); got != want {
		t.Fatalf("appendExtraSections = %q, want %q", got, want)
	}
}

// FreeHand's forced prompt has no cwd section, so the model cannot see where
// commands already start. Carry PiG's section over; without it the model
// anchors every command with a cd prefix.
func TestAppendExtraSectionsCarriesTheWorkingDirectory(t *testing.T) {
	want := "ROLE\n\n<cwd>\n/repo\n</cwd>"
	if got := appendExtraSections("ROLE", map[string]any{"cwd": "/repo"}); got != want {
		t.Fatalf("appendExtraSections = %q, want %q", got, want)
	}
}

func TestAppendExtraSectionsKeepsOneWorkingDirectory(t *testing.T) {
	sections := sdk.SystemPromptSections{{Name: "cwd", Value: "<cwd>\n/authored\n</cwd>"}}
	options := map[string]any{"sections": &sections, "cwd": "/ignored"}
	want := "ROLE\n\n<cwd>\n/authored\n</cwd>"
	if got := appendExtraSections("ROLE", options); got != want {
		t.Fatalf("appendExtraSections = %q, want %q", got, want)
	}
}

func TestAppendExtraSectionsWithoutContextFiles(t *testing.T) {
	if got := appendExtraSections("ROLE", map[string]any{}); got != "ROLE" {
		t.Fatalf("appendExtraSections = %q, want ROLE", got)
	}
}
