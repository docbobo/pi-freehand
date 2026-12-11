package freehand

import (
	"regexp"
	"strconv"
	"strings"
	"sync"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
	sdktui "github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

// bashCall is one bash card the renderers know about. Calls are grouped by the
// user turn that started them: the last finished call of a turn draws the
// summary, the cards before it draw nothing once they finish.
type bashCall struct {
	turn    int
	id      string
	command string
	done    bool
	failed  bool
}

// bashRun folds a turn's bash cards. A card that is done and collapsed draws no
// rows at all (renderShell "self" drops an empty card); the last finished card
// of the turn draws the summary instead. Ctrl+O expands every card back to its
// command and output.
type bashRun struct {
	mu       sync.Mutex
	turn     int
	calls    []*bashCall
	byID     map[string]*bashCall
	invalid  map[string]func()
	summary  map[int]string // turn -> id of the card that draws the summary
}

func newBashRun() *bashRun {
	return &bashRun{byID: map[string]*bashCall{}, invalid: map[string]func(){}, summary: map[int]string{}}
}

func (b *bashRun) reset() {
	b.mu.Lock()
	b.turn = 0
	b.calls = nil
	b.byID = map[string]*bashCall{}
	b.invalid = map[string]func(){}
	b.summary = map[int]string{}
	b.mu.Unlock()
}

// newTurn starts a new group of bash cards.
func (b *bashRun) newTurn() {
	b.mu.Lock()
	b.turn++
	b.mu.Unlock()
}

func (b *bashRun) start(id, command string) {
	if id == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.byID[id]; ok {
		return
	}
	call := &bashCall{turn: b.turn, id: id, command: command}
	b.calls = append(b.calls, call)
	b.byID[id] = call
}

// end marks a call finished. The turn's summary moves to this card, so the card
// that drew the summary before is redrawn without it.
func (b *bashRun) end(id string, failed bool) {
	if id == "" {
		return
	}
	b.mu.Lock()
	call := b.byID[id]
	if call == nil {
		b.mu.Unlock()
		return
	}
	call.done, call.failed = true, failed
	prev := b.summary[call.turn]
	next := b.lastDoneLocked(call.turn)
	b.summary[call.turn] = next
	var redraw []func()
	if prev != "" && prev != next {
		if f := b.invalid[prev]; f != nil {
			redraw = append(redraw, f)
		}
	}
	if f := b.invalid[next]; f != nil {
		redraw = append(redraw, f)
	}
	b.mu.Unlock()
	for _, f := range redraw {
		f()
	}
}

func (b *bashRun) lastDoneLocked(turn int) string {
	last := ""
	for _, call := range b.calls {
		if call.turn == turn && call.done {
			last = call.id
		}
	}
	return last
}

// remember keeps a card's invalidate so a later call can redraw it.
func (b *bashRun) remember(id string, invalidate func()) {
	if id == "" || invalidate == nil {
		return
	}
	b.mu.Lock()
	b.invalid[id] = invalidate
	b.mu.Unlock()
}

// summaryCard reports whether id is the card that draws its turn's summary.
func (b *bashRun) summaryCard(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	call := b.byID[id]
	if call == nil || !call.done {
		return false
	}
	return b.lastDoneLocked(call.turn) == id
}

// turnSummary describes the turn a card belongs to: the commands in it, the
// failed count and whether any call is still running.
func (b *bashRun) turnSummary(id string) (commands []string, failed int, active bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	call := b.byID[id]
	if call == nil {
		return nil, 0, false
	}
	for _, c := range b.calls {
		if c.turn != call.turn {
			continue
		}
		commands = append(commands, c.command)
		if c.failed {
			failed++
		}
		if !c.done {
			active = true
		}
	}
	return commands, failed, active
}

// install registers the renderers and the events that order the cards.
func (b *bashRun) install(e *sdk.Extension) {
	e.SetToolRenderers("bash", sdk.ToolRenderers{
		Shell:  sdk.ToolRenderShellSelf,
		Call:   b.renderCall,
		Result: b.renderResult,
	})
	e.OnEvent(sdk.EventToolExecutionStart, func(_ sdk.Context, data map[string]any) (any, error) {
		if stringValue(data["toolName"]) != "bash" {
			return nil, nil
		}
		command := ""
		if args, ok := data["args"].(map[string]any); ok {
			command = stringValue(args["command"])
		}
		b.start(stringValue(data["toolCallId"]), command)
		return nil, nil
	})
	e.OnEvent(sdk.EventToolExecutionEnd, func(_ sdk.Context, data map[string]any) (any, error) {
		if stringValue(data["toolName"]) != "bash" {
			return nil, nil
		}
		isError, _ := data["isError"].(bool)
		b.end(stringValue(data["toolCallId"]), isError)
		return nil, nil
	})
	e.OnEvent(sdk.EventBeforeAgentStart, func(_ sdk.Context, _ map[string]any) (any, error) {
		b.newTurn()
		return nil, nil
	})
}

func (b *bashRun) renderCall(ctx sdk.Context, args map[string]any, render sdk.ToolRenderContext, width int) ([]string, error) {
	id := render.ToolCallID
	b.remember(id, render.Invalidate)
	return b.callLines(ctx.UITheme(), width, render.OutputPad, id, stringValue(args["command"]), render.Expanded), nil
}

func (b *bashRun) renderResult(ctx sdk.Context, result sdk.ToolRenderResult, options sdk.ToolRenderResultOptions, render sdk.ToolRenderContext, width int) ([]string, error) {
	id := render.ToolCallID
	b.remember(id, render.Invalidate)
	expanded := options.Expanded || render.Expanded
	return b.resultLines(ctx.UITheme(), width, render.OutputPad, id, result.Content, expanded), nil
}

// callLines draws the running card's command. A finished card draws nothing
// while collapsed: its turn's summary stands in for it.
func (b *bashRun) callLines(theme sdk.UITheme, width, pad int, id, command string, expanded bool) []string {
	b.mu.Lock()
	call := b.byID[id]
	b.mu.Unlock()
	if call != nil {
		command = call.command
		if call.done && !expanded {
			return nil
		}
	}
	command = strings.TrimSpace(strings.SplitN(command, "\n", 2)[0])
	if command == "" {
		return nil
	}
	line := theme.Fg("accent", "$ ") + command
	return []string{padding(pad) + sdktui.TruncateToWidth(line, max(1, width-pad), "", false)}
}

// resultLines draws the output only when expanded, and the turn's summary when
// this is the turn's last finished card.
func (b *bashRun) resultLines(theme sdk.UITheme, width, pad int, id string, content []map[string]any, expanded bool) []string {
	if expanded {
		return bashOutputLines(width, pad, content)
	}
	if !b.summaryCard(id) {
		return nil
	}
	commands, failed, active := b.turnSummary(id)
	text := bashSummaryText(commands, failed, active)
	if text == "" {
		return nil
	}
	lines := sdktui.WrapTextWithAnsi(text, max(1, width-pad))
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, padding(pad)+line)
	}
	return out
}

