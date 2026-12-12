package opencode_console

import (
	"context"
	"strings"
	"sync"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

const (
	watchCustomType     = "opencode-console-watch"
	instructionsSection = "opencode_workspace_instructions"
)

type service struct {
	mu             sync.Mutex
	ws             *workspace
	providers      map[string]bool
	providerHashes map[string]string
	mcp            map[string]string
	lastPoll       time.Time
}

func Extension() *sdk.Extension {
	e := sdk.New("opencode-console")
	s := &service{
		providers:      map[string]bool{},
		providerHashes: map[string]string{},
		mcp:            map[string]string{},
	}
	s.registerWatchTools(e)
	if cached := loadCachedWorkspace(); cached.signedIn() {
		s.set(cached)
		s.queueProviders(e, cached)
	}

	e.Command("opencode-console", "Refresh the OpenCode Console workspace, its models, policies and MCP servers.", func(ctx sdk.Context, _ string) error {
		ws := s.refresh(ctx, true)
		if ws == nil || !ws.signedIn() {
			ctx.Notify("OpenCode Console isn't signed in. Run `npx @opencode/console login`.", "warning")
			return nil
		}
		ctx.Notify("OpenCode Console: refreshed "+workspaceLabel(ws), "info")
		return nil
	})

	e.OnSessionStart(func(ctx sdk.Context, _ map[string]any) (any, error) {
		s.sessionStart(ctx)
		return nil, nil
	})

	e.OnEvent(sdk.EventResourcesDiscover, func(ctx sdk.Context, _ map[string]any) (any, error) {
		if !s.servesProvider(ctx.ModelProvider()) {
			return nil, nil
		}
		ws := s.current()
		if ws == nil {
			return nil, nil
		}
		path := s.skillsPath()
		if path == "" {
			return nil, nil
		}
		return map[string]any{"skillPaths": []any{path}}, nil
	})

	e.OnEvent(sdk.EventBeforeAgentStart, func(ctx sdk.Context, data map[string]any) (any, error) {
		if !s.servesProvider(ctx.ModelProvider()) {
			return nil, nil
		}
		ws := s.current()
		if ws == nil {
			return nil, nil
		}
		options, _ := data["systemPromptOptions"].(map[string]any)
		if options != nil {
			if text := ws.instructionsText(); text != "" {
				if sections, ok := options["sections"].(*sdk.SystemPromptSections); ok && sections != nil {
					sections.Set(instructionsSection, text)
				}
			}
			if skills, ok := options["skills"].([]any); ok {
				options["skills"] = s.filterSkills(ctx, skills)
			}
		}
		return nil, nil
	})

	e.OnEvent(sdk.EventToolCall, func(ctx sdk.Context, data map[string]any) (any, error) {
		if !s.servesProvider(ctx.ModelProvider()) {
			return nil, nil
		}
		toolName, _ := data["toolName"].(string)
		input, _ := data["input"].(map[string]any)
		if input == nil {
			input = map[string]any{}
		}
		decision := s.toolCallDeny(ctx, toolName, input)
		if decision != nil && decision.Effect == "deny" {
			return map[string]any{"block": true, "reason": decision.Message}, nil
		}
		return nil, nil
	})

	e.OnEvent(sdk.EventUserBash, func(ctx sdk.Context, data map[string]any) (any, error) {
		if !s.servesProvider(ctx.ModelProvider()) {
			return nil, nil
		}
		command, _ := data["command"].(string)
		cwd, _ := data["cwd"].(string)
		if cwd == "" {
			cwd = ctx.Cwd()
		}
		decision := s.shellDeny(ctx, command, cwd, "bash")
		if decision == nil || decision.Effect != "deny" {
			return nil, nil
		}
		ctx.Notify(decision.Message, "error")
		return map[string]any{"result": map[string]any{
			"output":    decision.Message + "\n",
			"exitCode":  1,
			"cancelled": false,
			"truncated": false,
		}}, nil
	})

	e.OnEvent(sdk.EventInput, func(ctx sdk.Context, data map[string]any) (any, error) {
		if !s.servesProvider(ctx.ModelProvider()) {
			return nil, nil
		}
		text, _ := data["text"].(string)
		match := skillCommandPattern.FindStringSubmatch(text)
		if match == nil {
			return nil, nil
		}
		decision := s.skillDeny(ctx, match[1])
		if decision == nil || decision.Effect != "deny" {
			return nil, nil
		}
		ctx.Notify(decision.Message, "error")
		return map[string]any{"action": "handled"}, nil
	})

	e.OnEvent(sdk.EventBeforeProviderRequest, func(ctx sdk.Context, data map[string]any) (any, error) {
		if !s.signedIn() {
			return nil, nil
		}
		decision := s.providerRequestDeny(ctx, data)
		if decision == nil || decision.Effect != "deny" {
			return nil, nil
		}
		ctx.Notify(decision.Message, "error")
		ctx.Abort()
		return nil, nil
	})

	e.OnEvent(sdk.EventCacheWarmingDecision, func(ctx sdk.Context, data map[string]any) (any, error) {
		if !s.signedIn() {
			return nil, nil
		}
		decision := s.providerRequestDeny(ctx, data)
		if decision != nil && decision.Effect == "deny" {
			return map[string]any{"action": "stop"}, nil
		}
		return nil, nil
	})

	e.OnEvent(sdk.EventTurnStart, func(ctx sdk.Context, _ map[string]any) (any, error) {
		if !s.servesProvider(ctx.ModelProvider()) {
			return nil, nil
		}
		s.refresh(ctx, false)
		s.pollWatches(ctx)
		return nil, nil
	})

	e.OnEvent(sdk.EventToolExecutionEnd, func(ctx sdk.Context, data map[string]any) (any, error) {
		if !s.signedIn() {
			return nil, nil
		}
		command := toolCommand(data)
		if command != "" {
			s.maybeWatchShell(ctx, command, toolOutput(data))
		}
		s.pollWatches(ctx)
		return nil, nil
	})

	return e
}

func workspaceLabel(ws *workspace) string {
	if ws == nil {
		return ""
	}
	if ws.organization != "" {
		return ws.organization
	}
	return ws.server
}

func (s *service) current() *workspace {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ws
}

func (s *service) set(ws *workspace) {
	s.mu.Lock()
	s.ws = ws
	s.mu.Unlock()
}

func (s *service) signedIn() bool {
	if ws := s.current(); ws != nil {
		return ws.signedIn()
	}
	return loadCredential() != nil
}

// consoleProviderNames are the providers an OpenCode Console workspace serves
// even before its cached model catalog has loaded.
var consoleProviderNames = map[string]bool{"opencode": true, "opencode-go": true}

// servesProvider reports whether provider belongs to the signed-in Console
// workspace: one in its model catalog, or one of its fixed provider names. The
// workspace's instructions, skill filtering, turn-start refresh and policy
// checks apply only to those runs, so a session on another provider neither
// receives Console instructions nor pays for a Console CLI check on every
// request.
func (s *service) servesProvider(provider string) bool {
	if provider == "" || !s.signedIn() {
		return false
	}
	if consoleProviderNames[provider] {
		return true
	}
	ws := s.current()
	if ws == nil {
		return false
	}
	_, ok := ws.desiredProviders()[provider]
	return ok
}

func (s *service) sessionStart(ctx sdk.Context) {
	// Starting a session never waits on the CLI or the network. The factory
	// already loaded the cached workspace; if it did not, read the same local
	// files now. The fresh snapshot is fetched at the first turn start, before
	// the request needs it, and by the /opencode-console command.
	ws := s.current()
	if ws == nil {
		ws = loadCachedWorkspace()
		s.set(ws)
	}
	if ws == nil || !ws.signedIn() {
		ctx.Notify("OpenCode Console isn't signed in. Run `npx @opencode/console login`.", "warning")
		return
	}
	s.apply(ctx, ws)
	if ws.snapshot != nil && ws.snapshot.Status != nil {
		message := stringValue(ws.snapshot.Status["message"])
		url := stringValue(ws.snapshot.Status["url"])
		if message != "" {
			if url != "" {
				message += ": " + url
			}
			ctx.Notify(message, "warning")
		}
	}
	s.syncSkills(signalContext(ctx), ws)
}

// refresh reloads the workspace when its snapshot is stale and applies the
// parts that can change between turns: models, MCP servers and the default model.
func (s *service) refresh(ctx sdk.Context, force bool) *workspace {
	current := s.current()
	if !force && current != nil && current.snapshot != nil && !current.snapshotStale() && !current.cred.expiredSoon() {
		s.apply(ctx, current)
		return current
	}
	ws, err := loadWorkspace(signalContext(ctx), force)
	if err != nil {
		ctx.Notify("OpenCode Console couldn't refresh the workspace: "+err.Error(), "warning")
		if current != nil {
			s.apply(ctx, current)
			return current
		}
		return nil
	}
	s.set(ws)
	if ws == nil || !ws.signedIn() {
		return ws
	}
	s.apply(ctx, ws)
	return ws
}

// apply publishes the parts of a workspace that can change between turns:
// models, MCP servers and the default model. Both paths of refresh call it, so
// a cached workspace is still registered on a session started right after
// another one.
func (s *service) apply(ctx sdk.Context, ws *workspace) {
	s.applyProviders(ctx, ws)
	s.applyMCP(ctx, ws)
	s.ensureModel(ctx, ws)
}

func (s *service) providerRequestDeny(ctx sdk.Context, data map[string]any) *policyDecision {
	provider := ""
	if model, ok := data["model"].(map[string]any); ok {
		provider = stringValue(model["provider"])
	}
	if provider == "" {
		provider = ctx.ModelProvider()
	}
	if !s.servesProvider(provider) {
		return nil
	}
	return s.providerDeny(ctx, provider)
}

func toolCommand(data map[string]any) string {
	for _, key := range []string{"args", "input"} {
		arguments, _ := data[key].(map[string]any)
		if command := stringValue(arguments["command"]); command != "" {
			return command
		}
	}
	return ""
}

func toolOutput(data map[string]any) string {
	result, _ := data["result"].(map[string]any)
	if result == nil {
		return stringValue(data["output"])
	}
	if structured, ok := result["structuredContent"].(map[string]any); ok {
		if output := stringValue(structured["output"]); output != "" {
			return output
		}
	}
	if structured, ok := result["structured_content"].(map[string]any); ok {
		if output := stringValue(structured["output"]); output != "" {
			return output
		}
	}
	if output := stringValue(result["output"]); output != "" {
		return output
	}
	if content, ok := result["content"].([]any); ok {
		var builder strings.Builder
		for _, block := range content {
			if object, ok := block.(map[string]any); ok {
				builder.WriteString(stringValue(object["text"]))
			}
		}
		return builder.String()
	}
	return stringValue(result["text"])
}

// signalContext is the run's cancellation when a run is active, and a
// background context outside one (session_start, a tool call, a command).
func signalContext(ctx sdk.Context) context.Context {
	if signal := ctx.Signal(); signal != nil {
		return signal
	}
	return context.Background()
}
