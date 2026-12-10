package opencode_console

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type skillFile struct {
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Content string `json:"content"`
	SHA256  string `json:"sha256"`
}

type skillBundle struct {
	Slug    string      `json:"slug"`
	Version string      `json:"version"`
	Files   []skillFile `json:"files"`
}

func skillsDir() string { return filepath.Join(dataHome(), "pi", "skills") }

func (s *service) skillsPath() string {
	dir := skillsDir()
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return dir
	}
	return ""
}

func (w *workspace) fetchSkillBundle(ctx context.Context, slug string) (*skillBundle, error) {
	var bundle skillBundle
	_, err := w.do(ctx, http.MethodGet, "/api/v2/skills/"+slug+"?format=v2", nil, &bundle)
	if err != nil {
		return nil, err
	}
	return &bundle, nil
}

func (w *workspace) fetchSkillBlob(ctx context.Context, slug, digest string) ([]byte, error) {
	url := w.server + "/api/v2/skills/" + slug + "/blobs/" + digest
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	for key, value := range w.cred.authHeaders() {
		req.Header.Set(key, value)
	}
	req.Header.Set("x-opencode-plugin", w.pluginHeader())
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("fetch skill file: %s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 32<<20))
}

func readSkillState() map[string]string {
	raw, err := os.ReadFile(filepath.Join(dataHome(), "pi", "skills.json"))
	if err != nil {
		return map[string]string{}
	}
	var state map[string]string
	if json.Unmarshal(raw, &state) != nil {
		return map[string]string{}
	}
	return state
}

func writeSkillState(state map[string]string) {
	raw, err := json.Marshal(state)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Join(dataHome(), "pi"), 0o700)
	_ = os.WriteFile(filepath.Join(dataHome(), "pi", "skills.json"), raw, 0o600)
}

func randomSuffix() string {
	buffer := make([]byte, 6)
	if _, err := rand.Read(buffer); err != nil {
		return "tmp"
	}
	return hex.EncodeToString(buffer)
}

// rewriteSkillFrontmatter gives Pi's skill loader the fields it expects:
// a `name`, no opencode-specific autoinvoke metadata, and Pi's
// disable-model-invocation flag.
func rewriteSkillFrontmatter(content, slug string) string {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	if !strings.HasPrefix(content, "---\n") {
		return content
	}
	end := strings.Index(content[4:], "\n---\n")
	if end < 0 {
		return content
	}
	frontmatter := content[4 : 4+end]
	body := content[4+end+5:]
	lines := strings.Split(frontmatter, "\n")
	autoinvoke := false
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "name:") {
			continue
		}
		if strings.Contains(trimmed, `"opencode/autoinvoke"`) && strings.HasSuffix(trimmed, "false") {
			autoinvoke = true
			continue
		}
		if strings.HasPrefix(trimmed, "opencode/autoinvoke:") && strings.HasSuffix(trimmed, "false") {
			autoinvoke = true
			continue
		}
		if strings.HasPrefix(trimmed, "metadata:") && strings.TrimSpace(strings.TrimPrefix(trimmed, "metadata:")) == "" {
			continue
		}
		if strings.HasPrefix(trimmed, `"opencode/autoinvoke":`) {
			continue
		}
		kept = append(kept, line)
	}
	out := []string{"---", "name: " + slug}
	out = append(out, kept...)
	if autoinvoke {
		out = append(out, "disable-model-invocation: true")
	}
	out = append(out, "---")
	result := strings.Join(out, "\n") + "\n" + body
	return strings.TrimLeft(result, "\n")
}

func writeSkillBundle(bundle *skillBundle) error {
	dir := skillsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temp := filepath.Join(dir, "."+bundle.Slug+"."+randomSuffix()+".tmp")
	if err := os.MkdirAll(temp, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	for _, file := range bundle.Files {
		relative := strings.ReplaceAll(file.Path, "\\", "/")
		if relative == "" || strings.HasPrefix(relative, "/") || strings.Contains(relative, "..") {
			continue
		}
		target := filepath.Join(temp, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		content := file.Content
		if relative == "SKILL.md" {
			content = rewriteSkillFrontmatter(content, bundle.Slug)
		}
		if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
			return err
		}
	}
	destination := filepath.Join(dir, bundle.Slug)
	old := destination + "." + randomSuffix() + ".old"
	if _, err := os.Stat(destination); err == nil {
		if err := os.Rename(destination, old); err != nil {
			return err
		}
		defer os.RemoveAll(old)
	}
	if err := os.Rename(temp, destination); err != nil {
		return err
	}
	return nil
}

func (s *service) syncSkills(ctx context.Context, ws *workspace) {
	if !ws.signedIn() || ws.snapshot == nil {
		return
	}
	dir := skillsDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	state := readSkillState()
	known := map[string]bool{}
	for _, ref := range ws.snapshot.Skills {
		known[ref.Slug] = true
	}
	for slug := range state {
		if !known[slug] {
			_ = os.RemoveAll(filepath.Join(dir, slug))
			delete(state, slug)
		}
	}
	changed := false
	for _, ref := range ws.snapshot.Skills {
		destination := filepath.Join(dir, ref.Slug)
		_, statErr := os.Stat(destination)
		previous, tracked := state[ref.Slug]
		if statErr == nil && tracked && previous == ref.Version {
			continue
		}
		if statErr == nil && !tracked {
			// A skill the user authored themselves: never overwrite it.
			continue
		}
		bundle, err := ws.fetchSkillBundle(ctx, ref.Slug)
		if err != nil {
			continue
		}
		failed := false
		for index := range bundle.Files {
			if bundle.Files[index].Kind != "blob" {
				continue
			}
			content, err := ws.fetchSkillBlob(ctx, ref.Slug, bundle.Files[index].SHA256)
			if err != nil {
				failed = true
				break
			}
			bundle.Files[index].Content = string(content)
			bundle.Files[index].Kind = "text"
		}
		if failed {
			continue
		}
		if err := writeSkillBundle(bundle); err != nil {
			continue
		}
		state[ref.Slug] = ref.Version
		changed = true
	}
	if changed {
		writeSkillState(state)
	}
}