func bashOutputLines(width, pad int, content []map[string]any) []string {
	var text strings.Builder
	for _, block := range content {
		if stringValue(block["type"]) != "text" {
			continue
		}
		if text.Len() > 0 {
			text.WriteString("\n")
		}
		text.WriteString(stringValue(block["text"]))
	}
	body := strings.ReplaceAll(text.String(), "\r\n", "\n")
	if strings.TrimSpace(body) == "" {
		return nil
	}
	lines := strings.Split(strings.TrimRight(body, "\n"), "\n")
	out := make([]string, 0, min(len(lines), 500))
	for i, line := range lines {
		if i >= 500 {
			break
		}
		out = append(out, padding(pad)+sdktui.TruncateToWidth(strings.ReplaceAll(line, "\t", "   "), max(1, width-pad), "", false))
	}
	return out
}

func itoa(n int) string { return strconv.Itoa(n) }

func padding(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat(" ", n)
}

var (
	bashKinds = []struct{ kind, doing, did, one, many string }{
		{"search", "Searching for", "Searched for", "pattern", "patterns"},
		{"read", "Reading", "Read", "file", "files"},
		{"list", "Listing", "Listed", "directory", "directories"},
		{"run", "Running", "Ran", "shell command", "shell commands"},
	}
	bashWritePattern = regexp.MustCompile(`(?m)(?:^|\s)(?:>>?|tee\b|sed\s+(?:-\w+\s+)*-i)|\s-(?:delete|exec)\b`)
)

// bashCommandKind names what a command did, after FreeHand's ui.py.
func bashCommandKind(command string) string {
	if bashWritePattern.MatchString(command) {
		return "run"
	}
	for _, seg := range regexp.MustCompile(`\s*(?:&&|\|\||;|\||\n)\s*`).Split(strings.TrimSpace(command), -1) {
		words := strings.Fields(seg)
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "cd", "export", "set", "source", ".", "pushd", "popd":
			continue
		}
		first := words[0]
		if len(words) >= 2 && words[0] == "git" && words[1] == "grep" {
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
	return "run"
}

// bashSummaryText is "Searched for 11 patterns, read 3 files, listed 5
// directories, ran 14 shell commands", in the present form while a call in the
// turn is still running, and with a failed count when one failed.
func bashSummaryText(commands []string, failed int, active bool) string {
	counts := map[string]int{}
	for _, command := range commands {
		counts[bashCommandKind(command)]++
	}
	var parts []string
	for i, k := range bashKinds {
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
	text := strings.Join(parts, ", ")
	if active {
		text += "…"
	}
	if failed > 0 {
		if text != "" {
			text += " · "
		}
		text += itoa(failed) + " failed"
	}
	return text
}
