package freehandui

import (
	wire "example.com/freehand-transcript"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// commandRun is one shell command or codemode script on the thread: what the
// model asked to run, where it ran, and how it ended. The thread asks the run
// for these answers instead of decoding the tool result and the command line
// in its own ways.
type commandRun struct {
	Name    string
	Command string
	Cwd     string
	Result  string
	// Partial is the tail a running tool has streamed so far. It is shown under
	// the command while the run is still going; Result replaces it at the end.
	Partial    string
	Timeout    float64
	HasTimeout bool
	Done       bool
	Error      bool
	Duration   time.Duration
	Started    time.Time
}

// commandMeta is how a run reads in a command row: the clock, the ending, the
// timeout the model set, and a working directory outside the session. The UI
// styles these; it does not derive them.
type commandMeta struct {
	Took       string
	Ending     string
	Timeout    string
	Cwd        string
	StatusRole string
	Failed     bool
}

// failed reports whether the run failed as the thread understands failure:
// PiG marked it an error, or a codemode script's own result says it did not
// finish.
func (r commandRun) failed() bool {
	if r.Error {
		return true
	}
	return r.Name == "codemode" && scriptFailed(r.Result)
}

// display is the command and working directory the thread draws. Bash applies
// a leading cd as the invocation's directory, so the thread shows the command
// that actually runs and names that directory beside it.
func (r commandRun) display(session string) (string, string) {
	if r.Name == "bash" {
		return shownCommand(session, r.Cwd, r.Command)
	}
	return r.Command, r.Cwd
}

// workingDir is the directory the row names, or empty when it is the session
// directory.
func (r commandRun) workingDir(session string) string {
	_, cwd := r.display(session)
	return shownCwd(session, cwd)
}

// tail is the last lines of the run's output, for the preview under a command
// whose output is otherwise folded away. While the run is going it is what the
// tool has streamed; once it is done it is the end of the final output.
func (r commandRun) tail(limit int) []string {
	body := r.Partial
	if r.Done {
		body, _, _ = r.parts()
	}
	body = strings.TrimRight(cleanText(body), "\n")
	if strings.TrimSpace(body) == "" {
		return nil
	}
	lines := strings.Split(body, "\n")
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	return lines
}

// parts is the run's output, whether it succeeded, and the status the tool put
// at the right of the call. A codemode script has its own result shape.
func (r commandRun) parts() (body string, ok bool, status string) {
	if r.Name == "codemode" {
		return codemodeParts(r.Result)
	}
	return bashParts(r.Result)
}

// meta derives every piece of a run's metadata once: the clock, the ending,
// the timeout and the cwd outside the session.
func (r commandRun) meta(session string) commandMeta {
	_, ok, status := r.parts()
	took, ending := "", ""
	if r.Done {
		took, ending = commandStatusParts(status)
	}
	if took == "" && r.Duration > 0 {
		took = formatTook(r.Duration)
	}
	// A running command has no duration yet, and its result will only carry
	// one when it ends. Count from its start so the row shows how long it has
	// been going while it runs.
	if took == "" && !r.Done && !r.Started.IsZero() {
		took = formatTook(time.Since(r.Started))
	}
	role := "dim"
	if !r.Done {
		role = "accent"
	} else if r.failed() || !ok {
		role = "error"
	}
	m := commandMeta{
		Took:       took,
		Ending:     ending,
		Cwd:        r.workingDir(session),
		StatusRole: role,
		Failed:     r.failed(),
	}
	if r.HasTimeout {
		m.Timeout = formatTook(time.Duration(r.Timeout * float64(time.Second)))
	}
	return m
}

// isCommandTool reports whether a call is drawn as a command on the thread:
// bash's shell command, and codemode, which runs tools from a script and is
// shown the same way.
func isCommandTool(name string) bool {
	return name == "bash" || name == "codemode"
}

// scriptFailed reports whether a codemode result says the script did not
// finish, whether or not PiG marked the tool result as an error.
func scriptFailed(result string) bool {
	return strings.HasPrefix(strings.TrimSpace(cleanText(result)), "Script failed")
}

// promptGlyph is the prompt a command line carries: Nerd Font's magnifier for
// a search, its document for a file read, its folder for a directory listing,
// its console for any other shell command, and its code square for a codemode
// script, whose first line stands in for the whole script. A git command gets
// its own mark for the subcommand: diff, commit, branch and merge each have
// one, and every other git subcommand falls back to the plain git mark. The
// GitHub CLI gets the GitHub mark. A command that names a skill's SKILL.md
// gets a book, so a skill load stands out from the reads and searches around
// it. Otherwise the glyph follows the same classification the run summary
// uses, so a search reads as a search in both places, and git grep keeps the
// magnifier. Two spaces keep the command off the glyph's edge.
func promptGlyph(name, command string) string {
	if name == "codemode" {
		return "  "
	}
	if first, _ := commandHead(command); first == "gh" {
		return "  "
	}
	if glyph, ok := gitGlyph(command); ok {
		return glyph
	}
	// A skill load is a file read, but the one whose whole text becomes
	// guidance: the book sets it apart from the reads around it.
	if skillFile(command) {
		return uiSkillGlyph + "  "
	}
	switch commandKind(command) {
	case "search":
		return "󰍉  "
	case "read":
		return "󰈙  "
	case "list":
		return "  "
	default:
		return "󰆍  "
	}
}

// uiSkillGlyph is a book: the prompt a command that reads a skill file
// carries. Skills live as <dir>/skills/<name>/SKILL.md, one file each.
const uiSkillGlyph = "\U000f09d1"

// skillFile reports whether a shell line names a skill's SKILL.md, in the
// Agent Skills layout: <dir>/skills/<name>/SKILL.md. The match is on whole
// words, with quotes trimmed, so a search of the skills tree, a heredoc that
// mentions the layout, a glob over every skill and a write to one do not read
// as a load.
func skillFile(command string) bool {
	if !strings.Contains(command, "SKILL.md") {
		return false
	}
	if writePattern.MatchString(command) {
		return false
	}
	for _, word := range strings.Fields(command) {
		word = strings.Trim(word, "\"';")
		if strings.ContainsAny(word, "*?[") || !strings.HasSuffix(word, "/SKILL.md") {
			continue
		}
		dir := strings.TrimSuffix(word, "/SKILL.md")
		i := strings.LastIndexByte(dir, '/')
		if i < 0 {
			continue
		}
		if dir = dir[:i]; dir == "skills" || strings.HasSuffix(dir, "/skills") {
			return true
		}
	}
	return false
}

// gitGlyph is the prompt a git command line carries. git grep is a search, not
// a git operation, so it falls through to commandKind's magnifier. A command
// with no subcommand, or one whose subcommand this does not know, gets the
// plain git mark.
func gitGlyph(command string) (string, bool) {
	if first, _ := commandHead(command); first != "git" {
		return "", false
	}
	sub := gitSubcommand(command)
	switch sub {
	case "diff":
		return "  ", true
	case "commit":
		return "  ", true
	case "branch":
		return "  ", true
	case "merge":
		return "  ", true
	case "grep":
		return "", false
	default:
		return "  ", true
	}
}

// commandLanguage names the language a command line is written in: shell for
// bash, JavaScript for a codemode script.
func commandLanguage(name string) string {
	if name == "codemode" {
		return "javascript"
	}
	return "bash"
}

// bashParts split a bash result into its output, whether it succeeded, and
// the status FreeHand puts at the right of the call ("2.0s", "exit 1 · 2.0s").
func bashParts(result string) (body string, ok bool, status string) {
	result = strings.TrimRight(result, "\n")
	tail := result
	if i := strings.LastIndex(result, "\n"); i >= 0 {
		if candidate := result[i+1:]; strings.HasPrefix(strings.TrimSpace(candidate), "[") {
			body, tail = result[:i], candidate
		}
	}
	if !strings.HasPrefix(strings.TrimSpace(tail), "[") {
		return result, false, ""
	}
	fields := strings.Split(strings.Trim(strings.TrimSpace(tail), "[]"), ", ")
	if len(fields) == 0 {
		return body, false, ""
	}
	ok = fields[0] == "exit 0"
	if ok {
		fields = fields[1:]
	}
	return body, ok, strings.Join(fields, " · ")
}

// codemodeParts split a codemode result into its output, whether the script
// completed, and the status at the right of the call ("0.1s", "failed · 0.1s").
// The result opens with "Script completed" or "Script failed", a wall time,
// then the output after "Output:". A script that fails keeps the partial
// output and its "Script error:" tail, which is what the thread shows.
func codemodeParts(result string) (body string, ok bool, status string) {
	lines := strings.Split(strings.TrimRight(cleanText(result), "\n"), "\n")
	head := strings.TrimSpace(lines[0])
	if !strings.HasPrefix(head, "Script completed") && !strings.HasPrefix(head, "Script failed") {
		return strings.TrimRight(cleanText(result), "\n"), false, ""
	}
	ok = strings.HasPrefix(head, "Script completed")
	wall := ""
	start := 1
	for start < len(lines) {
		trimmed := strings.TrimSpace(lines[start])
		fields := strings.Fields(trimmed)
		if len(fields) == 4 && fields[0] == "Wall" && fields[1] == "time" && fields[3] == "seconds" {
			wall = fields[2] + "s"
			start++
			continue
		}
		if trimmed == "Output:" {
			start++
		}
		break
	}
	body = strings.TrimLeft(strings.TrimRight(strings.Join(lines[start:], "\n"), "\n"), "\n")
	status = wall
	if !ok {
		status = "failed"
		if wall != "" {
			status += " · " + wall
		}
	}
	return body, ok, status
}

// commandStatusParts split a bash or codemode status into how long the
// command ran and how it ended: "2.0s", "exit 1 · 2.0s", "failed · 0.1s" or
// "killed after 120s timeout". A field that is only a duration is the former;
// every other field is the latter.
func commandStatusParts(status string) (took, ending string) {
	for _, part := range strings.Split(status, " · ") {
		if part == "" {
			continue
		}
		if durationStatus.MatchString(part) {
			took = part
			continue
		}
		ending = strings.TrimPrefix(part, "exit ")
	}
	return took, ending
}

// shownCommand is the bash command and working directory the thread draws. The
// tool treats a leading "cd DIR &&" or "cd DIR;" as the invocation's directory,
// so the thread shows the rest of the command and lets shownCwd name the
// directory beside it instead of echoing a cd that bash will not run. Like
// shownCwd it is called once per command on every frame, so it compares paths
// and does not stat them.
func shownCommand(session, requested, command string) (string, string) {
	target, rest, ok := wire.SplitCdPrefix(command)
	if !ok {
		return command, requested
	}
	base, err := cwdPath(session, requested)
	if err != nil {
		return command, requested
	}
	directory, err := cwdPath(base, target)
	if err != nil {
		return command, requested
	}
	return rest, directory
}

// shownCwd names a tool call's cwd for the thread: the session directory is
// implicit and empty, a directory under it reads relative to it, and anything
// else stays as the model wrote it. It is called once per command on every
// frame, so it compares paths and does not stat them.
func shownCwd(session, dir string) string {
	if dir == "" || session == "" {
		return dir
	}
	resolved := dir
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(session, resolved)
	}
	resolved = filepath.Clean(resolved)
	if resolved == filepath.Clean(session) {
		return ""
	}
	if rel, err := filepath.Rel(session, resolved); err == nil &&
		rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return rel
	}
	return dir
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

