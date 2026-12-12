package freehand

import (
	"encoding/json"
	"errors"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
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
	// The UI starts on its own session_start, which may run before or after
	// this one; it asks for the seeded totals once it is ready.
	_, _ = e.Events().On(hudRequestChannel, func(ctx sdk.Context, _ any) error {
		s.emitHUD(ctx)
		return nil
	})

	e.OnSessionStart(func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.startedAt = time.Now()
		s.reset()
		s.seedTotals(ctx)
		enforceLoadout(ctx)
		s.emitHUD(ctx)
		return nil, nil
	})

	e.OnEvent(sdk.EventAgentStart, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.emitHUD(ctx)
		return nil, nil
	})

	e.OnEvent(sdk.EventAgentEnd, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.emitHUD(ctx)
		return nil, nil
	})

	e.OnEvent(sdk.EventModelSelect, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.emitHUD(ctx)
		return nil, nil
	})

	e.OnEvent(sdk.EventThinkingLevelSelect, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.emitHUD(ctx)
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
		if !s.contextCaptured {
			s.contextFiles = contextFilesFromOptions(options["contextFiles"])
			s.contextSkills = skillsFromOptions(options["skills"])
			s.contextCaptured = true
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
				s.emitHUD(ctx)
				return map[string]any{"messages": messageList(s.items)}, nil
			}
			// No file (a new session): PiG's messages are the transcript from here on.
			s.items = cloneMessages(pool)
			s.ids = s.freshIDs(len(s.items))
			s.lastGood = cloneMessages(s.items)
			s.extraSinceGood = nil
			s.poolLen = len(pool)
			s.contextPending = true
			s.injectContext(ctx)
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
		injected := s.injectContext(ctx)
		if added > 0 || adopted || injected {
			s.writeTranscript(ctx)
		}
		if adopted {
			s.emitHUD(ctx)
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
			s.emitHUD(ctx)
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
		s.emitHUD(ctx)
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
		s.emitHUD(ctx)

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
		s.emitHUD(ctx)
		return nil, nil
	})
	e.OnEvent(sdk.EventSessionCompactFailed, func(_ sdk.Context, _ map[string]any) (any, error) {
		s.compacting = false
		return nil, nil
	})
	e.OnEvent(sdk.EventSessionTree, func(_ sdk.Context, _ map[string]any) (any, error) {
		s.resetFromBranch = true
		return nil, nil
	})

	return e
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

// The UI extension draws the footer and the thread. The harness publishes the
// figures the footer needs on PiG's shared event bus; the payload is the whole
// contract between the two extensions besides the transcript file.
const (
	hudChannel        = "freehand/hud"
	hudRequestChannel = "freehand/hud/request"
	noteChannel       = "freehand/note"
)

func (s *state) emitHUD(ctx sdk.Context) {
	if !connected(ctx) || !active(ctx) {
		return
	}
	payload := map[string]any{"cost": s.totals.cost}
	if s.lastContextTokens != nil {
		payload["last"] = *s.lastContextTokens
	}
	if s.contextEst != nil {
		payload["estimate"] = *s.contextEst
	}
	_ = ctx.Events().Emit(hudChannel, payload)
}

// connected reports whether ctx came from the host. The zero Context is the
// SDK's unconnected value, which unit tests pass; a host call on it panics, so
// the harness publishes only to a real session.
func connected(ctx sdk.Context) bool { return ctx != (sdk.Context{}) }

// basePromptSections are the sections PiG builds from settings, tools, project
// rules, docs and the active Piglet. PiG's project_context, cwd, skills and
// mcp_servers sections are also dropped: FreeHand puts that material before
// the first user message instead of in the system prompt. Anything else was
// authored by another extension (Gas City's gas_city, for one) and would be
// lost when this extension forces the full prompt.
var basePromptSections = map[string]bool{
	"preamble": true, "tools": true, "rules": true, "docs": true,
	"addendum": true, "project_context": true, "cwd": true, "skills": true,
	"mcp_servers": true,
}

// appendExtraSections carries over the prompt sections another extension
// authored (Gas City's gc-hooks, for one). The context files and skills are
// not among them: they go into the first user message, as upstream does.
func appendExtraSections(prompt string, options map[string]any) string {
	sections, _ := options["sections"].(*sdk.SystemPromptSections)
	if sections != nil {
		for _, section := range *sections {
			if basePromptSections[section.Name] || section.Value == "" {
				continue
			}
			prompt += "\n\n" + section.Value
		}
	}
	return prompt
}
