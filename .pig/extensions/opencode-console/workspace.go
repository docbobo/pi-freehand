package opencode_console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	defaultServer  = "https://opencode.ai/console"
	fallbackPlugin = "0.1.16"
)

func dataHome() string {
	if v := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); v != "" {
		return filepath.Join(v, "opencode-console")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".local", "share", "opencode-console")
	}
	return filepath.Join(os.TempDir(), "opencode-console")
}

func cacheHome() string {
	if v := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); v != "" {
		return filepath.Join(v, "opencode-console")
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".cache", "opencode-console")
	}
	return filepath.Join(os.TempDir(), "opencode-console-cache")
}

func dataFile(name string) string  { return filepath.Join(dataHome(), name) }
func cacheFile(name string) string { return filepath.Join(cacheHome(), name) }

type credential struct {
	Type      string `json:"type"`
	Server    string `json:"server"`
	Access    string `json:"access"`
	Refresh   string `json:"refresh"`
	Expires   int64  `json:"expires"`
	AccountID string `json:"accountID"`
	Email     string `json:"email"`
	OrgID     string `json:"orgID"`
	OrgName   string `json:"orgName"`
	Key       string `json:"key"`
}

func (c *credential) owner() string {
	if c == nil {
		return ""
	}
	identity := c.AccountID
	if c.Type == "key" {
		sum := sha256.Sum256([]byte(c.Key))
		identity = hex.EncodeToString(sum[:])[:16]
	}
	var org any
	if c.Type == "oauth" && c.OrgID != "" {
		org = c.OrgID
	}
	parts := []any{c.Server, identity, org}
	raw, _ := json.Marshal(parts)
	return string(raw)
}

func (c *credential) token() string {
	if c == nil {
		return ""
	}
	if c.Type == "key" {
		return c.Key
	}
	return c.Access
}

