package freehandui

import (
	"os"
	"path/filepath"
	"testing"
)

// rigPath resolves a path inside the rig checkout, so these tests do not
// depend on how deep the extension sits under the repository root.
func rigPath(t *testing.T, elem ...string) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".pig", "settings.json")); err == nil {
			return filepath.Join(append([]string{dir}, elem...)...)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no .pig/settings.json above %s", dir)
		}
		dir = parent
	}
}
