package freehand

import (
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"strings"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

const extensionName = "freehand"

// Extension is the conventional PiG Go factory.
//
// It rebuilds microsoft/FreeHand's four decisions on PiG:
//
//   - strategy   the ~200-word prompt in .pig/freehand/prompt.md replaces PiG's system prompt
//   - execution  bash is the only tool, with FreeHand's timeout and truncation
//   - memory     the model edits its own transcript file; the extension sends that version
//   - compaction disabled in .pig/settings.json, last-resort summarize kept
func Extension() *sdk.Extension {
	e := sdk.New(extensionName)
	s := &state{}
	e.RegisterTool(bashToolDefinition())
	registerUIEvents(e, s)

	// PageUp/PageDown are extension shortcuts, not raw terminal listeners:
	// PiG handles the alternate screen's viewport keys before raw listeners,
	// so PageUp would otherwise scroll PiG's transcript and expose its UI.
	e.Shortcut("pageUp", "Scroll the FreeHand transcript up", func(sdk.Context) error {
		if s.ui != nil {
			s.ui.scrollBy(10)
		}
		return nil
	})
	e.Shortcut("pageDown", "Scroll the FreeHand transcript down", func(sdk.Context) error {
		if s.ui != nil {
			s.ui.scrollBy(-10)
		}
		return nil
	})

	e.OnSessionStart(func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.startedAt = time.Now()
		s.reset()
		s.seedTotals(ctx)
		enforceLoadout(ctx)
		s.installFooter(ctx)
		s.startUI(ctx)
		return nil, nil
	})

	// PiG's fullscreen exit prints its own transcript, which under the overlay
	// is the host UI rather than FreeHand's thread. This handler writes
	// FreeHand's thread to the restored terminal before PiG prints the resume
	// hint, replacing that transcript when the host printed one.
	e.OnSessionShutdown(func(ctx sdk.Context, data map[string]any) (any, error) {
		if !active(ctx) || ctx.Mode() != "tui" || !ctx.HasUI() || stringValue(data["reason"]) != "quit" {
			return nil, nil
		}
		if s.ui == nil {
			return nil, nil
		}
		// PiG prints its transcript as it leaves fullscreen unless the user
		// chose the resume-hint exit; FreeHand's dump replaces that output.
		replace := true
		if settings, err := ctx.GetSettings(); err == nil {
			if output, _ := settings["fullscreenExitOutput"].(string); output == "resume-hint" {
				replace = false
			}
		}
		// The host copies an extension's stdout on its own goroutine, so a
		// frame written there could land after PiG's resume line. The terminal
		// itself is ordered; a fused extension must not touch the process's
		// stdout, and a run without a terminal has nowhere to print.
		if tty := openExitTerminal(); tty != nil {
			defer tty.Close()
			_ = s.ui.writeExitDump(tty, replace)
		}
		return nil, nil
	})

	e.OnEvent(sdk.EventAgentStart, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.installFooter(ctx)
		return nil, nil
	})

	e.OnEvent(sdk.EventAgentEnd, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.installFooter(ctx)
		return nil, nil
	})

	e.OnEvent(sdk.EventModelSelect, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.installFooter(ctx)
		return nil, nil
	})

	e.OnEvent(sdk.EventThinkingLevelSelect, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.installFooter(ctx)
		return nil, nil
	})

	e.OnEvent(sdk.EventBeforeAgentStart, func(ctx sdk.Context, data map[string]any) (any, error) {
		// Extensions loaded after this one can register tools behind our back,
		// so the loadout is re-asserted for every run.
		enforceLoadout(ctx)

		prompt, ok := renderSystemPrompt(ctx)
		if !ok {
			return nil, nil // not the Freehand project: leave PiG alone
		}
		options, _ := data["systemPromptOptions"].(map[string]any)
		if options == nil {
			return nil, errors.New("freehand: before_agent_start has no systemPromptOptions")
		}
		// Forcing the prompt replaces the section-built one, so carry over the
		// sections another extension authored (Gas City's gc-hooks, for one).
		prompt = appendExtraSections(prompt, options)
		options["forceSystemPrompt"] = prompt
		return nil, nil
	})

	e.OnEvent(sdk.EventContext, func(ctx sdk.Context, data map[string]any) (any, error) {
		if !active(ctx) || s.compacting {
			return nil, nil
		}
		pool := messagesFrom(data["messages"])

		if s.resetFromBranch {
			s.items = cloneMessages(pool)
			s.ids = s.freshIDs(len(s.items))
			s.poolLen = len(pool)
			s.extraSinceGood = nil
			s.editedPending = false
			s.lastGood = cloneMessages(s.items)
			s.resetFromBranch = false
			s.writeTranscript(ctx)
			return map[string]any{"messages": messageList(s.items)}, nil
		}

		if len(s.items) == 0 {
			// A resumed session: the file is the transcript. The branch is only a
			// pool to reuse untouched message objects from; the new prompt at the
			// end is appended to it.
			before := cloneMessages(pool)
			if s.adoptIfEdited(ctx, pool) {
				s.contextEst = estimateTokens(s.lastContextTokens, before, s.items)
				if len(pool) > 0 {
					last := pool[len(pool)-1]
					role := stringValue(last["role"])
					if (role == "user" || role == "custom") &&
						(len(s.items) == 0 || stable(s.items[len(s.items)-1]["content"]) != stable(last["content"])) {
						s.items = append(s.items, last)
						s.ids = append(s.ids, s.newID())
						s.extraSinceGood = append(s.extraSinceGood, last)
					}
				}
				s.editedPending = false
				s.lastGood = cloneMessages(s.items)
				s.poolLen = len(pool)
				s.writeTranscript(ctx)
				s.installFooter(ctx)
				return map[string]any{"messages": messageList(s.items)}, nil
			}
			// No file (a new session): PiG's messages are the transcript from here on.
			s.items = cloneMessages(pool)
			s.ids = s.freshIDs(len(s.items))
			s.lastGood = cloneMessages(s.items)
			s.extraSinceGood = nil
			s.poolLen = len(pool)
			if len(s.items) > 0 {
				s.writeTranscript(ctx)
			}
			return map[string]any{"messages": messageList(s.items)}, nil
		}

		// PiG rebuilds and clones its messages for every request, so identity cannot
		// say what is new. The branch grows by exactly the messages PiG appended since
		// the last event; the ones we own (assistant, tool results) were already added
		// at turn_end, leaving user/extension messages.
		fresh := len(pool) - s.poolLen
		if fresh < 0 {
			fresh = 0
		}
		added := 0
		if fresh > 0 {
			for _, message := range pool[len(pool)-fresh:] {
				switch stringValue(message["role"]) {
				case "user", "custom", "bashExecution":
					s.items = append(s.items, message)
					s.ids = append(s.ids, s.newID())
					s.extraSinceGood = append(s.extraSinceGood, message)
					added++
				}
			}
		}
		s.poolLen = len(pool)
		before := cloneMessages(s.items)
		adopted := s.adoptIfEdited(ctx, pool)
		if adopted {
			s.contextEst = estimateTokens(s.lastContextTokens, before, s.items)
		}
		if added > 0 || adopted {
			s.writeTranscript(ctx)
		}
		if adopted {
			s.installFooter(ctx)
		}
		return map[string]any{"messages": messageList(s.items)}, nil
	})

	e.OnEvent(sdk.EventTurnEnd, func(ctx sdk.Context, data map[string]any) (any, error) {
		if !active(ctx) {
			return nil, nil
		}
		message := mapValue(data["message"])
		if usage := mapValue(message["usage"]); usage != nil {
			s.totals.input += numberOrZero(usage["input"])
			s.totals.cacheRead += numberOrZero(usage["cacheRead"])
			s.totals.cacheWrite += numberOrZero(usage["cacheWrite"])
			s.totals.output += numberOrZero(usage["output"])
			if cost := mapValue(usage["cost"]); cost != nil {
				s.totals.cost += numberOrZero(cost["total"])
			}
			// What the request really cost in prompt tokens. A failed request
			// reports no usable number, which leaves the previous one in place.
			prompt := numberOrZero(usage["input"]) + numberOrZero(usage["cacheRead"]) + numberOrZero(usage["cacheWrite"])
			if prompt > 0 {
				s.lastContextTokens = &prompt
				s.contextEst = nil
			}
		}
		// A failed request never produced a turn: there is nothing to add to the
		// transcript, and the edited transcript it carried is not accepted.
		// agent_before_settle restores it.
		if stringValue(message["stopReason"]) == "error" {
			s.installFooter(ctx)
			return nil, nil
		}

		tail := make([]map[string]any, 0, 1+len(listValue(data["toolResults"])))
		if message != nil {
			tail = append(tail, message)
		}
		for _, raw := range listValue(data["toolResults"]) {
			if result := mapValue(raw); result != nil {
				tail = append(tail, result)
			}
		}
		for _, item := range tail {
			s.items = append(s.items, item)
			s.ids = append(s.ids, s.newID())
		}
		s.poolLen += len(tail)
		s.extraSinceGood = nil
		s.lastGood = cloneMessages(s.items)
		s.editedPending = false

		before := cloneMessages(s.items)
		if !s.compacting && s.adoptIfEdited(ctx, nil) {
			// The edit is what the next request carries, so the number must
			// describe it before that request reports real usage.
			s.contextEst = estimateTokens(s.lastContextTokens, before, s.items)
		}
		meterTurn := 1
		for _, item := range s.items {
			if stringValue(item["customType"]) == meterType {
				meterTurn++
			}
		}
		s.items = append(s.items, map[string]any{
			"role":       "custom",
			"customType": meterType,
			"content":    s.meterLine(meterTurn, ctx),
			"display":    true,
			"timestamp":  time.Now().UnixMilli(),
		})
		s.ids = append(s.ids, s.newID())
		s.writeTranscript(ctx)
		s.installFooter(ctx)
		return nil, nil
	})

	e.OnEvent(sdk.EventAgentBeforeSettle, func(ctx sdk.Context, data map[string]any) (any, error) {
		if !active(ctx) || stringValue(data["outcome"]) != "error" || !s.editedPending || s.lastGood == nil {
			return nil, nil
		}

		// The failed reply is a session entry of its own; it is hidden so the
		// continuation ends on a message the provider accepts (not an assistant error).
		errorID, reason, _ := findErrorEntry(ctx)
		s.restoreLastGood(reason)
		s.writeTranscript(ctx)
		s.installFooter(ctx)

		entries := []any{}
		if errorID != "" {
			entries = append(entries, map[string]any{
				"type":        "context_edit",
				"targetId":    errorID,
				"replacement": nil,
			})
		}
		return map[string]any{"entries": entries, "continue": true}, nil
	})

	e.OnEvent(sdk.EventSessionBeforeCompact, func(_ sdk.Context, _ map[string]any) (any, error) {
		s.compacting = true
		return nil, nil
	})
	e.OnEvent(sdk.EventSessionCompact, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.compacting = false
		s.resetFromBranch = true
		enforceLoadout(ctx)
		s.installFooter(ctx)
		return nil, nil
	})
	e.OnEvent(sdk.EventSessionCompactFailed, func(_ sdk.Context, _ map[string]any) (any, error) {
		s.compacting = false
		return nil, nil
	})
	e.OnEvent(sdk.EventSessionTree, func(_ sdk.Context, _ map[string]any) (any, error) {
		s.resetFromBranch = true
		if s.ui != nil {
			// The tree restored the branch at its selected entry; a scroll
			// left from the view before the menu would leave a gap under the
			// transcript, so return to the live tail.
			s.ui.scrollToTail()
		}
		return nil, nil
	})

	return e
}

