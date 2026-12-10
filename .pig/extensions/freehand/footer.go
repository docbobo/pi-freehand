package freehand

import (
	"fmt"
	"math"
	"os"
	"strings"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
	sdktui "github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

// footerSnapshot is everything the footer draws. Renders are static strings,
// so the values are captured before installing the renderer.
type footerSnapshot struct {
	model       string
	thinking    string
	level       float64
	hasLevel    bool
	approximate bool
	cost        float64
	hint        string
}

const footerMinBar = 8 // cells: a bar shorter than this becomes a percentage instead

func barWidth(columns int) int {
	switch {
	case columns < 72:
		return 0
	case columns < 90:
		return 16
	case columns < 100:
		return 24
	case columns < 140:
		return 40
	default:
		return 48
	}
}

func (s *state) footerSnapshot(ctx sdk.Context) footerSnapshot {
	snapshot := footerSnapshot{model: ctx.Model(), cost: s.totals.cost}
	if thinking, err := ctx.GetThinkingLevel(); err == nil {
		snapshot.thinking = thinking
	}
	var window int
	var piTokens, piPercent *float64
	if usage, err := ctx.GetContextUsage(); err == nil && usage != nil {
		window = usage.ContextWindow
		if usage.Tokens != nil {
			tokens := float64(*usage.Tokens)
			piTokens = &tokens
		}
		piPercent = usage.Percent
	}
	snapshot.level, snapshot.hasLevel, snapshot.approximate = footerContextLevel(
		s.lastContextTokens, s.contextEst, window, piTokens, piPercent)
	if idle, err := ctx.IsIdle(); err == nil && !idle {
		snapshot.hint = "enter queues a message"
	}
	return snapshot
}

// footerContextLevel uses the same figure as the meter: the last request's
// prompt tokens, the estimate right after an edit, or PiG's own usage as the
// fallback. The returned flag marks the estimate.
func footerContextLevel(last, estimate *float64, window int, piTokens, piPercent *float64) (float64, bool, bool) {
	tokens := last
	approximate := false
	if estimate != nil {
		tokens = estimate
		approximate = true
	} else if tokens == nil {
		tokens = piTokens
	}
	if tokens != nil && window > 0 {
		return math.Max(0, math.Min(1, *tokens/float64(window))), true, approximate
	}
	if piPercent != nil {
		return math.Max(0, math.Min(1, *piPercent/100)), true, false
	}
	return 0, false, false
}

// installFooter replaces PiG's footer with the FreeHand one. Rendering reads
// only the snapshot, so a later frame cannot call into a stale session.
func (s *state) installFooter(ctx sdk.Context) {
	if _, err := os.Stat(promptPath(ctx)); err != nil {
		return // not the Freehand project: leave PiG alone
	}
	snapshot := s.footerSnapshot(ctx)
	if s.ui != nil {
		s.ui.setFooter(snapshot)
		if s.ui.overlayActive() {
			// The overlay draws its own footer. Replacing the host footer here
			// takes keyboard focus back to PiG's editor, under the overlay.
			return
		}
	}
	theme := ctx.UITheme()
	_ = ctx.SetFooterRenderer(func(width int) []string {
		return []string{renderFooter(width, snapshot, theme)}
	})
}

func renderFooter(width int, snapshot footerSnapshot, theme sdk.UITheme) string {
	if width <= 0 {
		width = 1000 // the host has not reported a size yet
	}

	dim := func(text string) string { return theme.Fg("dim", text) }
	head := snapshot.model
	if snapshot.thinking != "" {
		head += " · " + snapshot.thinking
	}
	hint := snapshot.hint
	cost := footerCost(snapshot.cost)
	nominal := 0
	if snapshot.hasLevel {
		nominal = barWidth(width)
	}

	build := func(n int, withCost, withHint bool) (left, right string, leftWidth, rightWidth int) {
		label := ""
		if n > 0 {
			label = "context "
		} else if snapshot.hasLevel {
			label = fmt.Sprintf("%d%% context", int(math.Round(snapshot.level*100)))
		}
		right = dim(label)
		rightWidth = sdktui.VisibleWidth(label)

		if n > 0 {
			right += renderBar(snapshot.level, n, theme)
			rightWidth += n
			percent := fmt.Sprintf("%3d%%", int(math.Round(snapshot.level*100)))
			if snapshot.approximate {
				percent = fmt.Sprintf("≈%d%%", int(math.Round(snapshot.level*100)))
			}
			right += " " + dim(percent)
			rightWidth += 1 + sdktui.VisibleWidth(percent)
		}
		if withCost && cost != "" {
			separator := ""
			if rightWidth > 0 {
				separator = "   "
			}
			right += dim(separator + cost)
			rightWidth += len(separator) + len(cost)
		}
		right += "  "
		rightWidth += 2

		left = dim("  " + head)
		leftWidth = 2 + sdktui.VisibleWidth(head)
		if withHint && hint != "" {
			left += dim("   " + hint)
			leftWidth += 3 + sdktui.VisibleWidth(hint)
		}
		return left, right, leftWidth, rightWidth
	}

	attempts := []struct {
		bar, cost, hint bool
	}{
		{true, true, true},
		{false, true, true},
		{false, false, true},
		{false, false, false},
	}
	for _, attempt := range attempts {
		n := 0
		if attempt.bar {
			n = nominal
		}
		left, right, leftWidth, rightWidth := build(n, attempt.cost, attempt.hint)
		over := leftWidth + rightWidth + 2 - width
		if over > 0 && n-over >= footerMinBar {
			left, right, leftWidth, rightWidth = build(n-over, attempt.cost, attempt.hint)
			over = leftWidth + rightWidth + 2 - width
		}
		if over <= 0 {
			return left + strings.Repeat(" ", width-leftWidth-rightWidth) + right
		}
	}

	// Narrower than the model: keep as much of it as there is room for.
	line := "  " + head
	return dim(sdktui.TruncateToWidth(line, width, "", false))
}

// footerCost keeps FreeHand's two decimals from a cent up, and enough digits
// below it that a cheap turn does not read as "$0.00".
func footerCost(cost float64) string {
	switch {
	case cost <= 0:
		return "$0.00"
	case cost >= 0.01:
		return fmt.Sprintf("$%.2f", cost)
	case cost >= 0.001:
		return fmt.Sprintf("$%.3f", cost)
	default:
		return fmt.Sprintf("$%.4f", cost)
	}
}

// renderBar draws the accent-filled part and the muted track. Like FreeHand it
// ends on a whole cell, and any use at all shows one cell.
func renderBar(level float64, n int, theme sdk.UITheme) string {
	edge := level * float64(n)
	last := int(math.Min(float64(n-1), math.Floor(edge)))
	if fraction := edge - math.Floor(edge); fraction < 0.5 && edge < float64(n) {
		last--
	}
	if last < 0 && level*100 >= 0.5 {
		last = 0
	}
	if last < 0 {
		last = -1
	}
	filled := last + 1
	empty := n - filled
	bar := ""
	if filled > 0 {
		bar += theme.Fg("accent", strings.Repeat("━", filled))
	}
	if empty > 0 {
		if _, err := theme.GetFgAnsi("borderMuted"); err == nil {
			bar += theme.Fg("borderMuted", strings.Repeat("━", empty))
		} else {
			bar += theme.Fg("dim", strings.Repeat("━", empty))
		}
	}
	return bar
}
