package tokyo_night

import (
	"encoding/json"
	"path/filepath"
	"testing"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

func TestThemesDirFollowsTheAgentDirectory(t *testing.T) {
	root := t.TempDir()
	info, err := json.Marshal(map[string]string{"agentDir": root})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIG_EXT_HOST_INFO", string(info))
	dir, err := themesDir(sdk.Context{})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "themes"); dir != want {
		t.Fatalf("themesDir = %q, want %q", dir, want)
	}
}
