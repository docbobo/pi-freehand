package freehand

import (
	"encoding/json"
	"hash/fnv"
	"os"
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
	// aborted marks a call PiG ended because the user stopped the run; it is
	// not a command failure, and the turn closes as Interrupted.
	aborted bool
	// output is the result text, kept so the turn's block can draw every
	// finished command's output in the expanded view from one card.
	output     string
	outputLang string
	// tailSig is the signature of the live output last drawn for a running
	// call, so the ticker redraws only when the command wrote something.
	tailSig uint64
}

// bashRun folds a turn's bash cards. A card that is done and collapsed draws no
// rows at all (renderShell "self" drops an empty card); the last finished card
// of the turn draws the summary instead. Ctrl+O expands every card back to its
// command and output.
type bashRun struct {
	mu      sync.Mutex
	turn    int
	calls   []*bashCall
	byID    map[string]*bashCall
	invalid map[string]func()
	summary map[int]string // turn -> id of the card that draws the summary
	// cache holds highlighted lines, keyed by card, theme, language and a hash
	// of the code. A card redraws on every invalidation; the host's highlighter
	// is not meant to run on the same text twice.
	cache map[string][]string
	// finished marks a turn whose run ended: only then does its block close
	// with the summary elbow, so the block stays open while the model works.
	finished map[int]bool
	// tailStop drives the ticker that shows a running command's last lines;
	// it is nil when no ticker is running.
	tailStop chan struct{}
	// ctxs keeps the context each card drew with. The ticker checks it before
	// redrawing: after a session replacement or reload the old context is
	// stale, and asking the host to render with it panics.
	ctxs map[string]sdk.Context
}

func newBashRun() *bashRun {
	return &bashRun{byID: map[string]*bashCall{}, invalid: map[string]func(){}, summary: map[int]string{}, cache: map[string][]string{}, finished: map[int]bool{}, ctxs: map[string]sdk.Context{}}
}

func (b *bashRun) reset() {
	b.mu.Lock()
	stop := b.tailStop
	b.tailStop = nil
	b.turn = 0
	b.calls = nil
	b.byID = map[string]*bashCall{}
	b.invalid = map[string]func(){}
	b.ctxs = map[string]sdk.Context{}
	b.summary = map[int]string{}
	b.cache = map[string][]string{}
	b.finished = map[int]bool{}
	b.mu.Unlock()
	if stop != nil {
		close(stop)
	}
}

// seedTranscript rebuilds the fold state from a FreeHand transcript, so a
// resumed session draws its history in the same blocks as the live one: each
// user message starts a turn, each bash call joins it, and a tool result
// finishes the call. A fresh session has no transcript and seeds nothing.
func (b *bashRun) seedTranscript(path string) {
	body, err := os.ReadFile(path)
	if err != nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	turn := 0
	turns := map[int]bool{}
	for _, line := range strings.Split(string(body), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		switch stringValue(entry["role"]) {
		case "user":
			turn++
		case "assistant":
			for _, raw := range listValue(entry["content"]) {
				block, _ := raw.(map[string]any)
				if stringValue(block["type"]) != "toolCall" || stringValue(block["name"]) != "bash" {
					continue
				}
				id := stringValue(block["id"])
				if id == "" {
					continue
				}
				if _, seen := b.byID[id]; seen {
					continue
				}
				args, _ := block["arguments"].(map[string]any)
				call := &bashCall{turn: turn, id: id, command: stringValue(args["command"])}
				b.calls = append(b.calls, call)
				b.byID[id] = call
			}
		case "toolResult":
			if call := b.byID[stringValue(entry["toolCallId"])]; call != nil {
				failed, _ := entry["isError"].(bool)
				call.done = true
				call.aborted = resultAborted(entry)
				call.failed = failed && !call.aborted
			}
		}
	}
	if turn > b.turn {
		b.turn = turn
	}
	for _, call := range b.calls {
		turns[call.turn] = true
	}
	b.summary = map[int]string{}
	for t := range turns {
		b.summary[t] = b.lastDoneLocked(t)
		b.finished[t] = true
	}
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
	if _, ok := b.byID[id]; ok {
		b.mu.Unlock()
		return
	}
	call := &bashCall{turn: b.turn, id: id, command: command}
	b.calls = append(b.calls, call)
	b.byID[id] = call
	// The block draws running commands as rows, so it has to redraw when one
	// starts: otherwise the card of the running command would draw itself and
	// leave the host's blank row inside the tree.
	redraw := b.invalid[b.blockCardLocked(call.turn)]
	b.mu.Unlock()
	if redraw != nil {
		redraw()
	}
	// A running command writes its output while the UI waits, so a ticker
	// redraws the block with the last lines until the call ends.
	b.watchTail()
}