func (c *credential) server() string {
	if c != nil && c.Server != "" {
		return strings.TrimRight(c.Server, "/")
	}
	if v := strings.TrimSpace(os.Getenv("OPENCODE_CONSOLE_SERVER")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return defaultServer
}

func (c *credential) expiredSoon() bool {
	if c == nil || c.Type == "key" {
		return false
	}
	return c.Expires > 0 && c.Expires-time.Now().UnixMilli() < 5*60*1000
}

// loadCredential mirrors the CLI's credential lookup: OPENCODE_API_KEY wins,
// then the private credential.json.
func loadCredential() *credential {
	if key := strings.TrimSpace(os.Getenv("OPENCODE_API_KEY")); key != "" {
		server := defaultServer
		if v := strings.TrimSpace(os.Getenv("OPENCODE_CONSOLE_SERVER")); v != "" {
			server = strings.TrimRight(v, "/")
		}
		return &credential{Type: "key", Server: server, Key: key}
	}
	raw, err := os.ReadFile(dataFile("credential.json"))
	if err != nil {
		return nil
	}
	var cred credential
	if err := json.Unmarshal(raw, &cred); err != nil {
		return nil
	}
	if cred.Type == "" {
		cred.Type = "oauth"
	}
	return &cred
}

func (c *credential) authHeaders() map[string]string {
	headers := map[string]string{"authorization": "Bearer " + c.token()}
	if c.Type == "oauth" && c.OrgID != "" {
		headers["x-org-id"] = c.OrgID
	}
	return headers
}

type instruction struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

type skillRef struct {
	Slug    string `json:"slug"`
	Version string `json:"version"`
}

type snapshot struct {
	Owner        string         `json:"owner"`
	Organization string         `json:"organization"`
	Fetched      int64          `json:"fetched"`
	Config       map[string]any `json:"config"`
	Watches      bool           `json:"watches"`
	Instructions []instruction  `json:"instructions"`
	Skills       []skillRef     `json:"skills"`
	Status       map[string]any `json:"status"`
}

type modelEntry struct {
	Type         string          `json:"type"`
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Modalities   json.RawMessage `json:"modalities"`
	Capabilities json.RawMessage `json:"capabilities"`
	Limit        json.RawMessage `json:"limit"`
	Cost         json.RawMessage `json:"cost"`
	API          json.RawMessage `json:"api"`
}

type providerDocument struct {
	Name   string                `json:"name"`
	Models map[string]modelEntry `json:"models"`
}

type modelsCache struct {
	Owner     string                      `json:"owner"`
	Providers string                      `json:"providers"`
	Document  map[string]providerDocument `json:"document"`
}

type workspace struct {
	cred         *credential
	token        string
	server       string
	owner        string
	organization string
	snapshot     *snapshot
	models       modelsCache
	plugin       string
}

func (w *workspace) signedIn() bool {
	return w != nil && w.token != ""
}

func (w *workspace) config() map[string]any {
	if w == nil || w.snapshot == nil {
		return nil
	}
	return w.snapshot.Config
}

func (w *workspace) instructionsText() string {
	if w == nil || w.snapshot == nil || len(w.snapshot.Instructions) == 0 {
		return ""
	}
	parts := make([]string, 0, len(w.snapshot.Instructions))
	for _, instruction := range w.snapshot.Instructions {
		parts = append(parts, "## "+instruction.Name+"\n\n"+strings.TrimSpace(instruction.Content))
	}
	return strings.Join(parts, "\n\n")
}

func pluginVersion() string {
	path, err := resolveCLI()
	if err == nil {
		pkg := filepath.Join(filepath.Dir(path), "package.json")
		if raw, err := os.ReadFile(pkg); err == nil {
			var parsed struct {
				Version string `json:"version"`
			}
			if json.Unmarshal(raw, &parsed) == nil && parsed.Version != "" {
				return parsed.Version
			}
		}
	}
	return fallbackPlugin
}

func (w *workspace) pluginHeader() string {
	return "opencode-console/" + w.plugin
}

// loadWorkspace reads the cached workspace CLI state and refreshes it when the
// snapshot is missing, belongs to another sign-in or is older than a minute.
func loadWorkspace(ctx context.Context, force bool) (*workspace, error) {
	cred := loadCredential()
	if cred == nil {
		return &workspace{server: defaultServer, plugin: pluginVersion()}, nil
	}
	if cred.expiredSoon() {
		if token, err := freshToken(ctx); err == nil {
			cred.Access = token
			// The CLI rewrote credential.json; reload its expiry and org data.
			if reloaded := loadCredential(); reloaded != nil {
				cred = reloaded
			}
		}
	}
	w := &workspace{
		cred:   cred,
		token:  cred.token(),
		server: cred.server(),
		owner:  cred.owner(),
		plugin: pluginVersion(),
	}
	if w.token == "" {
		return w, nil
	}
	w.organization = cred.OrgName
	if err := w.refreshSnapshot(ctx, force); err != nil && w.snapshot == nil {
		// A stale cache is better than no workspace at all.
		_ = w.readSnapshot()
	}
	if w.snapshot == nil {
		return w, nil
	}
	if w.organization == "" {
		w.organization = w.snapshot.Organization
	}
	if err := w.readModels(ctx, force); err != nil {
		return w, err
	}
	return w, nil
}

func (w *workspace) readSnapshot() error {
	raw, err := os.ReadFile(cacheFile("config.json"))
	if err != nil {
		return err
	}
	var snap snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return err
	}
	w.snapshot = &snap
	return nil
}

func (w *workspace) snapshotStale() bool {
	if w.snapshot == nil {
		return true
	}
	if w.snapshot.Owner != "" && w.owner != "" && w.snapshot.Owner != w.owner {
		return true
	}
	return time.Now().UnixMilli()-w.snapshot.Fetched > 60_000
}

func (w *workspace) refreshSnapshot(ctx context.Context, force bool) error {
	if !force {
		if err := w.readSnapshot(); err == nil && !w.snapshotStale() {
			return nil
		}
	}
	if _, err := runCLI(ctx, 20*time.Second, nil, "sync"); err != nil {
		// The CLI may be absent; fall back to the Console API directly.
		if httpErr := w.fetchSnapshotHTTP(ctx); httpErr == nil {
			return nil
		}
		return err
	}
	if err := w.readSnapshot(); err != nil {
		return w.fetchSnapshotHTTP(ctx)
	}
	return nil
}

func (w *workspace) fetchSnapshotHTTP(ctx context.Context) error {
	var config map[string]any
	headers, err := w.do(ctx, http.MethodGet, "/api/v2/config", nil, &config)
	if err != nil {
		return err
	}
	snap := &snapshot{Owner: w.owner, Organization: w.organization, Fetched: time.Now().UnixMilli(), Config: config}
	snap.Watches = headers.Get("x-opencode-event-watches") == "1"
	if headers.Get("x-opencode-instructions-skills") == "1" {
		var instructions struct {
			Instructions []instruction `json:"instructions"`
		}
		if _, err := w.do(ctx, http.MethodGet, "/api/v2/instructions", nil, &instructions); err == nil {
			snap.Instructions = instructions.Instructions
		}
		var skills struct {
			Skills []skillRef `json:"skills"`
		}
		if _, err := w.do(ctx, http.MethodGet, "/api/v2/skills", nil, &skills); err == nil {
			snap.Skills = skills.Skills
		}
	}
	w.snapshot = snap
	return nil
}

