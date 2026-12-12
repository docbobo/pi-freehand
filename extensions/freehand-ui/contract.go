package freehandui

// This file holds the small part of the harness's vocabulary the UI needs to
// read its output. The two extensions are separate Go modules, so these are
// copies, not imports: the transcript file is the interface between them.
// Keep the transcript names and the cd-prefix parser in step with
// extensions/freehand/transcript.go and extensions/freehand/bash_tool.go.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

const (
	transcriptName = "freehand-transcript.jsonl"
	noteType       = "freehand-note"
	meterType      = "freehand-meter"
)

// transcriptPath is the file the harness writes and the UI replays. It follows
// the session file, so a resumed session reads the same thread.
func transcriptPath(ctx sdk.Context) string {
	if file, err := ctx.GetSessionFile(); err == nil && file != nil && *file != "" {
		base := strings.TrimSuffix(filepath.Base(*file), ".jsonl")
		return filepath.Join(filepath.Dir(*file), base+"."+transcriptName)
	}
	return filepath.Join(os.TempDir(), "freehand-pig", fmt.Sprintf("%d-%s", os.Getpid(), transcriptName))
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

func mapValue(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

func numberValue(value any) (float64, bool) {
	switch number := value.(type) {
	case float64:
		return number, true
	case float32:
		return float64(number), true
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	case json.Number:
		parsed, err := number.Float64()
		return parsed, err == nil
	}
	return 0, false
}

func numberOrZero(value any) float64 {
	number, _ := numberValue(value)
	return number
}

// cwdPath joins a requested directory onto the session's and expands a leading
// ~, without looking at the filesystem. The bash tool resolves the directory
// it runs in; the thread uses the same rules only to compare paths.
func cwdPath(session, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return session, nil
	}
	if requested == "~" || strings.HasPrefix(requested, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("cwd %q: %v", requested, err)
		}
		requested = filepath.Join(home, strings.TrimPrefix(requested, "~"))
	}
	directory := requested
	if !filepath.IsAbs(directory) {
		directory = filepath.Join(session, directory)
	}
	return filepath.Clean(directory), nil
}
