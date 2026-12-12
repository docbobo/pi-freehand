package opencode_console

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

var v1Suffix = regexp.MustCompile(`/v1/?$`)

var apiOrder = []struct {
	name   string
	target string
}{
	{"messages", "anthropic-messages"},
	{"responses", "openai-responses"},
	{"chat-completions", "openai-completions"},
	{"generate-content", "google-generative-ai"},
}

func object(raw json.RawMessage) map[string]any {
	var value map[string]any
	_ = json.Unmarshal(raw, &value)
	return value
}

func stringValue(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}

func boolValue(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case map[string]any:
		return boolValue(typed["supported"])
	}
	return false
}

func firstValue(value any) any {
	if object, ok := value.(map[string]any); ok {
		keys := make([]string, 0, len(object))
		for key := range object {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if len(keys) > 0 {
			return object[keys[0]]
		}
	}
	return value
}

func (w *workspace) modelAPI(entry modelEntry) (string, string, bool) {
	api := object(entry.API)
	for _, candidate := range apiOrder {
		if configured, ok := api[candidate.name].(map[string]any); ok {
			baseURL := stringValue(configured["base_url"])
			if baseURL != "" {
				return candidate.target, baseURL, true
			}
		}
	}
	return "", "", false
}

func (w *workspace) providerHeaders(provider string) map[string]any {
	config := w.config()
	if config == nil {
		return nil
	}
	providers, _ := config["providers"].(map[string]any)
	entry, _ := providers[provider].(map[string]any)
	headers, _ := entry["headers"].(map[string]any)
	if headers == nil {
		return nil
	}
	out := make(map[string]any, len(headers))
	for key, value := range headers {
		out[key] = value
	}
	return out
}

func (w *workspace) providerName(provider string, doc providerDocument) string {
	if doc.Name != "" {
		return doc.Name
	}
	config := w.config()
	if config != nil {
		if providers, ok := config["providers"].(map[string]any); ok {
			if entry, ok := providers[provider].(map[string]any); ok {
				if name := stringValue(entry["name"]); name != "" {
					return name
				}
			}
		}
	}
	return provider
}

// modelDefinition is the JS Pi extension's N(): the workspace's model entry
// flattened into the model object Pi's registry expects.
func (w *workspace) modelDefinition(provider string, entry modelEntry) (map[string]any, bool) {
	if entry.Type != "" && entry.Type != "chat" {
		return nil, false
	}
	api, baseURL, ok := w.modelAPI(entry)
	if !ok {
		return nil, false
	}
	if api == "anthropic-messages" {
		baseURL = v1Suffix.ReplaceAllString(baseURL, "")
	}

	modalities := object(entry.Modalities)
	input := []string{"text"}
	if rawInput, ok := modalities["input"].([]any); ok {
		for _, item := range rawInput {
			if name := stringValue(item); strings.HasPrefix(name, "image") {
				input = []string{"text", "image"}
				break
			}
		}
	}
	if output, ok := modalities["output"].([]any); ok {
		hasText, hasAudio := false, false
		for _, item := range output {
			name := stringValue(item)
			if name == "text" {
				hasText = true
			}
			if name == "audio" {
				hasAudio = true
			}
		}
		if hasAudio && !hasText {
			return nil, false
		}
	}

	capabilities := object(entry.Capabilities)
	if tools, ok := capabilities["tools"].(map[string]any); ok {
		if supported, present := tools["supported"]; present && supported == false {
			return nil, false
		}
	}
	reasoning := boolValue(capabilities["reasoning"])

	limits := object(entry.Limit)
	cost := object(entry.Cost)
	text, _ := cost["text"].(map[string]any)
	inputCost, _ := text["input"].(map[string]any)
	outputCost, _ := text["output"].(map[string]any)
	cache, _ := inputCost["cache"].(map[string]any)
	var cacheWrite float64
	if cache != nil {
		if value, exists := cache["write"]; exists {
			cacheWrite = w.number(firstValue(value))
		} else if explicit, ok := cache["explicit"].(map[string]any); ok {
			cacheWrite = w.number(firstValue(explicit["write"]))
		}
	}

	name := entry.Name
	if name == "" {
		name = entry.ID
	}
	model := map[string]any{
		"id":            entry.ID,
		"name":          name,
		"api":           api,
		"provider":      provider,
		"baseUrl":       baseURL,
		"reasoning":     reasoning,
		"input":         input,
		"contextWindow": int(w.number(limits["context"])),
		"maxTokens":     int(w.number(limits["output"])),
		"cost": map[string]any{
			"input":      w.number(inputCost["price"]),
			"output":     w.number(outputCost["price"]),
			"cacheRead":  w.number(cache["read"]),
			"cacheWrite": cacheWrite,
		},
		"headers": map[string]any{"x-opencode-plugin": w.pluginHeader()},
	}
	if model["contextWindow"].(int) == 0 {
		model["contextWindow"] = 128000
	}
	if model["maxTokens"].(int) == 0 {
		model["maxTokens"] = 16384
	}
	if api == "openai-completions" {
		model["compat"] = map[string]any{
			"supportsStore":         false,
			"supportsDeveloperRole": false,
			"supportsStrictMode":    true,
			"maxTokensField":        "max_tokens",
		}
	}
	return model, true
}

func (w *workspace) providerConfig(provider string, doc providerDocument) map[string]any {
	models := make([]map[string]any, 0, len(doc.Models))
	names := make([]string, 0, len(doc.Models))
	for id := range doc.Models {
		names = append(names, id)
	}
	sort.Strings(names)
	for _, id := range names {
		entry := doc.Models[id]
		if entry.ID == "" {
			entry.ID = id
		}
		if model, ok := w.modelDefinition(provider, entry); ok {
			models = append(models, model)
		}
	}
	config := map[string]any{
		"name":   w.providerName(provider, doc),
		"models": models,
		"apiKey": w.token,
	}
	if headers := w.providerHeaders(provider); len(headers) > 0 {
		config["headers"] = headers
	}
	return config
}

func (w *workspace) desiredProviders() map[string]providerDocument {
	desired := map[string]providerDocument{}
	for name, doc := range w.models.Document {
		desired[name] = doc
	}
	config := w.config()
	if config != nil {
		for _, name := range []string{"opencode", "opencode-go"} {
			if _, ok := desired[name]; ok {
				continue
			}
			if providers, ok := config["providers"].(map[string]any); ok {
				if _, configured := providers[name]; configured {
					desired[name] = providerDocument{}
				}
			}
		}
	}
	return desired
}

func providerHash(doc providerDocument) string {
	raw, _ := json.Marshal(doc)
	return string(raw)
}

// applyProviders registers the workspace's model catalog with Pi. The host's
// own API implementations stream each model, so no per-API callback is needed.
func (s *service) applyProviders(ctx sdk.Context, ws *workspace) {
	if !ws.signedIn() {
		return
	}
	desired := ws.desiredProviders()
	s.mu.Lock()
	registered := make(map[string]bool, len(s.providers))
	for name := range s.providers {
		registered[name] = true
	}
	s.mu.Unlock()

	for name := range registered {
		if _, ok := desired[name]; ok {
			continue
		}
		if err := ctx.ModelRegistry().UnregisterProvider(name); err == nil {
			s.mu.Lock()
			delete(s.providers, name)
			s.mu.Unlock()
		}
	}

	names := make([]string, 0, len(desired))
	for name := range desired {
		names = append(names, name)
	}
	sort.Strings(names)
	var firstErr error
	for _, name := range names {
		doc := desired[name]
		hash := providerHash(doc) + "\x00" + ws.token + "\x00" + ws.providersHash()
		s.mu.Lock()
		previous := s.providerHashes[name]
		s.mu.Unlock()
		if previous == hash && registered[name] {
			continue
		}
		config := ws.providerConfig(name, doc)
		if err := ctx.ModelRegistry().RegisterProvider(name, sdk.ProviderConfig(config)); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		s.mu.Lock()
		s.providers[name] = true
		s.providerHashes[name] = hash
		s.mu.Unlock()
	}
	if firstErr != nil {
		ctx.Notify("OpenCode Console couldn't register the workspace's models: "+firstErr.Error(), "warning")
	}
}

func (w *workspace) preferredModel() (string, string) {
	providers := make([]string, 0, len(w.models.Document))
	for name := range w.models.Document {
		providers = append(providers, name)
	}
	sort.SliceStable(providers, func(i, j int) bool {
		if providers[i] == "opencode" {
			return true
		}
		if providers[j] == "opencode" {
			return false
		}
		return providers[i] < providers[j]
	})
	type candidate struct {
		provider string
		id       string
	}
	candidates := []candidate{}
	for _, provider := range providers {
		doc := w.models.Document[provider]
		ids := make([]string, 0, len(doc.Models))
		for id := range doc.Models {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			candidates = append(candidates, candidate{provider: provider, id: id})
		}
	}
	for _, preference := range []string{"sonnet", "opus", "haiku"} {
		for _, item := range candidates {
			lower := strings.ToLower(item.id)
			if strings.Contains(lower, "claude") && strings.Contains(lower, preference) {
				return item.provider, item.id
			}
		}
	}
	if len(candidates) > 0 {
		return candidates[0].provider, candidates[0].id
	}
	return "", ""
}

func (s *service) ensureModel(ctx sdk.Context, ws *workspace) {
	if !ws.signedIn() || len(ws.models.Document) == 0 {
		return
	}
	provider, id := ctx.ModelProvider(), ctx.Model()
	doc, ours := ws.models.Document[provider]
	if ours {
		if _, exists := doc.Models[id]; exists {
			return
		}
	} else if provider != "" && id != "" {
		return
	}
	preferredProvider, preferredID := ws.preferredModel()
	if preferredProvider == "" || preferredID == "" {
		return
	}
	_, _ = ctx.SetModelNamed(preferredProvider + "/" + preferredID)
}

func (s *service) applyMCP(ctx sdk.Context, ws *workspace) {
	config := ws.config()
	desired := map[string]string{}
	if config != nil {
		if servers, ok := config["mcp"].(map[string]any); ok {
			for name, raw := range servers {
				entry, _ := raw.(map[string]any)
				if stringValue(entry["type"]) != "remote" {
					continue
				}
				url := stringValue(entry["url"])
				if url == "" {
					continue
				}
				headers := map[string]any{}
				if configured, ok := entry["headers"].(map[string]any); ok {
					for key, value := range configured {
						headers[key] = value
					}
				}
				if ws.snapshot != nil && ws.snapshot.Watches {
					if sessionID, err := ctx.GetSessionID(); err == nil && sessionID != "" {
						headers["x-opencode-watch-session"] = sessionID
					}
				}
				pairs := []string{}
				keys := make([]string, 0, len(headers))
				for key := range headers {
					keys = append(keys, key)
				}
				sort.Strings(keys)
				for _, key := range keys {
					if value := stringValue(headers[key]); value != "" {
						pairs = append(pairs, key, value)
					}
				}
				rawHash, _ := json.Marshal(map[string]any{"url": url, "headers": headers})
				desired[name] = string(rawHash)
				s.mu.Lock()
				previous := s.mcp[name]
				s.mu.Unlock()
				if previous == desired[name] {
					continue
				}
				server := sdk.McpServerConfig{Type: "http", URL: url}
				if len(pairs) > 0 {
					server.Headers = sdk.NewOrderedStrings(pairs...)
				}
				if err := ctx.RegisterMcpServer(name, server); err != nil {
					ctx.Notify("OpenCode Console couldn't register MCP server "+name+": "+err.Error(), "warning")
					continue
				}
				s.mu.Lock()
				s.mcp[name] = desired[name]
				s.mu.Unlock()
			}
		}
	}
	s.mu.Lock()
	registered := make([]string, 0, len(s.mcp))
	for name := range s.mcp {
		registered = append(registered, name)
	}
	s.mu.Unlock()
	for _, name := range registered {
		if _, ok := desired[name]; ok {
			continue
		}
		ctx.UnregisterMcpServer(name)
		s.mu.Lock()
		delete(s.mcp, name)
		s.mu.Unlock()
	}
}

// queueProviders registers the cached catalog from the factory, before the
// host chooses its startup model. The registrations are applied when the
// extension loads; session_start re-applies them if the sign-in changed.
func (s *service) queueProviders(e *sdk.Extension, ws *workspace) {
	if !ws.signedIn() {
		return
	}
	desired := ws.desiredProviders()
	names := make([]string, 0, len(desired))
	for name := range desired {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		doc := desired[name]
		hash := providerHash(doc) + "\x00" + ws.token + "\x00" + ws.providersHash()
		config := ws.providerConfig(name, doc)
		e.RegisterProvider(name, sdk.ProviderConfig(config))
		s.mu.Lock()
		s.providers[name] = true
		s.providerHashes[name] = hash
		s.mu.Unlock()
	}
}