// blockCardLocked is the card that draws the turn's rows: its last finished
// call, or the first call still running before anything has finished.
func (b *bashRun) blockCardLocked(turn int) string {
	last, first := "", ""
	for _, call := range b.calls {
		if call.turn != turn {
			continue
		}
		if first == "" {
			first = call.id
		}
		if call.done {
			last = call.id
		}
	}
	if last != "" {
		return last
	}
	return first
}

// blockCard is the card that draws the call's turn.
func (b *bashRun) blockCard(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	call := b.byID[id]
	if call == nil {
		return ""
	}
	return b.blockCardLocked(call.turn)
}

// end marks a call finished. The turn's summary moves to this card, so the card
// that drew the summary before is redrawn without it.
func (b *bashRun) end(id string, failed, aborted bool) {
	if id == "" {
		return
	}
	b.mu.Lock()
	call := b.byID[id]
	if call == nil {
		b.mu.Unlock()
		return
	}
	oldBlock := b.blockCardLocked(call.turn)
	call.done, call.aborted = true, aborted
	call.failed = failed && !aborted
	prev := b.summary[call.turn]
	next := b.lastDoneLocked(call.turn)
	b.summary[call.turn] = next
	newBlock := b.blockCardLocked(call.turn)
	var redraw []func()
	for _, id := range []string{oldBlock, prev, next, newBlock} {
		if id != "" {
			if f := b.invalid[id]; f != nil {
				redraw = append(redraw, f)
			}
		}
	}
	b.mu.Unlock()
	for _, f := range redraw {
		f()
	}
	b.stopTail()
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

// resultAborted reports whether a bash result was cut short: our bash tool
// marks a process it killed on an aborted context with details.killed, and a
// result PiG itself aborts carries its notice in the text.
func resultAborted(result map[string]any) bool {
	if details, ok := result["details"].(map[string]any); ok {
		if killed, _ := details["killed"].(bool); killed {
			return true
		}
	}
	return abortedResult(resultContentText(result["content"]))
}

// abortedResult reports whether a tool result is PiG's abort notice.
func abortedResult(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasPrefix(text, "Operation aborted") || strings.HasPrefix(text, "Aborted after ")
}

// resultContentText joins the text blocks of a result content value.
func resultContentText(content any) string {
	var parts []string
	for _, raw := range listValue(content) {
		if block, ok := raw.(map[string]any); ok && stringValue(block["type"]) == "text" {
			parts = append(parts, stringValue(block["text"]))
		}
	}
	return strings.Join(parts, "\n")
}

// currentTurnAborted reports whether the running turn has an aborted call,
// which closes the turn's block with the Interrupted line.
func (b *bashRun) currentTurnAborted() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.calls {
		if c.turn == b.turn && c.aborted {
			return true
		}
	}
	return false
}

// turnAborted reports whether any call in the card's turn was aborted.
func (b *bashRun) turnAborted(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	call := b.byID[id]
	if call == nil {
		return false
	}
	for _, c := range b.calls {
		if c.turn == call.turn && c.aborted {
			return true
		}
	}
	return false
}

// turnFinished reports whether the card's turn has ended.
func (b *bashRun) turnFinished(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	call := b.byID[id]
	if call == nil {
		return true
	}
	return b.finished[call.turn]
}

// endTurn closes the current turn and redraws its summary card, so the block
// gains its elbow only once the run is over.
func (b *bashRun) endTurn() {
	b.mu.Lock()
	turn := b.turn
	b.finished[turn] = true
	var redraw func()
	if id := b.summary[turn]; id != "" {
		redraw = b.invalid[id]
	}
	b.mu.Unlock()
	if redraw != nil {
		redraw()
	}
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

// turnCalls returns the turn's bash calls in order.
func (b *bashRun) turnCalls(id string) []*bashCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	call := b.byID[id]
	if call == nil {
		return nil
	}
	out := make([]*bashCall, 0, len(b.calls))
	for _, c := range b.calls {
		if c.turn == call.turn {
			out = append(out, c)
		}
	}
	return out
}

// command returns the card's command.
func (b *bashRun) command(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if call := b.byID[id]; call != nil {
		return call.command
	}
	return ""
}

