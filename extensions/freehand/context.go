package freehand

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

// contextFileLimit is FreeHand's cap for one context file (session.py:1054).
// A larger file is cut at this many characters and followed by a note naming
// the full path.
const contextFileLimit = 40000

// promptContextFile is one AGENTS.md or CLAUDE.md file PiG loaded.
type promptContextFile struct{ path, content string }

type contextInputs struct {
	cwd        string
	agentDir   string
	gitRoot    string
	files      []promptContextFile
	skills     []sdk.SystemPromptSkill
	mcpServers []string
	shell      string
	goos       string
	goarch     string
	now        time.Time
}

// contextBlock builds the <context> block FreeHand puts before the first user
// message. PiG hands the extension the context files and skills it loaded; the
// environment and the MCP server list are gathered here. The block is built
// once, on the first request of a new session, and then lives in the
// transcript like upstream's first message.
func (s *state) contextBlock(ctx sdk.Context) string {
	files, skills := s.contextFiles, s.contextSkills
	if !s.contextCaptured || files == nil || skills == nil {
		if options, err := ctx.GetSystemPromptOptions(); err == nil {
			if files == nil {
				files = contextFilesFromOptions(options.ContextFiles)
			}
			if skills == nil {
				skills = options.Skills
			}
		}
	}
	agentDir, _ := sdk.AgentDir()
	names := []string{}
	if servers, err := ctx.GetMcpServers(); err == nil {
		for _, server := range servers {
			names = append(names, server.Name)
		}
	}
	shell := filepath.Base(os.Getenv("SHELL"))
	if shell == "" || shell == "." || shell == string(filepath.Separator) {
		shell = "sh"
	}
	cwd := ctx.Cwd()
	return renderContextBlock(contextInputs{
		cwd:        cwd,
		agentDir:   agentDir,
		gitRoot:    gitToplevel(cwd),
		files:      files,
		skills:     skills,
		mcpServers: names,
		shell:      shell,
		goos:       runtime.GOOS,
		goarch:     runtime.GOARCH,
		now:        time.Now(),
	})
}

// injectContext prepends the context block to the first user message of a new
// session. It returns whether it changed the transcript.
func (s *state) injectContext(ctx sdk.Context) bool {
	if !s.contextPending {
		return false
	}
	block := s.contextBlock(ctx)
	if block == "" {
		return false
	}
	return s.injectContextBlock(block)
}

func (s *state) injectContextBlock(block string) bool {
	if !s.contextPending {
		return false
	}
	for index, message := range s.items {
		if stringValue(message["role"]) != "user" {
			continue
		}
		content := message["content"]
		text := strings.TrimSpace(contentText(content))
		// A harness-injected reminder is not the person's first message.
		if strings.HasPrefix(text, "<system-reminder>") {
			continue
		}
		if strings.HasPrefix(text, "<context>") {
			s.contextPending = false
			return false
		}
		updated := copyMap(message)
		updated["content"] = prependContext(content, block)
		s.items[index] = updated
		s.contextPending = false
		return true
	}
	return false
}

// renderContextBlock is upstream session.context_block: environment, the
// person's instructions, the project's instructions, the skills the model may
// load, and the MCP servers the person configured.
func renderContextBlock(in contextInputs) string {
	var out strings.Builder
	out.WriteString("<context>\n<environment>\n")
	out.WriteString("cwd: " + in.cwd + "\n")
	out.WriteString("os: " + in.goos + " (" + in.goarch + ")\n")
	out.WriteString("shell: " + in.shell + " (commands run in bash -lc)\n")
	out.WriteString("date: " + in.now.Format("2006-01-02") + "\n")
	if in.gitRoot != "" {
		out.WriteString("git repository: " + in.gitRoot + "\n")
	}
	out.WriteString("</environment>\n")

	user, project := splitContextFiles(in.files, in.agentDir)
	for _, file := range user {
		writeContextFile(&out, "user_instructions", file)
	}
	for _, file := range project {
		writeContextFile(&out, "project_instructions", file)
	}
	out.WriteString(renderSkills(in.skills))
	out.WriteString(renderMcpServers(in.mcpServers))
	out.WriteString("</context>\n\n")
	return out.String()
}

// splitContextFiles separates the file in PiG's agent directory, which is the
// person's own instructions, from the project files below it.
func splitContextFiles(files []promptContextFile, agentDir string) (user, project []promptContextFile) {
	for _, file := range files {
		if agentDir != "" && sameDirectory(filepath.Dir(file.path), agentDir) {
			user = append(user, file)
			continue
		}
		project = append(project, file)
	}
	return user, project
}