// openExitTerminal opens the controlling terminal for the final dump. It is
// nil in a run that has none, such as a remote view with no local tty.
func openExitTerminal() *os.File {
	if tty, err := os.OpenFile("/dev/tty", os.O_WRONLY, 0); err == nil {
		return tty
	}
	if runtime.GOOS == "windows" {
		if tty, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
			return tty
		}
	}
	return nil
}

func messagesFrom(value any) []map[string]any {
	raw := listValue(value)
	messages := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if message := mapValue(item); message != nil {
			messages = append(messages, message)
		}
	}
	return messages
}

func messageList(messages []map[string]any) []any {
	list := make([]any, len(messages))
	for i, message := range messages {
		list[i] = message
	}
	return list
}

func cloneMessages(messages []map[string]any) []map[string]any {
	if messages == nil {
		return nil
	}
	return append([]map[string]any(nil), messages...)
}

func (s *state) freshIDs(count int) []string {
	ids := make([]string, count)
	for i := range ids {
		ids[i] = s.newID()
	}
	return ids
}

func numberOrZero(value any) float64 {
	number, _ := numberValue(value)
	return number
}

func findErrorEntry(ctx sdk.Context) (string, string, bool) {
	entries, err := ctx.GetEntries()
	if err != nil {
		return "", "the request failed", false
	}
	for i := len(entries) - 1; i >= 0; i-- {
		var entry struct {
			ID      string `json:"id"`
			Type    string `json:"type"`
			Message struct {
				Role         string `json:"role"`
				StopReason   string `json:"stopReason"`
				ErrorMessage string `json:"errorMessage"`
			} `json:"message"`
		}
		if json.Unmarshal(entries[i], &entry) != nil {
			continue
		}
		if entry.Type != "message" || entry.Message.Role != "assistant" {
			continue
		}
		if entry.Message.StopReason != "error" && entry.Message.ErrorMessage == "" {
			continue
		}
		reason := entry.Message.ErrorMessage
		if reason == "" {
			reason = "the request failed"
		}
		runes := []rune(reason)
		if len(runes) > 1500 {
			reason = string(runes[:1500])
		}
		return entry.ID, reason, true
	}
	return "", "the request failed", false
}

