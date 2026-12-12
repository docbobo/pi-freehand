// Package freehandui draws FreeHand's face on PiG: the full-screen thread,
// the one-line footer and the prompt chrome. The harness extension owns the
// prompt, the transcript and the bash tool; this one reads the transcript file
// and the host's events, and takes the harness's totals from the event bus.
package freehandui

import (
	"os"
	"runtime"
	"sync"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

const extensionName = "freehand-ui"

// The harness publishes these on PiG's shared event bus. The payload crosses
// by value, so this is the whole contract between the two extensions besides
// the transcript file.
const (
	hudChannel        = "freehand/hud"
	hudRequestChannel = "freehand/hud/request"
	noteChannel       = "freehand/note"
)

// uiHost holds the UI for the current session. The overlay is rebuilt on every
// session_start, as the harness's transcript is, and the event handlers
// registered once in the factory read it through the host.
type uiHost struct {
	mu sync.Mutex
	u  *uiState
}

func (h *uiHost) get() *uiState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.u
}

func (h *uiHost) set(u *uiState) {
	h.mu.Lock()
	h.u = u
	h.mu.Unlock()
}

// Extension is the conventional PiG Go factory.
func Extension() *sdk.Extension {
	e := sdk.New(extensionName)
	host := &uiHost{}

	// The harness's one-line footer reads these; the thread itself comes from
	// the host's streaming events.
	// A session without a host (the extension's own tests) has no bus; there
	// is then nothing to subscribe to and no footer to update.
	_, _ = e.Events().On(hudChannel, func(ctx sdk.Context, data any) error {
		u := host.get()
		if u == nil {
			return nil
		}
		u.applyHUD(data)
		u.installFooter(ctx)
		u.touch()
		return nil
	})
	_, _ = e.Events().On(noteChannel, func(_ sdk.Context, data any) error {
		u := host.get()
		if u == nil {
			return nil
		}
		u.addNote(stringValue(data))
		u.touch()
		return nil
	})

	e.OnSessionStart(func(ctx sdk.Context, _ map[string]any) (any, error) {
		if ctx.Mode() != "tui" || !ctx.HasUI() {
			return nil, nil
		}
		u := newUIState()
		host.set(u)
		u.start(ctx)
		u.installFooter(ctx)
		// The harness seeded its totals from the session's entries before
		// this handler; ask for them now rather than waiting for the first
		// turn.
		_ = ctx.Events().Emit(hudRequestChannel, nil)
		return nil, nil
	})

	// PageUp/PageDown are extension shortcuts, not raw terminal listeners:
	// PiG handles the alternate screen's viewport keys before raw listeners,
	// so PageUp would otherwise scroll PiG's transcript and expose its UI.
	e.Shortcut("pageUp", "Scroll the FreeHand transcript up", func(sdk.Context) error {
		if u := host.get(); u != nil {
			u.scrollBy(10)
		}
		return nil
	})
	e.Shortcut("pageDown", "Scroll the FreeHand transcript down", func(sdk.Context) error {
		if u := host.get(); u != nil {
			u.scrollBy(-10)
		}
		return nil
	})

	e.OnEvent(sdk.EventSessionTree, func(_ sdk.Context, _ map[string]any) (any, error) {
		if u := host.get(); u != nil {
			// The tree restored the branch at its selected entry; a scroll
			// left from the view before the menu would leave a gap under the
			// transcript, so return to the live tail.
			u.scrollToTail()
		}
		return nil, nil
	})

	// PiG's fullscreen exit prints its own transcript, which under the overlay
	// is the host UI rather than FreeHand's thread. This handler writes
	// FreeHand's thread to the restored terminal before PiG prints the resume
	// hint, replacing that transcript when the host printed one.
	e.OnSessionShutdown(func(ctx sdk.Context, data map[string]any) (any, error) {
		if ctx.Mode() != "tui" || !ctx.HasUI() || stringValue(data["reason"]) != "quit" {
			return nil, nil
		}
		u := host.get()
		if u == nil {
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
			_ = u.writeExitDump(tty, replace)
		}
		return nil, nil
	})

	registerPromptArrow(e)
	registerUIEvents(e, host)
	registerInputEvent(e, host)
	registerUIPromptEvents(e, host)
	return e
}

// registerUIPromptEvents steps aside for a native selector. Pi's selectors —
// the session tree, model picker, session picker — take the editor slot, so a
// full-screen overlay would cover them. They are reported as ui_prompt scopes:
// hide the overlay while one is open, and put it back on the prompt's end.
func registerUIPromptEvents(e *sdk.Extension, host *uiHost) {
	e.OnEvent(sdk.EventUIPromptStart, func(_ sdk.Context, data map[string]any) (any, error) {
		if u := host.get(); u != nil && nativePrompt(data) {
			_ = u.setNativePromptOpen(true)
		}
		return nil, nil
	})
	e.OnEvent(sdk.EventUIPromptEnd, func(ctx sdk.Context, data map[string]any) (any, error) {
		if u := host.get(); u != nil && nativePrompt(data) {
			_ = u.setNativePromptOpen(false)
			u.refreshEmptyPrompt(ctx)
		}
		return nil, nil
	})
}

// nativePrompt reports a dialog that takes the editor slot. A custom prompt is
// an overlay like this one (this one, when it mounts), which must not hide
// itself.
func nativePrompt(data map[string]any) bool {
	return stringValue(data["kind"]) != "custom"
}

// registerInputEvent paints the user's prompt when the host takes a
// submission. The user message itself is reported only after
// before_agent_start has run — model setup, extension hooks and context
// capture — which can take seconds on a slow provider, and the editor's Enter
// cannot see the command an autocomplete selection resolves to. The input
// event carries the resolved text at submit time.
func registerInputEvent(e *sdk.Extension, host *uiHost) {
	e.OnEvent(sdk.EventInput, func(_ sdk.Context, data map[string]any) (any, error) {
		if u := host.get(); u != nil {
			u.inputSubmitted(stringValue(data["text"]), stringValue(data["source"]), stringValue(data["streamingBehavior"]))
		}
		return nil, nil // let the agent take the input
	})
}

// applyHUD records the harness's running totals for the footer.
func (u *uiState) applyHUD(data any) {
	m := mapValue(data)
	cost, _ := numberValue(m["cost"])
	u.mu.Lock()
	u.cost = cost
	u.lastContextTokens = floatPointer(m["last"])
	u.contextEst = floatPointer(m["estimate"])
	u.mu.Unlock()
}

func floatPointer(value any) *float64 {
	if value == nil {
		return nil
	}
	number, ok := numberValue(value)
	if !ok {
		return nil
	}
	return &number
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
