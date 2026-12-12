package opencode_console

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

var skillCommandPattern = regexp.MustCompile(`^/skill:([^\s]+)`)

type policyAction struct {
	Action    string   `json:"action"`
	Resources []string `json:"resources"`
	Directory string   `json:"directory,omitempty"`
	Path      string   `json:"path,omitempty"`
	Shell     string   `json:"shell,omitempty"`
	Folded    bool     `json:"folded,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
}

type policyDecision struct {
	Effect  string `json:"effect"`
	Message string `json:"message"`
}

// checkPolicies runs the workspace's policy check. The CLI evaluates the
// compiled rule set, including any server-side context, and exits 2 for deny.
func checkPolicies(ctx context.Context, actions []policyAction) (*policyDecision, error) {
	var first *policyDecision
	for _, action := range actions {
		body, err := json.Marshal(action)
		if err != nil {
			return nil, err
		}
		result, err := runCLI(ctx, 30*time.Second, body, "check")
		if err != nil {
			return nil, err
		}
		switch result.ExitCode {
		case 0:
		case 2:
			var decision policyDecision
			if json.Unmarshal(result.Stdout, &decision) != nil || decision.Effect == "" {
				decision = policyDecision{Effect: "deny", Message: strings.TrimSpace(string(result.Stdout))}
			}
			return &decision, nil
		default:
			message := strings.TrimSpace(string(result.Stderr))
			if message == "" {
				message = strings.TrimSpace(string(result.Stdout))
			}
			return nil, fmt.Errorf("opencode-console check: %s", message)
		}
		var decision policyDecision
		if json.Unmarshal(result.Stdout, &decision) == nil && decision.Effect == "deny" {
			first = &decision
			return first, nil
		}
	}
	return first, nil
}

func policyError(subject string, err error) *policyDecision {
	return &policyDecision{
		Effect:  "deny",
		Message: "opencode-console couldn't check " + subject + ": " + err.Error(),
	}
}

func stringParam(input map[string]any, name string) string {
	value, _ := input[name].(string)
	return value
}

func requiredString(input map[string]any, name string) (string, error) {
	value := stringParam(input, name)
	if value == "" {
		return "", fmt.Errorf("%s's input has no %s", input["_tool"], name)
	}
	return value, nil
}

func normalizePath(value string, home string) string {
	value = strings.NewReplacer("\u00a0", " ", "\u2000", " ", "\u2001", " ", "\u2002", " ", "\u2003", " ", "\u2004", " ", "\u2005", " ", "\u2006", " ", "\u2007", " ", "\u2008", " ", "\u2009", " ", "\u200a", " ", "\u202f", " ", "\u205f", " ", "\u3000", " ").Replace(value)
	if strings.HasPrefix(value, "@") {
		value = value[1:]
	}
	switch {
	case value == "~":
		value = home
	case strings.HasPrefix(value, "~/"):
		value = filepath.Join(home, value[2:])
	}
	if strings.HasPrefix(value, "file://") {
		value = strings.TrimPrefix(value, "file://")
	}
	return value
}

func skillsSlug(skillsDir, path string) string {
	relative, err := filepath.Rel(filepath.Clean(skillsDir), filepath.Clean(path))
	if err != nil || relative == "" || relative == "." || strings.HasPrefix(relative, "..") || filepath.IsAbs(relative) {
		return ""
	}
	return strings.Split(relative, string(filepath.Separator))[0]
}

func mcpActions(toolName, server string) []policyAction {
	if server != "" {
		return []policyAction{{Action: "mcp.use", Resources: []string{server}}}
	}
	match := regexp.MustCompile(`^mcp__(.+?)__(.+)$`).FindStringSubmatch(toolName)
	if match == nil {
		return []policyAction{{Action: "mcp.use", Resources: []string{"*"}}}
	}
	name := match[1]
	suffix := match[2]
	actions := []policyAction{{Action: "mcp.use", Resources: []string{name}, Folded: true}}
	if suffix == "" || regexp.MustCompile(`_[0-9a-f]{8}$`).MatchString(toolName) {
		actions = append(actions, policyAction{Action: name + "_", Resources: []string{"*"}, Truncated: true, Folded: true})
	} else {
		actions = append(actions, policyAction{Action: name + "_" + suffix, Resources: []string{"*"}, Folded: true})
	}
	return actions
}

// checksForToolCall maps Pi's built-in and MCP tool calls to Console actions,
// mirroring the Pi extension's checks().
func (s *service) checksForToolCall(ctx sdk.Context, toolName string, input map[string]any) ([]policyAction, error) {
	cwd := ctx.Cwd()
	directory := cwd
	home, _ := os.UserHomeDir()
	skillsDir := filepath.Join(dataHome(), "pi", "skills")
	input["_tool"] = toolName

	server := ""
	if tools, err := ctx.GetAllTools(); err == nil {
		for _, tool := range tools {
			if tool.Name != toolName || tool.Namespace == nil {
				continue
			}
			aliases := tool.Namespace.Aliases.Names()
			if len(aliases) > 0 {
				server = aliases[0]
			}
			break
		}
	}
	if strings.HasPrefix(toolName, "mcp__") {
		return mcpActions(toolName, server), nil
	}

	action := func(name string, resources []string, extra map[string]any) policyAction {
		entry := policyAction{Action: name, Resources: resources, Directory: directory}
		if path, ok := extra["path"].(string); ok {
			entry.Path = path
		}
		if shell, ok := extra["shell"].(string); ok {
			entry.Shell = shell
		}
		return entry
	}
	pathOf := func(name string) (string, error) {
		value, err := requiredString(input, name)
		if err != nil {
			return "", err
		}
		return normalizePath(value, home), nil
	}
	switch toolName {
	case "bash":
		command, err := requiredString(input, "command")
		if err != nil {
			return nil, err
		}
		return []policyAction{action("shell", []string{command}, map[string]any{"shell": "bash"})}, nil
	case "powershell":
		command, err := requiredString(input, "command")
		if err != nil {
			return nil, err
		}
		return []policyAction{action("shell", []string{command}, map[string]any{"shell": "pwsh"})}, nil
	case "read":
		path, err := pathOf("path")
		if err != nil {
			return nil, err
		}
		if slug := skillsSlug(skillsDir, path); slug != "" {
			return []policyAction{action("skill", []string{slug}, nil)}, nil
		}
		return []policyAction{action("read", []string{path}, nil)}, nil
	case "write", "edit":
		path, err := pathOf("path")
		if err != nil {
			return nil, err
		}
		return []policyAction{action("edit", []string{path}, nil)}, nil
	case "ls":
		path := normalizePath(stringParam(input, "path"), home)
		if path == "" {
			path = "."
		}
		return []policyAction{action("read", []string{path}, nil)}, nil
	case "grep", "find":
		pattern, err := requiredString(input, "pattern")
		if err != nil {
			return nil, err
		}
		extra := map[string]any{}
		if raw := stringParam(input, "path"); raw != "" {
			extra["path"] = normalizePath(raw, home)
		}
		name := "grep"
		if toolName == "find" {
			name = "glob"
		}
		return []policyAction{action(name, []string{pattern}, extra)}, nil
	case "read_mcp_resource":
		serverName, err := requiredString(input, "server")
		if err != nil {
			return nil, err
		}
		return []policyAction{action("mcp.use", []string{serverName}, nil)}, nil
	case "list_mcp_resources", "list_mcp_resource_templates":
		serverName := stringParam(input, "server")
		if serverName != "" {
			return []policyAction{action("mcp.use", []string{serverName}, nil)}, nil
		}
		names := []string{}
		if servers, err := ctx.GetMcpServers(); err == nil {
			for _, item := range servers {
				names = append(names, item.Name)
			}
		}
		if len(names) == 0 {
			names = []string{"*"}
		}
		return []policyAction{action("mcp.use", names, nil)}, nil
	}
	return []policyAction{action(strings.ToLower(toolName), []string{"*"}, nil)}, nil
}

func (s *service) toolCallDeny(ctx sdk.Context, toolName string, input map[string]any) *policyDecision {
	actions, err := s.checksForToolCall(ctx, toolName, input)
	if err != nil {
		return policyError(toolName, err)
	}
	decision, err := checkPolicies(signalContext(ctx), actions)
	if err != nil {
		return policyError(toolName, err)
	}
	return decision
}

func (s *service) shellDeny(ctx sdk.Context, command, directory, shell string) *policyDecision {
	action := policyAction{Action: "shell", Resources: []string{command}, Directory: directory, Shell: shell}
	decision, err := checkPolicies(signalContext(ctx), []policyAction{action})
	if err != nil {
		return policyError("the shell command", err)
	}
	return decision
}

func (s *service) skillDeny(ctx sdk.Context, slug string) *policyDecision {
	action := policyAction{Action: "skill", Resources: []string{slug}, Directory: ctx.Cwd()}
	decision, err := checkPolicies(signalContext(ctx), []policyAction{action})
	if err != nil {
		return policyError("/skill:"+slug, err)
	}
	return decision
}

func (s *service) providerDeny(ctx sdk.Context, provider string) *policyDecision {
	action := policyAction{Action: "provider.use", Resources: []string{provider}, Directory: ctx.Cwd()}
	decision, err := checkPolicies(signalContext(ctx), []policyAction{action})
	if err != nil {
		return policyError(provider, err)
	}
	return decision
}

func (s *service) filterSkills(ctx sdk.Context, skills []any) []any {
	if len(skills) == 0 {
		return skills
	}
	allowed := make([]any, 0, len(skills))
	for _, item := range skills {
		name := ""
		if object, ok := item.(map[string]any); ok {
			name = stringValue(object["name"])
		}
		if name == "" {
			allowed = append(allowed, item)
			continue
		}
		decision, err := checkPolicies(signalContext(ctx), []policyAction{{Action: "skill", Resources: []string{name}, Directory: ctx.Cwd()}})
		if err != nil || decision == nil || decision.Effect != "deny" {
			allowed = append(allowed, item)
		}
	}
	return allowed
}
