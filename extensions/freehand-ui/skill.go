package freehandui

import (
	"regexp"
	"strings"
)

// PiG delivers a skill activation twice: the typed "/skill:name words" and the
// expanded "<skill name=...>...</skill>" message the session echoes back. Both
// canonicalize to the band the thread draws — the book glyph, the skill's name
// and the words the person added — so addUser sees one prompt, not two.
var (
	skillCommand = regexp.MustCompile(`^/skill:([^\s]+)\s*(.*)$`)
	skillBlock   = regexp.MustCompile(`(?s)^<skill name="([^"]+)"[^>]*>.*?</skill>\s*(.*)$`)
)

func skillPrompt(text string) string {
	if m := skillCommand.FindStringSubmatch(text); m != nil {
		return strings.TrimSpace(uiSkillGlyph + " " + m[1] + " " + m[2])
	}
	if m := skillBlock.FindStringSubmatch(text); m != nil {
		return strings.TrimSpace(uiSkillGlyph + " " + m[1] + " " + m[2])
	}
	return text
}
