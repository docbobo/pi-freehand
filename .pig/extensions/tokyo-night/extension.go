// Package tokyo_night ships the four Tokyo Night themes (Night, Storm, Moon,
// Day) from folke/tokyonight.nvim as PiG theme resources.
//
// A PiG extension cannot register a theme at runtime, so the extension embeds
// the JSON files, copies them into the agent directory's themes, and exposes a
// /tokyo-night command that installs and applies a variant. Once the files are
// installed they are ordinary PiG themes and can also be selected from
// /settings.
package tokyo_night

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

//go:embed assets/themes/*.json
var embeddedThemes embed.FS

type themeVariant struct {
	Name       string
	Label      string
	Appearance string
	Background string
	File       string
}

// variants lists the themes in the package's presentation order.
var variants = []themeVariant{
	{Name: "tokyo-night", Label: "Night", Appearance: "dark", Background: "#1a1b26", File: "assets/themes/tokyo-night.json"},
	{Name: "tokyo-night-storm", Label: "Storm", Appearance: "dark", Background: "#24283b", File: "assets/themes/tokyo-night-storm.json"},
	{Name: "tokyo-night-moon", Label: "Moon", Appearance: "dark", Background: "#222436", File: "assets/themes/tokyo-night-moon.json"},
	{Name: "tokyo-night-day", Label: "Day", Appearance: "light", Background: "#e1e2e7", File: "assets/themes/tokyo-night-day.json"},
}

type installReport struct {
	Written   []string
	Preserved []string
}

// themesDir is the directory PiG loads custom themes from. It is the host's
// agent directory, which --agent-dir and PIG_CODING_AGENT_DIR can move away
// from <config home>/agent; ConfigHome alone would write the themes where PiG
// never looks.
func themesDir(ctx sdk.Context) (string, error) {
	if dir, err := sdk.AgentDir(); err == nil && dir != "" {
		return filepath.Join(dir, "themes"), nil
	}
	root, err := ctx.ConfigHome()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "agent", "themes"), nil
}

// installThemes copies the embedded themes into the custom theme directory.
// An existing file is replaced only when it is missing, force is set, or it is
// byte-for-byte one of the themes shipped by this extension (so an older
// installed copy is upgraded, while a user's edited fork is preserved).
func installThemes(ctx sdk.Context, force bool) (installReport, error) {
	var report installReport

	dir, err := themesDir(ctx)
	if err != nil {
		return report, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return report, fmt.Errorf("create theme directory %s: %w", dir, err)
	}

	for _, variant := range variants {
		data, err := embeddedThemes.ReadFile(variant.File)
		if err != nil {
			return report, fmt.Errorf("read embedded theme %s: %w", variant.File, err)
		}
		target := filepath.Join(dir, filepath.Base(variant.File))
		existing, err := os.ReadFile(target)
		switch {
		case err == nil:
			if !force && !isEmbeddedTheme(existing) {
				report.Preserved = append(report.Preserved, variant.Name)
				continue
			}
			if bytes.Equal(existing, data) {
				continue
			}
		case errors.Is(err, fs.ErrNotExist):
			// Write the missing file below.
		default:
			return report, fmt.Errorf("read theme %s: %w", target, err)
		}

		if err := os.WriteFile(target, data, 0o644); err != nil {
			return report, fmt.Errorf("write theme %s: %w", target, err)
		}
		report.Written = append(report.Written, variant.Name)
	}
	return report, nil
}

// isEmbeddedTheme reports whether data is an unmodified theme from this
// extension. Such a file is safe to replace when the bundled themes change.
func isEmbeddedTheme(data []byte) bool {
	for _, variant := range variants {
		bundled, err := embeddedThemes.ReadFile(variant.File)
		if err == nil && bytes.Equal(data, bundled) {
			return true
		}
	}
	return false
}

func findVariant(value string) (themeVariant, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	value = strings.TrimPrefix(value, "tokyo night ")
	value = strings.TrimPrefix(value, "tokyo-night ")
	value = strings.TrimPrefix(value, "tokyo-night-")
	value = strings.TrimPrefix(value, "tokyo-")
	switch value {
	case "night":
		return variants[0], true
	case "storm":
		return variants[1], true
	case "moon":
		return variants[2], true
	case "day":
		return variants[3], true
	}
	for _, variant := range variants {
		if value == variant.Name {
			return variant, true
		}
	}
	return themeVariant{}, false
}

func variantList() string {
	parts := make([]string, 0, len(variants))
	for _, variant := range variants {
		parts = append(parts, fmt.Sprintf("%s (%s, %s)", variant.Name, variant.Label, variant.Background))
	}
	return strings.Join(parts, ", ")
}

func variantChoices() []string {
	choices := make([]string, 0, len(variants))
	for _, variant := range variants {
		choices = append(choices, fmt.Sprintf("%s — %s (%s)", variant.Name, variant.Label, variant.Background))
	}
	return choices
}