func sameDirectory(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if absolute, err := filepath.Abs(a); err == nil {
		a = absolute
	}
	if absolute, err := filepath.Abs(b); err == nil {
		b = absolute
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func writeContextFile(out *strings.Builder, tag string, file promptContextFile) {
	content := file.content
	if utf8.RuneCountInString(content) > contextFileLimit {
		content = string([]rune(content)[:contextFileLimit]) +
			"\n…[truncated; full file: " + file.path + "]"
	}
	out.WriteString("<" + tag + ` path="` + file.path + "\">\n")
	out.WriteString(strings.TrimSpace(content))
	out.WriteString("\n</" + tag + ">\n")
}

func renderSkills(skills []sdk.SystemPromptSkill) string {
	rows := make([]string, 0, len(skills))
	for _, skill := range skills {
		if skill.DisableModelInvocation {
			continue
		}
		description := strings.Join(strings.Fields(skill.Description), " ")
		if utf8.RuneCountInString(description) > 500 {
			description = string([]rune(description)[:500])
		}
		rows = append(rows, "- "+skill.Name+": "+description+" ("+skill.FilePath+")")
	}
	if len(rows) == 0 {
		return ""
	}
	return "<skills>\nInstructions the person keeps for particular kinds of task, one file each. Read a " +
		"file when your task matches its description.\n" + strings.Join(rows, "\n") + "\n</skills>\n"
}

func renderMcpServers(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return "<mcp_servers>\nMCP servers the person has set up, reachable from codemode with searchTools():\n" +
		strings.Join(prefixEach(names, "- "), "\n") + "\n</mcp_servers>\n"
}

func prefixEach(values []string, prefix string) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = prefix + value
	}
	return out
}

// gitToplevel matches FreeHand's git_root: the repository root, with fsmonitor
// disabled so opening a folder does not run a command named in .git/config.
func gitToplevel(cwd string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-c", "core.fsmonitor=false", "rev-parse", "--show-toplevel")
	cmd.Dir = cwd
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func contentText(content any) string {
	switch value := content.(type) {
	case string:
		return value
	case []any:
		parts := make([]string, 0, len(value))
		for _, raw := range value {
			part := mapValue(raw)
			if stringValue(part["type"]) == "text" {
				parts = append(parts, stringValue(part["text"]))
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func prependContext(content any, block string) any {
	switch value := content.(type) {
	case string:
		return block + value
	case []any:
		parts := append([]any(nil), value...)
		for index, raw := range parts {
			part := mapValue(raw)
			if stringValue(part["type"]) != "text" {
				continue
			}
			updated := copyMap(part)
			updated["text"] = block + stringValue(part["text"])
			parts[index] = updated
			return parts
		}
		return append([]any{map[string]any{"type": "text", "text": block}}, parts...)
	}
	return content
}

// contextFilesFromOptions accepts the shape the before_agent_start event
// carries: the SDK type, or the decoded JSON list of {path, content} objects.
func contextFilesFromOptions(raw any) []promptContextFile {
	switch files := raw.(type) {
	case []sdk.SystemPromptContextFile:
		out := make([]promptContextFile, 0, len(files))
		for _, file := range files {
			out = append(out, promptContextFile{path: file.Path, content: file.Content})
		}
		return out
	case []map[string]any:
		return contextFilesFromMaps(files)
	case []any:
		maps := make([]map[string]any, 0, len(files))
		for _, entry := range files {
			if values, ok := entry.(map[string]any); ok {
				maps = append(maps, values)
			}
		}
		return contextFilesFromMaps(maps)
	}
	return nil
}

func contextFilesFromMaps(files []map[string]any) []promptContextFile {
	out := make([]promptContextFile, 0, len(files))
	for _, file := range files {
		path, _ := file["path"].(string)
		content, _ := file["content"].(string)
		out = append(out, promptContextFile{path: path, content: content})
	}
	return out
}

// skillsFromOptions accepts the SDK's skill values or their decoded JSON.
func skillsFromOptions(raw any) []sdk.SystemPromptSkill {
	switch skills := raw.(type) {
	case []sdk.SystemPromptSkill:
		return skills
	case []map[string]any:
		return skillsFromMaps(skills)
	case []any:
		maps := make([]map[string]any, 0, len(skills))
		for _, entry := range skills {
			if values, ok := entry.(map[string]any); ok {
				maps = append(maps, values)
			}
		}
		return skillsFromMaps(maps)
	}
	return nil
}

func skillsFromMaps(skills []map[string]any) []sdk.SystemPromptSkill {
	out := make([]sdk.SystemPromptSkill, 0, len(skills))
	for _, skill := range skills {
		name, _ := skill["name"].(string)
		description, _ := skill["description"].(string)
		filePath, _ := skill["filePath"].(string)
		disabled, _ := skill["disableModelInvocation"].(bool)
		out = append(out, sdk.SystemPromptSkill{
			Name: name, Description: description, FilePath: filePath,
			DisableModelInvocation: disabled,
		})
	}
	return out
}

// visibleUserText is what the thread shows for a user message: FreeHand's
// context block belongs to the model, not to the person's prompt.
func visibleUserText(text string) string {
	if !strings.HasPrefix(text, "<context>") {
		return text
	}
	end := strings.Index(text, "</context>")
	if end < 0 {
		return text
	}
	return strings.TrimSpace(text[end+len("</context>"):])
}
