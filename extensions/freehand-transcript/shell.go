package transcript

import "strings"

// SplitCdPrefix recognises a command that starts by changing directory and
// then runs something, such as "cd /tmp && ls" or "cd build; make". It returns
// the directory and the remaining command so the thread can show what runs and
// name the directory beside it.
func SplitCdPrefix(command string) (directory, rest string, ok bool) {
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
			// A shell operator ends the word; SplitCdPrefix decides whether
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

// VisibleUserText is the prompt without the harness's <context> block, which
// the thread does not draw.
func VisibleUserText(text string) string {
	if !strings.HasPrefix(text, "<context>") {
		return text
	}
	end := strings.Index(text, "</context>")
	if end < 0 {
		return text
	}
	return strings.TrimSpace(text[end+len("</context>"):])
}
