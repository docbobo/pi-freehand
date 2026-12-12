package prompt_arrow

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

// benchDir fills a temporary directory the size of a working tree's root and
// returns it with a few nested directories.
func benchDir(b *testing.B, entries int) string {
	b.Helper()
	dir := b.TempDir()
	for i := 0; i < entries; i++ {
		name := filepath.Join(dir, "file-"+strconv.Itoa(i)+".go")
		if err := os.WriteFile(name, []byte("package x\n"), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	for _, name := range []string{"extensions", "extensions/freehand", "vendor", "docs"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil {
			b.Fatal(err)
		}
	}
	return dir
}

func BenchmarkFindCompletion(b *testing.B) {
	cwd := benchDir(b, 500)
	for _, tc := range []struct{ name, text string }{
		{"no-at", "add a benchmark for the prompt"},
		{"at-empty", "read the file @"},
		{"at-narrowed", "read the file @file-4"},
		{"at-nested", "read the file @extensions/free"},
		{"closed", "user@host"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = findCompletion(tc.text, cwd)
			}
		})
	}
}

func BenchmarkListPaths(b *testing.B) {
	cwd := benchDir(b, 500)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = listPaths(cwd, "")
	}
}

func BenchmarkCompletionLines(b *testing.B) {
	e := &promptArrowEditor{
		completion: &completion{items: make([]string, 50), selected: 17},
	}
	for i := range e.completion.items {
		e.completion.items[i] = "extensions/freehand/ui" + strconv.Itoa(i) + ".go"
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = e.completionLines(80)
	}
}

func BenchmarkPlaceholderLine(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = placeholderLine(sdk.UITheme{}, 76)
	}
}
