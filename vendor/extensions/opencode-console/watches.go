package opencode_console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

type watchRecord struct {
	ID         string         `json:"id"`
	SessionID  string         `json:"sessionID"`
	RoutingKey string         `json:"routingKey"`
	Mode       string         `json:"mode"`
	ExpiresAt  string         `json:"expiresAt"`
	ServerSlug string         `json:"serverSlug"`
	EventType  string         `json:"eventType"`
	Arguments  map[string]any `json:"arguments"`
}

type watchEvent struct {
	ID         string         `json:"id"`
	WatchID    string         `json:"watchID"`
	SessionID  string         `json:"sessionID"`
	Source     string         `json:"source"`
	Kind       string         `json:"kind"`
	Title      string         `json:"title"`
	Body       string         `json:"body"`
	URL        string         `json:"url"`
	Status     any            `json:"status"`
	EventName  string         `json:"eventName"`
	OccurredAt string         `json:"occurredAt"`
	Data       map[string]any `json:"data"`
}

type eventType struct {
	Server      string         `json:"server"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func watchLabel(item watchRecord) string {
	if item.ServerSlug != "" && item.EventType != "" {
		return item.ServerSlug + " " + item.EventType
	}
	return item.RoutingKey
}

func watchText(item watchRecord) string {
	return fmt.Sprintf("%s (%s) until %s", watchLabel(item), item.ID, item.ExpiresAt)
}

func eventsText(events []watchEvent) string {
	if len(events) == 0 {
		return ""
	}
	var builder strings.Builder
	if len(events) == 1 {
		builder.WriteString("Something this session watches through OpenCode Console changed.\n\n")
	} else {
		fmt.Fprintf(&builder, "%d things this session watches through OpenCode Console changed.\n\n", len(events))
	}
	for _, event := range events {
		title := event.Title
		if title == "" {
			title = event.EventName
		}
		if title == "" {
			title = event.Kind
		}
		if title != "" {
			builder.WriteString("## " + title + "\n\n")
		}
		if event.Body != "" {
			body := event.Body
			if len([]rune(body)) > 2000 {
				body = string([]rune(body)[:2000]) + "…"
			}
			builder.WriteString(body + "\n\n")
		}
		if event.URL != "" {
			builder.WriteString(event.URL + "\n\n")
		}
	}
	return strings.TrimSpace(builder.String())
}

func (s *service) watchToolsEnabled(ws *workspace) bool {
	return ws.signedIn() && ws.snapshot != nil && ws.snapshot.Watches
}

func (s *service) registerWatchTools(e *sdk.Extension) {
	e.Tool(
		"console_watch_watch",
		"Wake this session when a Slack thread, a GitHub pull request, issue, commit or Actions run changes, or one of the workspace's MCP servers sends an event `console_watch_events` lists. Use it for anything not watched automatically.",
		sdk.Schema{
			"type": "object",
			"properties": map[string]any{
				"target":    map[string]any{"type": "string", "description": "A Slack message or thread link, a GitHub pull request, issue, commit or Actions run link, owner/repo#123, or owner/repo@<commit SHA>"},
				"server":    map[string]any{"type": "string", "description": "Instead of target: the server of an event type `console_watch_events` lists"},
				"event":     map[string]any{"type": "string", "description": "The event type's name, with server"},
				"arguments": map[string]any{"type": "object", "description": "The event type's arguments, as its input schema describes"},
				"minutes":   map[string]any{"type": "integer", "minimum": 1, "maximum": 20160, "description": "How long to watch from now, in minutes"},
			},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
			ws := s.current()
			if !s.watchToolsEnabled(ws) {
				return nil, sdk.NewToolError("Event watches are off for this OpenCode Console workspace.")
			}
			sessionID, err := ctx.GetSessionID()
			if err != nil || sessionID == "" {
				return nil, sdk.NewToolError("opencode-console doesn't know which session this is yet")
			}
			target, _ := params["target"].(string)
			server, _ := params["server"].(string)
			event, _ := params["event"].(string)
			if (target == "") == (server == "" && event == "") || (server == "") != (event == "") {
				return nil, sdk.NewToolError("watch takes a target, or a server and event with the event's arguments as an object, not both")
			}
			body := map[string]any{"sessionID": sessionID}
			if target != "" {
				body["target"] = target
			} else {
				body["server"] = server
				body["event"] = event
				arguments, _ := params["arguments"].(map[string]any)
				if arguments == nil {
					arguments = map[string]any{}
				}
				body["arguments"] = arguments
			}
			if minutes, ok := params["minutes"]; ok {
				body["minutes"] = minutes
			}
			var record watchRecord
			if _, err := ws.do(signalContext(ctx), http.MethodPost, "/api/event-watches", body, &record); err != nil {
				return nil, sdk.NewToolError("OpenCode Console didn't answer: " + err.Error())
			}
			return sdk.ToolResult{Content: "Watching " + watchLabel(record) + " until " + record.ExpiresAt + " (" + record.ID + ").", Details: record}, nil
		})

	e.Tool(
		"console_watch_unwatch",
		"Stop a watch this session keeps, by the ID `console_watch_watches` lists, when the user asks.",
		sdk.Schema{
			"type":       "object",
			"properties": map[string]any{"id": map[string]any{"type": "string"}},
			"required":   []string{"id"},
		},
		func(ctx sdk.Context, params map[string]any) (any, error) {
			ws := s.current()
			if !s.watchToolsEnabled(ws) {
				return nil, sdk.NewToolError("Event watches are off for this OpenCode Console workspace.")
			}
			sessionID, _ := ctx.GetSessionID()
			id, _ := params["id"].(string)
			if id == "" {
				return nil, sdk.NewToolError("unwatch needs a watch ID")
			}
			items, err := s.listWatches(signalContext(ctx), ws)
			if err != nil {
				return nil, sdk.NewToolError(err.Error())
			}
			owned := false
			for _, item := range items {
				if item.ID == id && item.SessionID == sessionID {
					owned = true
					break
				}
			}
			if !owned {
				return nil, sdk.NewToolError("This session has no watch " + id)
			}
			if _, err := ws.do(signalContext(ctx), http.MethodDelete, "/api/event-watches/"+id, nil, nil); err != nil {
				return nil, sdk.NewToolError("OpenCode Console didn't answer: " + err.Error())
			}
			return "Stopped watch " + id + ".", nil
		})

	e.Tool(
		"console_watch_watches",
		"List what this session watches, with each watch's ID and when it ends.",
		sdk.Schema{"type": "object", "properties": map[string]any{}},
		func(ctx sdk.Context, _ map[string]any) (any, error) {
			ws := s.current()
			if !s.watchToolsEnabled(ws) {
				return nil, sdk.NewToolError("Event watches are off for this OpenCode Console workspace.")
			}
			sessionID, _ := ctx.GetSessionID()
			items, err := s.listWatches(signalContext(ctx), ws)
			if err != nil {
				return nil, sdk.NewToolError(err.Error())
			}
			mine := []watchRecord{}
			for _, item := range items {
				if item.SessionID == sessionID {
					mine = append(mine, item)
				}
			}
			if len(mine) == 0 {
				return "This session watches nothing.", nil
			}
			lines := make([]string, 0, len(mine))
			for _, item := range mine {
				lines = append(lines, watchText(item))
			}
			return strings.Join(lines, "\n"), nil
		})

	e.Tool(
		"console_watch_events",
		"List the event types `console_watch_watch` can follow on the workspace's MCP servers, with each one's server, name, description and input schema.",
		sdk.Schema{"type": "object", "properties": map[string]any{}},
		func(ctx sdk.Context, _ map[string]any) (any, error) {
			ws := s.current()
			if !s.watchToolsEnabled(ws) {
				return nil, sdk.NewToolError("Event watches are off for this OpenCode Console workspace.")
			}
			var response struct {
				Types []eventType `json:"types"`
			}
			if _, err := ws.do(signalContext(ctx), http.MethodGet, "/api/event-watches/types", nil, &response); err != nil {
				return nil, sdk.NewToolError("OpenCode Console didn't answer: " + err.Error())
			}
			if len(response.Types) == 0 {
				return "No event types to watch: connect a server that offers them in Extensions.", nil
			}
			lines := make([]string, 0, len(response.Types))
			for _, item := range response.Types {
				line := item.Server + " " + item.Name
				if item.Description != "" {
					line += ": " + item.Description
				}
				raw, _ := json.Marshal(item.InputSchema)
				lines = append(lines, line+" Arguments: "+string(raw))
			}
			return strings.Join(lines, "\n"), nil
		})
}

func (s *service) listWatches(ctx context.Context, ws *workspace) ([]watchRecord, error) {
	var response struct {
		Watches []watchRecord `json:"watches"`
	}
	if _, err := ws.do(ctx, http.MethodGet, "/api/event-watches", nil, &response); err != nil {
		return nil, fmt.Errorf("OpenCode Console didn't answer: %w", err)
	}
	return response.Watches, nil
}

func (s *service) pollWatches(ctx sdk.Context) {
	s.mu.Lock()
	if time.Since(s.lastPoll) < 2*time.Second {
		s.mu.Unlock()
		return
	}
	s.lastPoll = time.Now()
	s.mu.Unlock()
	ws := s.current()
	if !s.watchToolsEnabled(ws) {
		return
	}
	sessionID, err := ctx.GetSessionID()
	if err != nil || sessionID == "" {
		return
	}
	var response struct {
		Cursor string       `json:"cursor"`
		Events []watchEvent `json:"events"`
	}
	if _, err := ws.do(signalContext(ctx), http.MethodGet, "/api/event-watches/events?wait=0", nil, &response); err != nil {
		return
	}
	mine := make([]watchEvent, 0, len(response.Events))
	for _, event := range response.Events {
		if event.SessionID == sessionID {
			mine = append(mine, event)
		}
	}
	if len(mine) == 0 {
		return
	}
	text := eventsText(mine)
	if text == "" {
		return
	}
	if err := ctx.SendMessage(watchCustomType, text, true, sdk.SendMessageOptions{TriggerTurn: sdk.Bool(true), DeliverAs: "steer"}); err != nil {
		return
	}
	ids := make([]string, 0, len(mine))
	for _, event := range mine {
		ids = append(ids, event.ID)
	}
	_, _ = ws.do(signalContext(ctx), http.MethodPost, "/api/event-watches/ack", map[string]any{"ids": ids}, nil)
}

var (
	artifactSharePattern = regexp.MustCompile(`(?:^|[\s;&|(/])(?:opencode-console|@opencode/console(?:@\S+)?)\s+artifact\s+share\b`)
	artifactSlugPattern  = regexp.MustCompile(`^(?:Shared|Updated) ([a-z0-9]+(?:-[a-z0-9]+)*)[: ]|"slug":"([a-z0-9]+(?:-[a-z0-9]+)*)"`)
	prCreatePattern      = regexp.MustCompile(`(?:^|[\s;&|(])gh\s+pr\s+create\b`)
	prURLPattern         = regexp.MustCompile(`https://github\.com/[\w.-]+/[\w.-]+/pull/\d+`)
)

// maybeWatchShell starts the watches the Pi extension starts after a shell
// command creates something: artifact shares and `gh pr create`.
func (s *service) maybeWatchShell(ctx sdk.Context, command, output string) {
	ws := s.current()
	if !s.watchToolsEnabled(ws) {
		return
	}
	sessionID, err := ctx.GetSessionID()
	if err != nil || sessionID == "" {
		return
	}
	start := func(target string, arguments map[string]any) {
		body := map[string]any{"sessionID": sessionID}
		if target != "" {
			body["target"] = target
		} else {
			for key, value := range arguments {
				body[key] = value
			}
		}
		_, _ = ws.do(signalContext(ctx), http.MethodPost, "/api/event-watches", body, nil)
	}
	if artifactSharePattern.MatchString(command) {
		matches := artifactSlugPattern.FindAllStringSubmatch(output, -1)
		slugs := map[string]bool{}
		for _, match := range matches {
			slug := match[1]
			if slug == "" {
				slug = match[2]
			}
			if slug != "" {
				slugs[slug] = true
			}
		}
		if len(slugs) == 1 {
			for slug := range slugs {
				start("", map[string]any{"server": "artifacts", "event": "artifact.comment", "arguments": map[string]any{"artifact": slug}})
			}
		}
		return
	}
	if prCreatePattern.MatchString(command) {
		urls := prURLPattern.FindAllString(output, -1)
		unique := map[string]bool{}
		for _, url := range urls {
			unique[url] = true
		}
		if len(unique) == 1 {
			for url := range unique {
				start(url, nil)
			}
		}
	}
}