// readModels reads the cached catalog when it belongs to this sign-in and the
// workspace's provider configuration has not changed, otherwise it fetches it.
func (w *workspace) readModels(ctx context.Context, force bool) error {
	providersHash := w.providersHash()
	if !force {
		raw, err := os.ReadFile(cacheFile("pi-models.json"))
		if err == nil {
			var cached modelsCache
			if json.Unmarshal(raw, &cached) == nil && cached.Owner == w.owner && cached.Providers == providersHash && len(cached.Document) > 0 {
				w.models = cached
				return nil
			}
		}
	}
	document := map[string]providerDocument{}
	_, err := w.do(ctx, http.MethodGet, "/api/v1/models", nil, &document)
	if err != nil {
		raw, readErr := os.ReadFile(cacheFile("pi-models.json"))
		if readErr == nil {
			var cached modelsCache
			if json.Unmarshal(raw, &cached) == nil && len(cached.Document) > 0 {
				w.models = cached
				return nil
			}
		}
		return err
	}
	w.models = modelsCache{Owner: w.owner, Providers: providersHash, Document: document}
	raw, err := json.Marshal(w.models)
	if err == nil {
		_ = os.MkdirAll(cacheHome(), 0o700)
		_ = os.WriteFile(cacheFile("pi-models.json"), raw, 0o600)
	}
	return nil
}

func (w *workspace) providersHash() string {
	if w.snapshot == nil || w.snapshot.Config == nil {
		return ""
	}
	raw, _ := json.Marshal(w.snapshot.Config["providers"])
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type httpHeaders map[string][]string

func (h httpHeaders) Get(key string) string {
	for name, values := range h {
		if strings.EqualFold(name, key) && len(values) > 0 {
			return values[0]
		}
	}
	return ""
}

func (w *workspace) do(ctx context.Context, method, path string, body any, out any) (httpHeaders, error) {
	if !w.signedIn() {
		return nil, errors.New("OpenCode Console isn't signed in")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(ctx, method, w.server+path, reader)
	if err != nil {
		return nil, err
	}
	for key, value := range w.cred.authHeaders() {
		req.Header.Set(key, value)
	}
	req.Header.Set("x-opencode-plugin", w.pluginHeader())
	if body != nil {
		req.Header.Set("content-type", "application/json")
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var problem struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &problem)
		message := strings.TrimSpace(problem.Message)
		if message == "" {
			message = strings.TrimSpace(string(raw))
		}
		if message == "" {
			message = resp.Status
		}
		return httpHeaders(resp.Header), fmt.Errorf("%s", message)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return httpHeaders(resp.Header), fmt.Errorf("decode %s: %w", path, err)
		}
	}
	return httpHeaders(resp.Header), nil
}

func (w *workspace) number(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case int:
		return float64(typed)
	case json.Number:
		f, _ := typed.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(typed, 64)
		return f
	default:
		return 0
	}
}

// readCachedModels loads the cached model catalog without network access.
func (w *workspace) readCachedModels() error {
	raw, err := os.ReadFile(cacheFile("pi-models.json"))
	if err != nil {
		return err
	}
	var cached modelsCache
	if err := json.Unmarshal(raw, &cached); err != nil {
		return err
	}
	if len(cached.Document) == 0 {
		return errors.New("empty model catalog")
	}
	w.models = cached
	return nil
}

// loadCachedWorkspace builds the workspace from local files only. The factory
// and session_start use it so the workspace's models exist before the host
// selects a model; the first turn start refreshes it with the network.
func loadCachedWorkspace() *workspace {
	cred := loadCredential()
	if cred == nil {
		return &workspace{server: defaultServer, plugin: pluginVersion()}
	}
	w := &workspace{
		cred:   cred,
		token:  cred.token(),
		server: cred.server(),
		owner:  cred.owner(),
		plugin: pluginVersion(),
	}
	w.organization = cred.OrgName
	if w.readSnapshot() == nil {
		if w.snapshot.Owner != "" && w.owner != "" && w.snapshot.Owner != w.owner {
			w.snapshot = nil
		} else {
			if w.organization == "" {
				w.organization = w.snapshot.Organization
			}
			if err := w.readCachedModels(); err == nil && w.models.Owner != "" && w.owner != "" && w.models.Owner != w.owner {
				w.models = modelsCache{}
			}
		}
	}
	return w
}
