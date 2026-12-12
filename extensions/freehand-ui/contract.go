package freehandui

// This file holds the small part of the harness's vocabulary the UI needs to
// read its output. The two extensions are separate Go modules, so these are
// copies, not imports: the transcript file is the interface between them.
// Keep the transcript names and the cd-prefix parser in step with
// extensions/freehand/transcript.go and extensions/freehand/bash_tool.go.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

const (
	transcriptName = "freehand-transcript.jsonl"
	noteType       = "freehand-note"
	meterType      = "freehand-meter"
)

// transcriptPath is the file the harness writes and the UI replays. It follows
// the session file, so a resumed session reads the same thread.
func transcriptPath(ctx sdk.Context) string {
	if file, err := ctx.GetSessionFile(); err == nil && file != nil && *file != "" {
		base := strings.TrimSuffix(filepath.Base(*file), ".jsonl")
		return filepath.Join(filepath.Dir(*file), base+"."+transcriptName)
	}
	return filepath.Join(os.TempDir(), "freehand-pig", fmt.Sprintf("%d-%s", os.Getpid(), transcriptName))
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

func mapValue(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

func numberValue(value any) (float64, bool) {
	switch number := value.(type) {
	case float64:
		return number, true
	case float32:
		return float64(number), true
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	case json.Number:
		parsed, err := number.Float64()
		return parsed, err == nil
	}
	return 0, false
}

func numberOrZero(value any) float64 {
	number, _ := numberValue(value)
	return number
}

// cwdPath joins a requested directory onto the session's and expands a leading
// ~, without looking at the filesystem. The bash tool resolves the directory
// it runs in; the thread uses the same rules only to compare paths.
func cwdPath(session, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return session, nil
	}
	if requested == "~" || strings.HasPrefix(requested, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("cwd %q: %v", requested, err)
		}
		requested = filepath.Join(home, strings.TrimPrefix(requested, "~"))
	}
	directory := requested
	if !filepath.IsAbs(directory) {
		directory = filepath.Join(session, directory)
	}
	return filepath.Clean(directory), nil
}

// splitCdPrefix recognises a command that starts by changing directory and
// then runs something, such as "cd /tmp && ls" or "cd build; make". It returns
// the directory and the remaining command so the thread can show what runs and
// name the directory beside it.
func splitCdPrefix(command string) (directory, rest string, ok bool) {
	remaining := strings.TrimLeft(command, " \t\r\n")
	if !strings.HasPrefix(remaining, "cd") {
		return "", "", false
	}
	after := remaining[2:]
	if after == "" || !shellSpace(after[0]) {
		return "", "", false
	}
	remaining = strings.TrimLeft(after, " \t\r\n")
	word, width, ok := shellWord(remaining)
	if !ok || strings.HasPrefix(word, "-") {
		return "", "", false
	}
	remaining = strings.TrimLeft(remaining[width:], " \t\r\n")
	switch {
	case strings.HasPrefix(remaining, "&&"):
		remaining = remaining[2:]
	case strings.HasPrefix(remaining, ";"):
		remaining = remaining[1:]
	default:
		return "", "", false
	}
	remaining = trimLineContinuations(remaining)
	if remaining == "" {
		return "", "", false
	}
	return word, remaining, true
}

func shellSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

// trimLineContinuations removes the whitespace and backslash-newline pairs
// that may sit between a "cd ... &&" and the command it guards.
func trimLineContinuations(text string) string {
	for {
		text = strings.TrimLeft(text, " \t\r\n")
		if strings.HasPrefix(text, "\\\n") {
			text = text[2:]
			continue
		}
		return text
	}
}

// shellWord reads one shell word from the start of text, removing quotes and
// backslash escapes. It reports the width of the source text it consumed and
// refuses any word whose value would depend on expansion.
func shellWord(text string) (word string, width int, ok bool) {
	var b strings.Builder
	wordStart, quotedFirst := true, false
	for width < len(text) {
		c := text[width]
		if shellSpace(c) {
			break
		}
		switch c {
		case '\'':
			end := strings.IndexByte(text[width+1:], '\'')
			if end < 0 {
				return "", 0, false
			}
			if wordStart {
				quotedFirst = true
			}
			b.WriteString(text[width+1 : width+1+end])
			width += end + 2
		case '"':
			width++
			if wordStart {
				quotedFirst = true
			}
			for {
				if width >= len(text) {
					return "", 0, false
				}
				c := text[width]
				if c == '"' {
					width++
					break
				}
				if c == '$' || c == '`' {
					return "", 0, false
				}
				if c == '\\' {
					if width+1 >= len(text) {
						return "", 0, false
					}
					next := text[width+1]
					if next != '"' && next != '\\' && next != '$' && next != '`' && next != '\n' {
						return "", 0, false
					}
					if next != '\n' {
						b.WriteByte(next)
					}
					width += 2
					continue
				}
				b.WriteByte(c)
				width++
			}
		case '\\':
			if width+1 >= len(text) || text[width+1] == '\n' {
				return "", 0, false
			}
			if wordStart {
				quotedFirst = false
			}
			b.WriteByte(text[width+1])
			width += 2
		case '&', '|', ';', '<', '>':
			// A shell operator ends the word; splitCdPrefix decides whether
			// the one that follows is a separator it understands.
			goto done
		default:
			if c == '$' || c == '`' || c == '*' || c == '?' || c == '[' || c == ']' ||
				c == '{' || c == '}' || c == '(' || c == ')' {
				return "", 0, false
			}
			if wordStart {
				if c == '#' {
					// A word starting with # is a comment, not a directory.
					return "", 0, false
				}
				if c == '~' && width+1 < len(text) && text[width+1] != '/' {
					// Only ~ and ~/... expand; ~user is left to bash.
					return "", 0, false
				}
			} else if c == '~' {
				return "", 0, false
			}
			b.WriteByte(c)
			width++
		}
		wordStart = false
	}
done:
	word = b.String()
	if word == "" {
		return "", 0, false
	}
	// A quoted leading tilde names a literal directory called ~, not the
	// home directory, so do not hand it to cwdPath.
	if quotedFirst && strings.HasPrefix(word, "~") {
		return "", 0, false
	}
	return word, width, true
}

// visibleUserText is the prompt without the harness's <context> block, which
// the thread does not draw.
func visibleUserText(text string) string {
	if !strings.HasPrefix(text, "<context>") {
		return text
	}
	end := strings.Index(text, "</context>")
	if end < 0 {
		return text
	}
	return strings.TrimSpace(text[end+len("</context>"):])
}
