package freehand

import (
	"math"
	"strings"
	"testing"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
	sdktui "github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

func TestFooterMatchesFreeHandLayout(t *testing.T) {
	snapshot := footerSnapshot{model: "gpt-6.1-sol", thinking: "high", level: 0.42, hasLevel: true, cost: 1.23}
	render := func(width int) string { return renderFooter(width, snapshot, sdk.UITheme{}) }

	wide := render(160)
	if !strings.HasPrefix(wide, "  gpt-6.1-sol · high") {
		t.Fatalf("wide footer starts %q", wide)
	}
	if strings.Contains(wide, "? for shortcuts") {
		t.Fatalf("wide footer still has the shortcut hint: %q", wide)
	}
	if got, want := strings.Count(wide, "━"), barWidth(160); got != want {
		t.Fatalf("wide footer has %d bar cells, want %d", got, want)
	}
	if !strings.HasSuffix(strings.TrimRight(wide, " "), "42%   $1.23") {
		t.Fatalf("wide footer ends %q", wide)
	}

	at100 := render(100)
	if got := strings.Count(at100, "━"); got < footerMinBar || got >= barWidth(160) {
		t.Fatalf("100-column footer has %d bar cells", got)
	}
	if !strings.Contains(at100, "$1.23") {
		t.Fatalf("100-column footer dropped cost: %q", at100)
	}

	if got, want := strings.Fields(render(80))[len(strings.Fields(render(80)))-4:], []string{"context", strings.Repeat("━", 16), "42%", "$1.23"}; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("80-column footer ends %q", got)
	}
	if got, want := strings.Join(strings.Fields(render(60)), " "), "gpt-6.1-sol · high 42% context $1.23"; got != want {
		t.Fatalf("60-column footer = %q, want %q", got, want)
	}
	if got, want := strings.Join(strings.Fields(render(40)), " "), "gpt-6.1-sol · high 42% context"; got != want {
		t.Fatalf("40-column footer = %q, want %q", got, want)
	}
	if got, want := strings.Join(strings.Fields(render(30)), " "), "gpt-6.1-sol · high"; got != want {
		t.Fatalf("30-column footer = %q, want %q", got, want)
	}
}

func TestFooterNeverExceedsTheWidth(t *testing.T) {
	snapshot := footerSnapshot{model: "deepseek/deepseek-v4.1-flash-1017", thinking: "high", level: 0.01, hasLevel: true, cost: 0.01}
	for _, width := range []int{160, 120, 100, 80, 60, 40, 30, 20, 10, 1} {
		line := renderFooter(width, snapshot, sdk.UITheme{})
		if got := sdktui.VisibleWidth(line); got > width {
			t.Fatalf("%d-column footer is %d columns: %q", width, got, line)
		}
	}
}

func TestFooterCostAppearsBelowACent(t *testing.T) {
	for cost, want := range map[float64]string{
		0:          "$0.00",
		0.00007153: "$0.0001",
		0.005:      "$0.005",
		0.01:       "$0.01",
	} {
		line := renderFooter(160, footerSnapshot{model: "m", cost: cost}, sdk.UITheme{})
		if !strings.Contains(line, want) {
			t.Fatalf("cost %.8f rendered %q, want %q", cost, line, want)
		}
	}
	line := renderFooter(160, footerSnapshot{model: "m"}, sdk.UITheme{})
	if !strings.Contains(line, "$0.00") {
		t.Fatalf("zero cost was hidden: %q", line)
	}
}

func TestFooterShowsBusyHintOnly(t *testing.T) {
	line := renderFooter(160, footerSnapshot{model: "m", level: 0.5, hasLevel: true, cost: 0.02, hint: "enter queues a message"}, sdk.UITheme{})
	if !strings.Contains(line, "enter queues a message") {
		t.Fatalf("busy footer = %q", line)
	}
}

func TestFooterBarShowsAnyUse(t *testing.T) {
	if got := strings.Count(renderBar(0.01, 12, sdk.UITheme{}), "━"); got != 12 {
		t.Fatalf("bar cells = %d", got)
	}
	if got := strings.Count(renderBar(0, 12, sdk.UITheme{}), "━"); got != 12 {
		t.Fatalf("empty bar cells = %d", got)
	}
}

func TestFooterContextUsesTheMeterFigure(t *testing.T) {
	last, estimate := 9761.0, 2510.0
	window, percent := 1048576, 1.0
	level, has, approximate := footerContextLevel(&last, &estimate, window, nil, &percent)
	if !has || !approximate {
		t.Fatalf("has=%v approximate=%v", has, approximate)
	}
	if want := 2510.0 / 1048576.0; math.Abs(level-want) > 1e-9 {
		t.Fatalf("level = %v, want %v", level, want)
	}
	level, has, approximate = footerContextLevel(&last, nil, window, nil, nil)
	if !has || approximate {
		t.Fatalf("has=%v approximate=%v", has, approximate)
	}
	if want := 9761.0 / 1048576.0; math.Abs(level-want) > 1e-9 {
		t.Fatalf("level = %v, want %v", level, want)
	}
	level, has, _ = footerContextLevel(nil, nil, window, nil, &percent)
	if !has || level != 0.01 {
		t.Fatalf("fallback level = %v has=%v", level, has)
	}
	if _, has, _ := footerContextLevel(nil, nil, 0, nil, nil); has {
		t.Fatal("a context level appeared without tokens or percent")
	}
}

func TestFooterMarksAnEstimatedContext(t *testing.T) {
	line := renderFooter(160, footerSnapshot{model: "m", level: 0.01, hasLevel: true, approximate: true, cost: 0.01}, sdk.UITheme{})
	if !strings.Contains(line, "≈1%") {
		t.Fatalf("estimated footer = %q", line)
	}
}
