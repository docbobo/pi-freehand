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
	s := newTranscript()
	e.RegisterTool(bashToolDefinition())
	// The UI starts on its own session_start, which may run before or after
	// this one; it asks for the seeded totals once it is ready.
	_, _ = e.Events().On(hudRequestChannel, func(ctx sdk.Context, _ any) error {
		s.emitHUD(ctx)
		return nil
	})

	e.OnSessionStart(func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.SetStartedAt(time.Now())
		s.Reset()
		s.SeedTotals(ctx)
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
		s.CaptureContext(options)
		// Forcing the prompt replaces the section-built one, so carry over the
		// sections another extension authored (Gas City's gc-hooks, for one).
		prompt = appendExtraSections(prompt, options)
		options["forceSystemPrompt"] = prompt
		return nil, nil
	})

	e.OnEvent(sdk.EventContext, func(ctx sdk.Context, data map[string]any) (any, error) {
		if !active(ctx) {
			return nil, nil
		}
		return s.OnContext(ctx, data), nil
	})

	e.OnEvent(sdk.EventTurnEnd, func(ctx sdk.Context, data map[string]any) (any, error) {
		if !active(ctx) {
			return nil, nil
		}
		s.OnTurnEnd(ctx, data)
		return nil, nil
	})

	e.OnEvent(sdk.EventAgentBeforeSettle, func(ctx sdk.Context, data map[string]any) (any, error) {
		if !active(ctx) {
			return nil, nil
		}
		result, ok := s.OnBeforeSettle(ctx, data)
		if !ok {
			return nil, nil
		}
		return result, nil
	})

	e.OnEvent(sdk.EventSessionBeforeCompact, func(_ sdk.Context, _ map[string]any) (any, error) {
		s.BeginCompact()
		return nil, nil
	})
	e.OnEvent(sdk.EventSessionCompact, func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.EndCompact()
		enforceLoadout(ctx)
		s.emitHUD(ctx)
		return nil, nil
	})
	e.OnEvent(sdk.EventSessionCompactFailed, func(_ sdk.Context, _ map[string]any) (any, error) {
		s.FailedCompact()
		return nil, nil
	})
	e.OnEvent(sdk.EventSessionTree, func(_ sdk.Context, _ map[string]any) (any, error) {
		s.MarkBranchReset()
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