var (
	uiKinds = []struct{ kind, doing, did, one, many string }{
		{"search", "Searching for", "Searched for", "pattern", "patterns"},
		{"read", "Reading", "Read", "file", "files"},
		{"list", "Listing", "Listed", "directory", "directories"},
		{"run", "Running", "Ran", "shell command", "shell commands"},
		{"script", "Running", "Ran", "script", "scripts"},
	}
	writePattern = regexp.MustCompile(`(?m)(?:^|\s)(?:>>?|tee\b|sed\s+(?:-\w+\s+)*-i)|\s-(?:delete|exec)\b`)
	// commandSplit breaks a shell line at its operators. It is a package
	// variable, not a MustCompile in commandKind: the folded run summary calls
	// commandKind once per command on every frame, and compiling there cost
	// more than the classification itself.
	commandSplit = regexp.MustCompile(`\s*(?:&&|\|\||;|\||\n)\s*`)
)

// commandHead names the first command in a shell line, skipping the directory
// changes and environment assignments that only set up the commands after
// them. The second word is empty when the command has no argument.
func commandHead(command string) (first, second string) {
	for _, seg := range commandSplit.Split(strings.TrimSpace(command), -1) {
		words := strings.Fields(seg)
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "cd", "export", "set", "source", ".", "pushd", "popd":
			continue
		}
		if len(words) >= 2 {
			return words[0], words[1]
		}
		return words[0], ""
	}
	return "", ""
}