func applyVariant(ctx sdk.Context, variant themeVariant) error {
	report, err := installThemes(ctx, false)
	if err != nil {
		return err
	}
	if len(report.Preserved) > 0 {
		ctx.Notify("Preserved customized theme file(s): "+strings.Join(report.Preserved, ", "), "warn")
	}

	applied, message := ctx.SetTheme(variant.Name)
	if !applied {
		if message == "" {
			message = "the theme is not available yet"
		}
		ctx.Notify(fmt.Sprintf("Could not apply %s: %s. Run /reload, then try /tokyo-night %s.", variant.Name, message, variant.Label), "warn")
		return nil
	}
	ctx.SetStatus("tokyo-night", variant.Name)
	ctx.Notify(fmt.Sprintf("Tokyo Night %s active (%s).", variant.Label, variant.Background), "info")
	return nil
}

// configuredTheme reads the user's theme setting. It resolves an automatic
// light/dark pair against the terminal appearance the host reported.
func configuredTheme(ctx sdk.Context) string {
	root, err := ctx.ConfigHome()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(root, "agent", "settings.json"))
	if err != nil {
		return ""
	}
	var settings struct {
		Theme *string `json:"theme"`
	}
	if json.Unmarshal(data, &settings) != nil || settings.Theme == nil {
		return ""
	}
	setting := strings.TrimSpace(*settings.Theme)
	light, dark, automatic := strings.Cut(setting, "/")
	if !automatic {
		return setting
	}
	if ctx.UITheme().Appearance() == sdk.ThemeAppearance("light") {
		return strings.TrimSpace(light)
	}
	return strings.TrimSpace(dark)
}

// restoreConfiguredTheme applies a Tokyo Night theme that is saved in settings
// but could not load at startup, which is what happens on the first run before
// the theme files existed. It does nothing when another theme is active, so an
// explicit --use-theme choice is not overridden.
func restoreConfiguredTheme(ctx sdk.Context) {
	setting := configuredTheme(ctx)
	variant, ok := findVariant(setting)
	if !ok {
		return
	}
	current := ctx.UITheme().Name
	if current == variant.Name {
		return
	}
	if current != "" && current != "system" {
		return
	}
	applied, message := ctx.SetTheme(variant.Name)
	if !applied {
		if message == "" {
			message = "the theme is not available yet"
		}
		ctx.Notify(fmt.Sprintf("Tokyo Night theme %s is configured but could not be applied: %s", variant.Name, message), "warn")
		return
	}
	ctx.SetStatus("tokyo-night", variant.Name)
}

func runCommand(ctx sdk.Context, args string) error {
	fields := strings.Fields(strings.TrimSpace(args))
	if len(fields) == 0 {
		if ctx.HasUI() {
			choices := variantChoices()
			choice, ok, err := ctx.Select("Tokyo Night theme", choices)
			if err != nil {
				return err
			}
			if !ok {
				return nil
			}
			text, _ := choice.(string)
			for index, label := range choices {
				if label == text {
					return applyVariant(ctx, variants[index])
				}
			}
		}
		ctx.Notify("Tokyo Night themes: "+variantList(), "info")
		return nil
	}

	switch fields[0] {
	case "list", "ls":
		ctx.Notify("Tokyo Night themes: "+variantList(), "info")
		return nil
	case "install", "reinstall", "sync", "update":
		report, err := installThemes(ctx, true)
		if err != nil {
			return err
		}
		ctx.Notify(fmt.Sprintf("Installed %d Tokyo Night theme(s). Reloading resources.", len(report.Written)), "info")
		return ctx.Reload()
	case "current", "status":
		current := ctx.UITheme().Name
		if current == "" {
			current = "unknown"
		}
		ctx.Notify("Current theme: "+current, "info")
		return nil
	}

	variant, ok := findVariant(fields[0])
	if !ok {
		ctx.Notify(fmt.Sprintf("Unknown Tokyo Night variant %q. Available: %s", fields[0], variantList()), "warn")
		return nil
	}
	return applyVariant(ctx, variant)
}

func onSessionStart(ctx sdk.Context, _ map[string]any) (any, error) {
	if ctx.Mode() != "tui" {
		return nil, nil
	}
	report, err := installThemes(ctx, false)
	if err != nil {
		return nil, err
	}
	if len(report.Written) > 0 {
		ctx.Notify(fmt.Sprintf("Installed %d Tokyo Night theme(s). Use /tokyo-night to switch variants.", len(report.Written)), "info")
	}
	restoreConfiguredTheme(ctx)
	return nil, nil
}

func Extension() *sdk.Extension {
	e := sdk.New("tokyo-night")

	e.Command("tokyo-night", "List, install, or apply the bundled Tokyo Night themes.", runCommand)
	e.OnSessionStart(onSessionStart)

	return e
}