// highlighted returns the host-highlighted lines for code, or nil when there
// is no language or the code is too large to be worth a highlight. Results are
// cached: the renderers run again for every invalidation of the card.
func (b *bashRun) highlighted(key, themeName, code, lang string) []string {
	if lang == "" || code == "" || len(code) > 60000 {
		return nil
	}
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(code))
	key += "\x00" + themeName + "\x00" + lang + "\x00" + strconv.FormatUint(uint64(hash.Sum32()), 16)
	b.mu.Lock()
	if lines, ok := b.cache[key]; ok {
		b.mu.Unlock()
		return lines
	}
	b.mu.Unlock()
	lines := sdk.HighlightCode(code, lang)
	if len(lines) == 0 {
		return nil
	}
	b.mu.Lock()
	if len(b.cache) >= 64 {
		b.cache = map[string][]string{}
	}
	b.cache[key] = lines
	b.mu.Unlock()
	return lines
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
		result, _ := data["result"].(map[string]any)
		b.end(stringValue(data["toolCallId"]), isError, resultAborted(result))
		return nil, nil
	})
	e.OnEvent(sdk.EventBeforeAgentStart, func(_ sdk.Context, _ map[string]any) (any, error) {
		b.newTurn()
		return nil, nil
	})
	e.OnEvent(sdk.EventSessionShutdown, func(_ sdk.Context, _ map[string]any) (any, error) {
		b.haltTail()
		return nil, nil
	})
}

func (b *bashRun) renderCall(ctx sdk.Context, args map[string]any, render sdk.ToolRenderContext, width int) ([]string, error) {
	id := render.ToolCallID
	b.rememberCtx(id, ctx)
	b.remember(id, render.Invalidate)
	theme, ok := activeTheme(ctx)
	if !ok {
		return nil, nil
	}
	return b.callLines(theme, width, render.OutputPad, id, stringValue(args["command"])), nil
}

func (b *bashRun) renderResult(ctx sdk.Context, result sdk.ToolRenderResult, options sdk.ToolRenderResultOptions, render sdk.ToolRenderContext, width int) ([]string, error) {
	id := render.ToolCallID
	b.rememberCtx(id, ctx)
	b.remember(id, render.Invalidate)
	expanded := options.Expanded || render.Expanded
	command := stringValue(render.Args["command"])
	lang := strings.ToLower(strings.TrimSpace(stringValue(render.Args["lang"])))
	theme, ok := activeTheme(ctx)
	if !ok {
		return nil, nil
	}
	return b.resultLines(theme, width, render.OutputPad, id, command, lang, result.Content, expanded), nil
}

// activeTheme returns the card's theme, or false once the context is stale.
// A ticker can arm a render just as the user replaces or reloads the session;
// the host then asks for that old card with its captured context, which the
// SDK refuses. Drawing nothing is better than one recovered panic per frame.
func activeTheme(ctx sdk.Context) (theme sdk.UITheme, ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	return ctx.UITheme(), true
}

// rememberCtx keeps the card's context for the ticker.
func (b *bashRun) rememberCtx(id string, ctx sdk.Context) {
	if id == "" {
		return
	}
	b.mu.Lock()
	if b.ctxs == nil {
		b.ctxs = map[string]sdk.Context{}
	}
	b.ctxs[id] = ctx
	b.mu.Unlock()
}

// callLines draws a running card's command only while no other card can draw
// the block. Once the turn has a finished call, the block card draws the
// running commands too, so the host's blank row never falls inside the tree.
func (b *bashRun) callLines(theme sdk.UITheme, width, pad int, id, command string) []string {
	b.mu.Lock()
	call := b.byID[id]
	if call == nil {
		b.mu.Unlock()
		if command == "" {
			return nil
		}
		return []string{b.commandLine(theme, width, pad, "cmd:"+id, command, "accent")}
	}
	block := b.blockCardLocked(call.turn)
	var running []*bashCall
	for _, c := range b.calls {
		if c.turn == call.turn && !c.done {
			running = append(running, c)
		}
	}
	b.mu.Unlock()
	if call.done || block != id {
		return nil
	}
	// Nothing has finished yet: this first running card draws the run's open
	// commands, without the pipe spacers that close a finished row.
	out := make([]string, 0, len(running))
	for _, c := range running {
		out = append(out, b.commandLine(theme, width, pad, "cmd:"+c.id, c.command, "accent"))
		out = append(out, b.tailLines(theme, width, pad, c.id)...)
	}
	return out
}