// gitSubcommand names the git subcommand in a shell line, skipping git's
// global options and the arguments they take. It is empty when the line is not
// a git command or carries no subcommand.
func gitSubcommand(command string) string {
	first, _ := commandHead(command)
	if first != "git" {
		return ""
	}
	for _, seg := range commandSplit.Split(strings.TrimSpace(command), -1) {
		words := strings.Fields(seg)
		if len(words) == 0 || words[0] != "git" {
			continue
		}
		for i := 1; i < len(words); i++ {
			word := words[i]
			if strings.HasPrefix(word, "-") {
				switch word {
				case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env":
					i++
				}
				continue
			}
			return word
		}
		return ""
	}
	return ""
}

func commandKind(command string) string {
	if writePattern.MatchString(command) {
		return "run"
	}
	first, second := commandHead(command)
	if first == "git" && second == "grep" {
		first = "git grep"
	}
	switch first {
	case "grep", "rg", "ag", "ack", "find", "fd", "git grep":
		return "search"
	case "cat", "head", "tail", "less", "more", "nl", "wc", "bat":
		return "read"
	case "ls", "tree", "du", "exa", "eza":
		return "list"
	default:
		return "run"
	}
}

func summaryText(commands []string, active bool) string {
	return summaryTextWithTools(commands, 0, 0, active)
}