// basePromptSections are the sections PiG builds from settings, tools, project
// rules, docs and the active Piglet. Anything else was authored by another
// extension and would be lost when this extension forces the full prompt. cwd
// is not among them: FreeHand's prompt never names the directory, so without
// PiG's <cwd> section the model has to guess it and anchors commands with a cd
// prefix.
var basePromptSections = map[string]bool{
	"preamble": true, "tools": true, "rules": true, "docs": true,
	"addendum": true,
}

// appendExtraSections carries over the prompt sections another extension
// authored (Gas City's gc-hooks, for one) and the project's context files.
// before_agent_start options hold the context files, not PiG's built sections,
// so a forced prompt must build the project_context section itself; otherwise
// the model never sees the project's AGENTS.md or CLAUDE.md.
func appendExtraSections(prompt string, options map[string]any) string {
	sections, _ := options["sections"].(*sdk.SystemPromptSections)
	hasProjectContext, hasCwd := false, false
	if sections != nil {
		for _, section := range *sections {
			if basePromptSections[section.Name] || section.Value == "" {
				continue
			}
			switch section.Name {
			case "project_context":
				hasProjectContext = true
			case "cwd":
				hasCwd = true
			}
			prompt += "\n\n" + section.Value
		}
	}
	if !hasProjectContext {
		if section := projectContextSection(options["contextFiles"]); section != "" {
			prompt += "\n\n" + section
		}
	}
	// A host that did not build sections still knows the directory. The section
	// matches PiG's own <cwd>: the path alone, with Windows separators as
	// slashes.
	if !hasCwd {
		if cwd := stringValue(options["cwd"]); cwd != "" {
			prompt += "\n\n<cwd>\n" + strings.ReplaceAll(cwd, `\`, "/") + "\n</cwd>"
		}
	}
	return prompt
}

// projectContextSection renders the loaded context files in the shape of PiG's
// project_context section: the AGENTS.md and CLAUDE.md files the prompt would
// otherwise carry.
func projectContextSection(raw any) string {
	files := contextFilesFromOptions(raw)
	parts := make([]string, 0, len(files)+1)
	parts = append(parts, "Project-specific instructions and guidelines:")
	for _, file := range files {
		if file.path == "" && file.content == "" {
			continue
		}
		parts = append(parts, `<project_instructions path="`+file.path+`">`+"\n"+file.content+"\n</project_instructions>")
	}
	if len(parts) == 1 {
		return ""
	}
	return "<project_context>\n" + strings.Join(parts, "\n\n") + "\n</project_context>"
}

type promptContextFile struct{ path, content string }

// contextFilesFromOptions accepts the shape the before_agent_start event
// carries: the SDK type, or the decoded JSON list of {path, content} objects.
func contextFilesFromOptions(raw any) []promptContextFile {
	switch files := raw.(type) {
	case []sdk.SystemPromptContextFile:
		out := make([]promptContextFile, 0, len(files))
		for _, file := range files {
			out = append(out, promptContextFile{path: file.Path, content: file.Content})
		}
		return out
	case []map[string]any:
		return contextFilesFromMaps(files)
	case []any:
		maps := make([]map[string]any, 0, len(files))
		for _, entry := range files {
			if values, ok := entry.(map[string]any); ok {
				maps = append(maps, values)
			}
		}
		return contextFilesFromMaps(maps)
	}
	return nil
}

func contextFilesFromMaps(files []map[string]any) []promptContextFile {
	out := make([]promptContextFile, 0, len(files))
	for _, file := range files {
		path, _ := file["path"].(string)
		content, _ := file["content"].(string)
		out = append(out, promptContextFile{path: path, content: content})
	}
	return out
}