// resultLines stores the output and lets the turn's last finished card draw
// the block: commands, and the outputs too when the view is expanded.
func (b *bashRun) resultLines(theme sdk.UITheme, width, pad int, id, command, lang string, content []map[string]any, expanded bool) []string {
	b.setOutput(id, command, lang, content)
	if !b.summaryCard(id) {
		return nil
	}
	return b.turnBlock(theme, width, pad, id, expanded)
}

// bashBlockMaxLines bounds one expanded block, so a turn of large outputs does
// not rebuild thousands of rows on every frame.
const bashBlockMaxLines = 2000

// turnBlock draws the turn's finished calls as one FreeHand tree block. The
// host adds a blank row above every card; drawing every row from one card is
// what keeps the tree unbroken.
func (b *bashRun) turnBlock(theme sdk.UITheme, width, pad int, id string, expanded bool) []string {
	var out []string
	cut := false
	for _, call := range b.turnCalls(id) {
		if expanded && len(out) >= bashBlockMaxLines {
			cut = true
			break
		}
		if !call.done {
			// Running calls stay in the block so no card draws a row of its
			// own, which would bring the host's blank row into the tree.
			out = append(out, b.commandLine(theme, width, pad, "run:"+call.id, call.command, "accent"))
			out = append(out, b.tailLines(theme, width, pad, call.id)...)
			continue
		}
		out = append(out, b.commandLine(theme, width, pad, "blk:"+call.id, call.command, "dim"))
		if expanded {
			out = append(out, b.outputLines(theme, width, pad, call)...)
		}
		out = append(out, padding(pad)+theme.Fg("dim", bashPipe))
	}
	if cut {
		out = append(out, padding(pad)+theme.Fg("dim", "\u2026 output truncated"))
	}
	if b.turnAborted(id) {
		// The user stopped the run: no tick and no invented count, just the
		// FreeHand prompt to redirect the model.
		mark := padding(pad) + theme.Fg("dim", bashElbow) + " "
		out = append(out, mark+theme.Fg("accent", "Interrupted")+theme.Fg("dim", " · tell the model what to do instead"))
		return out
	}
	if !b.turnFinished(id) {
		return out // still running: the block stays open
	}
	commands, failed, active := b.turnSummary(id)
	text := bashSummaryText(commands, failed, active)
	if text == "" {
		return nil
	}
	// The turn closes with a dim elbow, a green tick and, when anything
	// failed, the failed count in the error color.
	mark := padding(pad) + theme.Fg("dim", bashElbow) + " " + theme.Fg("success", "\u2713") + " "
	styled := theme.Fg("dim", text)
	if idx := strings.LastIndex(text, " \u00b7 "); idx >= 0 && strings.HasSuffix(text, " failed") {
		styled = theme.Fg("dim", text[:idx]+" \u00b7 ") + theme.Fg("error", text[idx+3:])
	}
	lines := sdktui.WrapTextWithAnsi(styled, max(1, width-sdktui.VisibleWidth(mark)))
	for i, line := range lines {
		if i == 0 {
			out = append(out, mark+line)
			continue
		}
		out = append(out, strings.Repeat(" ", sdktui.VisibleWidth(mark))+line)
	}
	return out
}

// setOutput keeps the card's result text for the turn block.
func (b *bashRun) setOutput(id, command, lang string, content []map[string]any) {
	body := strings.TrimRight(strings.ReplaceAll(bashResultText(content), "\r\n", "\n"), "\n")
	if len(body) > 60000 {
		body = body[:60000]
		if i := strings.LastIndexByte(body, '\n'); i > 0 {
			body = body[:i]
		}
	}
	if strings.TrimSpace(body) == "" {
		return // a redraw without content keeps what the result drew
	}
	b.mu.Lock()
	if call := b.byID[id]; call != nil {
		call.output, call.outputLang = body, lang
		if call.command == "" {
			call.command = command
		}
	}
	b.mu.Unlock()
}

// commandLine is "├─ $ command", syntax-highlighted, cut to the width.
func (b *bashRun) commandLine(theme sdk.UITheme, width, pad int, key, command, token string) string {
	commandText := ""
	if highlighted := b.highlighted(key, theme.Name, command, "bash"); len(highlighted) > 0 {
		commandText = highlighted[0]
	} else {
		commandText = strings.TrimSpace(strings.SplitN(command, "\n", 2)[0])
	}
	line := padding(pad) + theme.Fg("dim", bashBranch) + " " + theme.Fg(token, "$ ") + commandText
	return sdktui.TruncateToWidth(line, width, "", false)
}

func bashResultText(content []map[string]any) string {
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
	return text.String()
}

