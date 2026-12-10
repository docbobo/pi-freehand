// Package freehand rebuilds microsoft/FreeHand's four decisions as a native PiG
// extension.
//
//   - strategy   the ~200-word prompt in .pig/freehand/prompt.md replaces PiG's
//     system prompt for every run
//   - execution  bash is the only active tool
//   - memory     the model edits its own session JSONL; on turn_end this
//     extension turns the differences into branch-local context_edit entries
//   - compaction disabled in .pig/settings.json
//
// The session log stays append-only: an edit is recorded as a context_edit
// entry, so navigating back to an earlier point restores the original context.
package freehand

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

const (
	extensionName      = "freehand"
	promptRelativePath = ".pig/freehand/prompt.md"
	meterType          = "freehand-meter"
)

type state struct {
	startedAt time.Time
	costTotal float64
	turn      int
}

// Extension is the conventional PiG Go factory.
func Extension() *sdk.Extension {
	e := sdk.New(extensionName)
	s := &state{}

	e.OnSessionStart(func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.startedAt = time.Now()
		s.costTotal = 0
		s.turn = 0
		enforceLoadout(ctx)
		return nil, nil
	})

	e.OnEvent(sdk.EventAgentStart, func(_ sdk.Context, _ map[string]any) (any, error) {
		// Pi's turn index starts again for every agent run.
		s.turn = 0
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
		options["forceSystemPrompt"] = prompt
		return nil, nil
	})

	e.OnEvent(sdk.EventTurnEnd, func(ctx sdk.Context, data map[string]any) (any, error) {
		message, _ := data["message"].(map[string]any)
		s.costTotal += messageCost(message)

		turn := s.turn + 1
		if index, ok := number(data["turnIndex"]); ok {
			turn = int(index) + 1
		}
		s.turn++

		meter := meterLine(turn, contextUsage(ctx), s.costTotal, s.startedAt)

		// Keep any drafts an earlier handler already put on this event, then add
		// our transcript edits and the meter.
		entries, _ := data["entries"].([]any)
		entries = append(entries, contextEdits(ctx)...)
		if hasToolCalls(message) {
			// The meter must reach the model on turns that continue.
			entries = append(entries, map[string]any{
				"type":       "custom_message",
				"customType": meterType,
				"content":    meter,
				"display":    true,
			})
		} else {
			// Nothing follows the closing turn, and a trailing custom message
			// would swallow `pig -p` output, so it is display-only.
			entries = append(entries, map[string]any{
				"type":       "custom",
				"customType": meterType,
				"data":       map[string]any{"meter": meter},
			})
		}
		data["entries"] = entries
		return nil, nil
	})

	return e
}

func promptPath(ctx sdk.Context) string {
	return filepath.Join(ctx.Cwd(), filepath.FromSlash(promptRelativePath))
}

func renderSystemPrompt(ctx sdk.Context) (string, bool) {
	path := promptPath(ctx)
	if _, err := os.Stat(path); err != nil {
		return "", false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	transcript, err := ctx.GetSessionFile()
	replacement := "(this session is not persisted to a file)"
	if err == nil && transcript != nil && *transcript != "" {
		replacement = *transcript
	}
	return strings.ReplaceAll(string(raw), "{transcript_path}", replacement), true
}

func enforceLoadout(ctx sdk.Context) {
	if _, err := os.Stat(promptPath(ctx)); err != nil {
		return // not the Freehand project: leave PiG alone
	}
	ctx.SetActiveTools([]string{"bash"})
}

func messageCost(message map[string]any) float64 {
	if message == nil {
		return 0
	}
	usage, _ := message["usage"].(map[string]any)
	cost, _ := usage["cost"].(map[string]any)
	total, _ := number(cost["total"])
	return total
}

func contextUsage(ctx sdk.Context) *sdk.ContextUsage {
	usage, err := ctx.GetContextUsage()
	if err != nil {
		return nil
	}
	return usage
}

func hasToolCalls(message map[string]any) bool {
	parts, _ := message["content"].([]any)
	for _, raw := range parts {
		part, _ := raw.(map[string]any)
		if part["type"] == "toolCall" {
			return true
		}
	}
	return false
}

func meterLine(turn int, usage *sdk.ContextUsage, cost float64, startedAt time.Time) string {
	tokens := "tok unknown"
	if usage != nil && usage.Tokens != nil {
		tokens = commas(*usage.Tokens) + " tok"
	}
	percent := ""
	if usage != nil && usage.Percent != nil {
		percent = fmt.Sprintf(" (%.1f%% of %s)", *usage.Percent, commas(usage.ContextWindow))
	}
	elapsed := int64(time.Since(startedAt) / time.Second)
	if elapsed < 0 {
		elapsed = 0
	}
	return fmt.Sprintf("turn %d · context %s%s · cost $%.4f · elapsed %ds", turn, tokens, percent, cost, elapsed)
}

func commas(value int) string {
	negative := value < 0
	if negative {
		value = -value
	}
	digits := fmt.Sprintf("%d", value)
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	if negative {
		return "-" + digits
	}
	return digits
}

func number(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case uint64:
		return float64(v), true
	}
	return 0, false
}
