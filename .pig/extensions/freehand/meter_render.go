package freehand

import (
	"strings"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
	sdktui "github.com/MichaelKinsy/PiG/extensions/sdk/tui"
)

// renderMeterMessage draws the harness's turn meter as one dim thread line, the
// way FreeHand keeps it in the transcript: no custom-message label, no box, and
// its newlines folded to spaces so a meter stays one entry.
func renderMeterMessage(ctx sdk.Context, message map[string]any, options sdk.MessageRenderOptions, width int) ([]string, error) {
	return renderMeterLine(ctx.UITheme(), width, options.OutputPad, stringValue(message["content"])), nil
}

// renderNoteMessage draws a harness note (an edit the extension adopted, a
// rejected transcript) the same dim way, so the thread does not show the
// custom-message label for either kind of harness line.
func renderNoteMessage(ctx sdk.Context, message map[string]any, options sdk.MessageRenderOptions, width int) ([]string, error) {
	return renderMeterLine(ctx.UITheme(), width, options.OutputPad, stringValue(message["content"])), nil
}

func renderMeterLine(theme sdk.UITheme, width, pad int, content string) []string {
	text := strings.Join(strings.Fields(content), " ")
	if text == "" {
		return nil
	}
	avail := max(1, width-pad)
	lines := sdktui.WrapTextWithAnsi(theme.Fg("dim", text), avail)
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, padding(pad)+line)
	}
	return out
}