// summaryTextWithTools names a folded run: the shell commands sorted into
// FreeHand's kinds, the codemode scripts that ran beside them, and the other
// tools used in the same breath.
func summaryTextWithTools(commands []string, scripts, other int, active bool) string {
	counts := map[string]int{}
	for _, command := range commands {
		counts[commandKind(command)]++
	}
	counts["script"] += scripts
	var parts []string
	for i, k := range uiKinds {
		n := counts[k.kind]
		if n == 0 {
			continue
		}
		verb := k.did
		if active {
			verb = k.doing
		}
		if i > 0 && len(parts) > 0 {
			verb = strings.ToLower(verb[:1]) + verb[1:]
		}
		word := k.one
		if n != 1 {
			word = k.many
		}
		parts = append(parts, verb+" "+itoa(n)+" "+word)
	}
	if other > 0 {
		verb := "Used"
		if active {
			verb = "Using"
		}
		if len(parts) > 0 {
			verb = strings.ToLower(verb[:1]) + verb[1:]
		}
		word := "tool"
		if other != 1 {
			word = "tools"
		}
		parts = append(parts, verb+" "+itoa(other)+" "+word)
	}
	text := strings.Join(parts, ", ")
	if active {
		text += "…"
	}
	return text
}

func itoa(n int) string { return strconv.Itoa(n) }