// tailLines draws the last rows a running command wrote, in the same shape as
// a finished command's output so the block does not jump when it completes.
func (b *bashRun) tailLines(theme sdk.UITheme, width, pad int, id string) []string {
	tail := liveTailFor(id)
	if tail == nil {
		return nil
	}
	lines := tail.lastLines(3)
	if len(lines) == 0 {
		return nil
	}
	prefix := padding(pad) + theme.Fg("dim", bashPipe) + "    "
	prefixW := sdktui.VisibleWidth(prefix)
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.ReplaceAll(line, "\t", "   ")
		out = append(out, prefix+theme.Fg("dim", sdktui.TruncateToWidth(line, max(1, width-prefixW), "", false)))
	}
	return out
}

// outputLines draws one call's result. The language comes from the call when
// the model named one, else from the command: a file it read, a diff, JSON.
func (b *bashRun) outputLines(theme sdk.UITheme, width, pad int, call *bashCall) []string {
	body := call.output
	if strings.TrimSpace(body) == "" {
		return nil
	}
	lang := call.outputLang
	if lang == "" {
		lang = bashOutputLanguage(call.command)
	}
	lines := b.highlighted("out:"+call.id, theme.Name, body, lang)
	if len(lines) == 0 {
		lines = strings.Split(strings.ReplaceAll(body, "\t", "   "), "\n")
	}
	prefix := padding(pad) + theme.Fg("dim", bashPipe) + "    "
	prefixW := sdktui.VisibleWidth(prefix)
	out := make([]string, 0, min(len(lines), 500))
	for i, line := range lines {
		if i >= 500 {
			break
		}
		out = append(out, prefix+sdktui.TruncateToWidth(line, max(1, width-prefixW), "", false))
	}
	return out
}

// bashOutputLanguage guesses the language of a command's output. A producer
// of structured output anywhere in the pipeline decides (jq, --json, -o
// json/yaml, docker inspect); otherwise the first stage does: a diff, or the
// file a reader read. A match listing (rg, grep) or unknown output stays plain.
func bashOutputLanguage(command string) string {
	segments := strings.Split(strings.ReplaceAll(command, "\n", "|"), "|")
	for _, segment := range segments {
		if lang := structuredOutputLanguage(strings.Fields(segment)); lang != "" {
			return lang
		}
	}
	words := strings.Fields(strings.TrimSpace(segments[0]))
	if len(words) == 0 {
		return ""
	}
	switch words[0] {
	case "git":
		if len(words) < 2 {
			return ""
		}
		switch words[1] {
		case "diff", "show", "format-patch":
			return "diff"
		case "log":
			for _, word := range words[2:] {
				if word == "-p" || word == "--patch" || word == "-u" {
					return "diff"
				}
			}
		}
		return ""
	case "cat", "head", "tail", "bat", "less", "more", "nl":
		return firstPathLanguage(words[1:])
	case "sed", "sort", "uniq", "shuf":
		return anyPathLanguage(words[1:])
	}
	return ""
}

// structuredOutputLanguage names whatever JSON or YAML the command produces.
func structuredOutputLanguage(words []string) string {
	if len(words) == 0 {
		return ""
	}
	switch words[0] {
	case "jq":
		return "json"
	case "docker":
		if len(words) > 1 && words[1] == "inspect" {
			return "json"
		}
	}
	for i, word := range words[1:] {
		switch word {
		case "--json", "-json":
			return "json"
		case "--yaml":
			return "yaml"
		case "-o", "--output":
			if i+2 < len(words) {
				switch words[i+2] {
				case "json":
					return "json"
				case "yaml", "yml":
					return "yaml"
				}
			}
		}
	}
	return ""
}

func firstPathLanguage(words []string) string {
	for _, word := range words {
		if strings.HasPrefix(word, "-") || isDigits(word) {
			continue
		}
		lang, ok := sdk.GetLanguageFromPath(word)
		if !ok {
			return ""
		}
		return lang
	}
	return ""
}

func anyPathLanguage(words []string) string {
	for _, word := range words {
		if strings.HasPrefix(word, "-") || isDigits(word) {
			continue
		}
		if lang, ok := sdk.GetLanguageFromPath(word); ok {
			return lang
		}
	}
	return ""
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// The lines hang off a tree mark, as in FreeHand's thread: commands under a
// dim "│", the turn's summary closing it with "╰─ ✓".
const (
	bashBranch = "\u251c\u2500"
	bashPipe   = "\u2502"
	bashElbow  = "\u2570\u2500"
)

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
