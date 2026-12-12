package freehand

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

const (
	promptRelativePath = ".pig/freehand/prompt.md"
	configRelativePath = ".pig/freehand/config.json"
	transcriptName     = "freehand-transcript.jsonl"
	noteType           = "freehand-note"
	meterType          = "freehand-meter"
	addedType          = "freehand-context"
)

var imageTypes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
}

var idPattern = regexp.MustCompile(`^m(\d+)$`)

var imagePartTypes = map[string]bool{"image": true, "input_image": true, "image_url": true}

// FreeHand's per-image figure for its estimate ("not billed, not sent") - agent.py:387.
const imageTokensEst = 1500

type totals struct {
	input      float64
	cacheRead  float64
	cacheWrite float64
	output     float64
	cost       float64
}

// state is the transcript the model edits and the extension tracks.
type state struct {
	startedAt       time.Time
	totals          totals
	items           []map[string]any
	ids             []string
	poolLen         int
	writtenCount    int
	writtenHash     string
	editedPending   bool
	lastGood        []map[string]any
	extraSinceGood  []map[string]any
	nextID          int
	compacting      bool
	resetFromBranch bool
	// The context block FreeHand puts before the first user message. It is
	// built once from the context files and skills PiG loaded, then prepended
	// to the first user message this session sends.
	contextPending  bool
	contextCaptured bool
	contextFiles    []promptContextFile
	contextSkills   []sdk.SystemPromptSkill
	// FreeHand's two sources for the meter's context figure: the last request's
	// real prompt tokens, and the estimate that replaces it after an edit until
	// the next request reports real usage again.
	lastContextTokens *float64
	contextEst        *float64
}

func (s *state) reset() {
	s.items = nil
	s.ids = nil
	s.poolLen = 0
	s.writtenCount = 0
	s.writtenHash = ""
	s.editedPending = false
	s.lastGood = nil
	s.extraSinceGood = nil
	s.nextID = 1
	s.compacting = false
	s.resetFromBranch = false
	s.contextPending = false
	s.contextCaptured = false
	s.contextFiles = nil
	s.contextSkills = nil
	s.lastContextTokens = nil
	s.contextEst = nil
}

// projectPath resolves a FreeHand project file from the working directory,
// falling back to the package directory the Piglet Binary was built from. A
// Piglet Binary runs as a Gas City agent from the city root, which is not the
// FreeHand rig, so a cwd-only lookup would leave the harness inactive there.
func projectPath(cwd, relative string) string {
	local := filepath.Join(cwd, filepath.FromSlash(relative))
	if _, err := os.Stat(local); err == nil {
		return local
	}
	if dir, err := sdk.PackageDir(); err == nil && dir != "" {
		packaged := filepath.Join(dir, filepath.FromSlash(relative))
		if _, err := os.Stat(packaged); err == nil {
			return packaged
		}
	}
	return local
}

func promptPath(ctx sdk.Context) string {
	return projectPath(ctx.Cwd(), promptRelativePath)
}

// promptTemplate returns the project's prompt, or the copy embedded in the
// extension when the working directory is not the FreeHand rig. A distributed
// Piglet Binary has fused extensions but no project tree, so the embedded copy
// is what keeps the harness active there.
func promptTemplate(cwd string) []byte {
	if data, err := os.ReadFile(projectPath(cwd, promptRelativePath)); err == nil {
		return data
	}
	return embeddedPrompt
}

func active(ctx sdk.Context) bool {
	return len(promptTemplate(ctx.Cwd())) > 0
}

func transcriptPath(ctx sdk.Context) string {
	if file, err := ctx.GetSessionFile(); err == nil && file != nil && *file != "" {
		base := strings.TrimSuffix(filepath.Base(*file), ".jsonl")
		return filepath.Join(filepath.Dir(*file), base+"."+transcriptName)
	}
	return filepath.Join(os.TempDir(), "freehand-pig", fmt.Sprintf("%d-%s", os.Getpid(), transcriptName))
}

func config(ctx sdk.Context) map[string]any {
	data, err := os.ReadFile(projectPath(ctx.Cwd(), configRelativePath))
	if err != nil {
		return map[string]any{}
	}
	var values map[string]any
	if json.Unmarshal(data, &values) != nil || values == nil {
		return map[string]any{}
	}
	return values
}

func (s *state) newID() string {
	id := fmt.Sprintf("m%d", s.nextID)
	s.nextID++
	return id
}

func lineFor(message map[string]any, id string) map[string]any {
	line := map[string]any{"id": id, "role": message["role"], "content": message["content"]}
	if role, _ := message["role"].(string); role == "custom" {
		line["customType"] = message["customType"]
	} else if role == "toolResult" {
		line["toolCallId"] = message["toolCallId"]
		line["toolName"] = message["toolName"]
		line["isError"] = message["isError"] != nil && message["isError"] != false
	}
	return line
}

func marshalJS(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

func (s *state) writeTranscript(ctx sdk.Context) {
	s.writeTranscriptAt(transcriptPath(ctx))
}

func (s *state) writeTranscriptAt(path string) {
	seen := map[string]bool{}
	for i := range s.items {
		if i >= len(s.ids) {
			s.ids = append(s.ids, s.newID())
		} else if s.ids[i] == "" || seen[s.ids[i]] {
			s.ids[i] = s.newID()
		}
		seen[s.ids[i]] = true
	}
	if len(s.ids) > len(s.items) {
		s.ids = s.ids[:len(s.items)]
	}
	var text strings.Builder
	for i, message := range s.items {
		line, err := marshalJS(lineFor(message, s.ids[i]))
		if err != nil {
			continue
		}
		text.Write(line)
		text.WriteByte('\n')
	}
	body := text.String()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	if err := os.WriteFile(path+".tmp", []byte(body), 0o644); err != nil {
		return
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return
	}
	sum := sha256.Sum256([]byte(body))
	s.writtenHash = hex.EncodeToString(sum[:])
	s.writtenCount = len(s.items)
}

func (s *state) note(ctx sdk.Context, text string) {
	s.items = append(s.items, map[string]any{
		"role":       "custom",
		"customType": noteType,
		"content":    text,
		"display":    true,
		"timestamp":  time.Now().UnixMilli(),
	})
	s.ids = append(s.ids, s.newID())
	if connected(ctx) {
		_ = ctx.Events().Emit(noteChannel, text)
	}
}

func copyMap(source map[string]any) map[string]any {
	target := make(map[string]any, len(source)+1)
	for key, value := range source {
		target[key] = value
	}
	return target
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

func listValue(value any) []any {
	list, _ := value.([]any)
	return list
}

func mapValue(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

func numberValue(value any) (float64, bool) {
	switch number := value.(type) {
	case float64:
		return number, true
	case float32:
		return float64(number), true
	case int:
		return float64(number), true
	case int64:
		return float64(number), true
	case json.Number:
		parsed, err := number.Float64()
		return parsed, err == nil
	}
	return 0, false
}

func normalizeContent(role string, content any) any {
	if role == "assistant" || role == "toolResult" {
		if text, ok := content.(string); ok {
			return []any{map[string]any{"type": "text", "text": text}}
		}
	}
	return content
}

func validContent(content any) bool {
	if content == nil {
		return false
	}
	if _, ok := content.(string); ok {
		return true
	}
	_, ok := content.([]any)
	return ok
}

// textSize is FreeHand's text_size() (agent.py:390): the JSON characters of
// transcript items with image data left out, and the number of images. An image
// is hundreds of KB of base64 but only a thousand or two tokens.
func textSize(value any) (chars int, images int) {
	stripped, images := stripImageData(value)
	body, err := marshalJS(stripped)
	if err != nil {
		return 0, images
	}
	return utf8.RuneCount(body), images
}

func stripImageData(node any) (any, int) {
	switch value := node.(type) {
	case []any:
		out := make([]any, len(value))
		total := 0
		for i, item := range value {
			stripped, found := stripImageData(item)
			out[i] = stripped
			total += found
		}
		return out, total
	case map[string]any:
		if kind, _ := value["type"].(string); imagePartTypes[kind] {
			return map[string]any{"type": kind}, 1
		}
		out := make(map[string]any, len(value))
		total := 0
		for key, item := range value {
			stripped, found := stripImageData(item)
			out[key] = stripped
			total += found
		}
		return out, total
	default:
		return node, 0
	}
}

// estimateTokens is FreeHand's estimate_tokens() (agent.py:409): the context
// after an edit, from the context before it, with text scaled by size and
// images counted. Nil when there is nothing to scale from.
func estimateTokens(t0 *float64, before, after []map[string]any) *float64 {
	beforeChars, beforeImages := textSize(messageList(before))
	afterChars, afterImages := textSize(messageList(after))
	if t0 == nil || *t0 == 0 || beforeChars == 0 {
		return nil
	}
	text := math.Max(*t0-float64(beforeImages)*imageTokensEst, 0)
	estimate := math.Round(text*(float64(afterChars)/float64(beforeChars)) + float64(afterImages)*imageTokensEst)
	return &estimate
}

func percentChange(before, after float64) string {
	if before == 0 {
		return "0%"
	}
	percent := int(math.Round((after/before - 1) * 100))
	if percent > 0 {
		return fmt.Sprintf("+%d%%", percent)
	}
	return fmt.Sprintf("%d%%", percent)
}

func contextFigure(last, estimate *float64, window int) string {
	shown := "unknown"
	if estimate != nil && last != nil {
		shown = fmt.Sprintf("%s → ≈%s (%s)", commas(*last), commas(*estimate), percentChange(*last, *estimate))
	} else if last != nil {
		shown = commas(*last)
	} else if estimate != nil {
		shown = commas(*estimate)
	}
	if window > 0 {
		return fmt.Sprintf("%s / %s tokens", shown, commas(float64(window)))
	}
	return shown + " tokens"
}

func stable(value any) string {
	body, err := marshalJS(value)
	if err != nil {
		return fmt.Sprintf("%#v", value)
	}
	return string(body)
}

func hasImagePath(content any) bool {
	for _, raw := range listValue(content) {
		part := mapValue(raw)
		if stringValue(part["type"]) != "image" || stringValue(part["path"]) == "" {
			continue
		}
		if data, _ := part["data"].(string); data == "" {
			return true
		}
	}
	return false
}

func lineContent(line map[string]any) (any, bool) {
	content, ok := line["content"]
	if !ok {
		if kind := stringValue(line["type"]); kind == "image" || kind == "text" {
			return []any{line}, true
		}
		return nil, false
	}
	return content, true
}

func roleOf(line map[string]any) string {
	switch role := stringValue(line["role"]); role {
	case "user", "assistant", "toolResult":
		return role
	}
	return "custom"
}

func (s *state) addedMessage(line map[string]any, ctx sdk.Context) map[string]any {
	return s.addedMessageAt(line, ctx.Cwd(), ctx)
}

func (s *state) addedMessageAt(line map[string]any, cwd string, ctx sdk.Context) map[string]any {
	content, _ := lineContent(line)
	if content == nil && line["content"] == nil {
		if kind := stringValue(line["type"]); kind == "image" || kind == "text" {
			content = []any{line}
		}
	}
	if content == nil {
		return nil
	}
	if parts, ok := content.([]any); ok {
		replaced := make([]any, 0, len(parts))
		for _, raw := range parts {
			part := mapValue(raw)
			if stringValue(part["type"]) == "image" && stringValue(part["path"]) != "" {
				if data, _ := part["data"].(string); data == "" {
					path := stringValue(part["path"])
					if !filepath.IsAbs(path) {
						path = filepath.Join(cwd, path)
					}
					bytes, err := os.ReadFile(path)
					if err != nil {
						s.note(ctx, fmt.Sprintf("[harness] could not read the image %s; that line was left out.", stringValue(part["path"])))
						continue
					}
					mime := imageTypes[strings.ToLower(filepath.Ext(path))]
					if mime == "" {
						mime = "image/png"
					}
					replaced = append(replaced, map[string]any{"type": "image", "data": encodeBase64(bytes), "mimeType": mime})
					continue
				}
			}
			replaced = append(replaced, raw)
		}
		content = replaced
	}
	if _, ok := content.(string); !ok {
		if _, ok := content.([]any); !ok {
			return nil
		}
	}
	role := roleOf(line)
	if role == "custom" {
		customType := stringValue(line["customType"])
		if customType == "" {
			customType = addedType
		}
		return map[string]any{
			"role":       "custom",
			"customType": customType,
			"content":    content,
			"display":    true,
			"timestamp":  time.Now().UnixMilli(),
		}
	}
	merged := copyMap(line)
	merged["role"] = role
	merged["content"] = content
	return s.constructed(merged, ctx)
}

func (s *state) constructed(line map[string]any, ctx sdk.Context) map[string]any {
	role := stringValue(line["role"])
	if role == "" {
		role = "custom"
	}
	content := normalizeContent(role, line["content"])
	switch role {
	case "custom", "user":
		if !validContent(content) {
			return nil
		}
		if role == "user" {
			return map[string]any{"role": "user", "content": content, "timestamp": time.Now().UnixMilli()}
		}
		customType := stringValue(line["customType"])
		if customType == "" {
			customType = addedType
		}
		return map[string]any{
			"role":       "custom",
			"customType": customType,
			"content":    content,
			"display":    true,
			"timestamp":  time.Now().UnixMilli(),
		}
	case "assistant":
		if _, ok := content.([]any); !ok {
			return nil
		}
		api, provider, model := s.modelIdentity(ctx)
		return map[string]any{
			"role":       "assistant",
			"content":    content,
			"api":        api,
			"provider":   provider,
			"model":      model,
			"usage":      zeroUsage(),
			"stopReason": "stop",
			"timestamp":  time.Now().UnixMilli(),
		}
	case "toolResult":
		if _, ok := content.([]any); !ok {
			return nil
		}
		toolCallID := stringValue(line["toolCallId"])
		toolName := stringValue(line["toolName"])
		if toolName == "" {
			toolName = "bash"
		}
		return map[string]any{
			"role":       "toolResult",
			"toolCallId": toolCallID,
			"toolName":   toolName,
			"content":    content,
			"isError":    line["isError"] == true,
			"timestamp":  time.Now().UnixMilli(),
		}
	}
	return nil
}

func (s *state) modelIdentity(ctx sdk.Context) (api, provider, model string) {
	api = "openai-responses"
	provider = ctx.ModelProvider()
	model = ctx.Model()
	if provider == "" {
		provider = "openai"
	}
	if model == "" {
		model = "unknown"
	}
	if provider != "openai" || model != "unknown" {
		if found, err := ctx.ModelRegistry().Find(ctx.ModelProvider(), ctx.Model()); err == nil && found != nil {
			if value, ok := found["api"].(string); ok && value != "" {
				api = value
			}
		}
	}
	return api, provider, model
}

func zeroUsage() map[string]any {
	return map[string]any{
		"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 0,
		"cost": map[string]any{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "total": 0},
	}
}

func encodeBase64(data []byte) string {
	return base64.StdEncoding.EncodeToString(data)
}

func mapPointer(value map[string]any) uintptr {
	return reflect.ValueOf(value).Pointer()
}

func (s *state) byID() map[string]map[string]any {
	index := make(map[string]map[string]any, len(s.items))
	for i, message := range s.items {
		if i < len(s.ids) && s.ids[i] != "" {
			index[s.ids[i]] = message
		}
	}
	return index
}

func (s *state) fromLines(lines, pool, tail []map[string]any, cwd string, ctx sdk.Context) ([]map[string]any, []string, bool) {
	byID := s.byID()
	used := map[uintptr]bool{}
	messages := make([]map[string]any, 0, len(lines)+len(tail))
	lineIDs := make([]string, 0, len(lines)+len(tail))

	for _, line := range lines {
		id := stringValue(line["id"])
		if id == "" {
			id = s.newID()
		}
		original := byID[id]
		content, hasContent := lineContent(line)
		hasType := stringValue(line["type"]) != ""

		if original != nil && (hasContent || hasType) {
			var rewritten any
			if hasImagePath(line["content"]) {
				if built := s.addedMessageAt(line, cwd, ctx); built != nil {
					rewritten = built["content"]
				}
			} else {
				rewritten = normalizeContent(stringValue(original["role"]), content)
			}
			if !validContent(rewritten) {
				return nil, nil, false
			}
			copied := copyMap(original)
			copied["content"] = rewritten
			messages = append(messages, copied)
			lineIDs = append(lineIDs, id)
			used[mapPointer(original)] = true
			continue
		}
		if original != nil && !hasContent {
			messages = append(messages, original)
			lineIDs = append(lineIDs, id)
			used[mapPointer(original)] = true
			continue
		}

		role := roleOf(line)
		wanted := normalizeContent(role, content)
		var match map[string]any
		if validContent(wanted) {
			for _, candidate := range pool {
				if used[mapPointer(candidate)] || stringValue(candidate["role"]) != role {
					continue
				}
				if stable(candidate["content"]) == stable(wanted) {
					match = candidate
					break
				}
			}
		}
		if match != nil {
			messages = append(messages, match)
			lineIDs = append(lineIDs, id)
			used[mapPointer(match)] = true
			continue
		}
		built := s.addedMessageAt(line, cwd, ctx)
		if built == nil {
			built = s.constructed(line, ctx)
		}
		if built == nil {
			return nil, nil, false
		}
		messages = append(messages, built)
		lineIDs = append(lineIDs, id)
	}

	for _, message := range tail {
		messages = append(messages, message)
		lineIDs = append(lineIDs, s.newID())
	}
	return messages, lineIDs, true
}

func repair(messages []map[string]any) []map[string]any {
	calls := map[string]bool{}
	for _, message := range messages {
		if stringValue(message["role"]) != "assistant" {
			continue
		}
		for _, raw := range listValue(message["content"]) {
			part := mapValue(raw)
			if stringValue(part["type"]) == "toolCall" && stringValue(part["id"]) != "" {
				calls[stringValue(part["id"])] = true
			}
		}
	}
	results := map[string]map[string]any{}
	for _, message := range messages {
		if stringValue(message["role"]) != "toolResult" {
			continue
		}
		id := stringValue(message["toolCallId"])
		if calls[id] {
			results[id] = message
		}
	}
	out := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		if stringValue(message["role"]) == "toolResult" {
			continue
		}
		out = append(out, message)
		if stringValue(message["role"]) != "assistant" {
			continue
		}
		for _, raw := range listValue(message["content"]) {
			part := mapValue(raw)
			if stringValue(part["type"]) != "toolCall" {
				continue
			}
			id := stringValue(part["id"])
			if id == "" {
				continue
			}
			if result, ok := results[id]; ok {
				out = append(out, result)
				delete(results, id)
				continue
			}
			toolName := stringValue(part["name"])
			if toolName == "" {
				toolName = "bash"
			}
			out = append(out, map[string]any{
				"role":       "toolResult",
				"toolCallId": id,
				"toolName":   toolName,
				"content": []any{map[string]any{
					"type": "text",
					"text": "[harness] the tool result was removed from your transcript; the call is kept so the transcript stays valid]",
				}},
				"isError":   true,
				"timestamp": time.Now().UnixMilli(),
			})
		}
	}
	return out
}

func parseLines(text string) ([]map[string]any, bool) {
	lines := make([]map[string]any, 0)
	for _, raw := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		var line map[string]any
		if json.Unmarshal([]byte(trimmed), &line) != nil || line == nil {
			return nil, false
		}
		lines = append(lines, line)
	}
	return lines, true
}

func (s *state) adoptIfEdited(ctx sdk.Context, pool []map[string]any) bool {
	return s.adoptIfEditedAt(transcriptPath(ctx), ctx.Cwd(), pool, ctx)
}

func (s *state) adoptIfEditedAt(path, cwd string, pool []map[string]any, ctx sdk.Context) bool {
	if pool == nil {
		pool = []map[string]any{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	raw := string(data)
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	if hash == s.writtenHash {
		return false
	}
	lines, ok := parseLines(raw)
	s.writtenHash = hash
	if !ok {
		s.note(ctx, "[harness] your edited transcript could not be parsed; the previous transcript is used.")
		return false
	}
	tail := []map[string]any{}
	if s.writtenCount < len(s.items) {
		tail = s.items[s.writtenCount:]
	}
	messages, ids, ok := s.fromLines(lines, pool, tail, cwd, ctx)
	if !ok {
		s.note(ctx, "[harness] your edited transcript has an entry that is neither text nor images; the previous transcript is used.")
		return false
	}
	before := s.writtenCount
	s.items = repair(messages)
	if len(ids) > len(s.items) {
		s.ids = append([]string(nil), ids[:len(s.items)]...)
	} else {
		s.ids = append([]string(nil), ids...)
	}
	for len(s.ids) < len(s.items) {
		s.ids = append(s.ids, s.newID())
	}
	for _, id := range s.ids {
		if match := idPattern.FindStringSubmatch(id); match != nil {
			var number int
			fmt.Sscanf(match[1], "%d", &number)
			if number+1 > s.nextID {
				s.nextID = number + 1
			}
		}
	}
	s.editedPending = true
	s.note(ctx, fmt.Sprintf("[harness] loaded your edited transcript (%d -> %d lines).", before, len(lines)))
	return true
}

func commas(value float64) string {
	negative := value < 0
	if negative {
		value = -value
	}
	digits := fmt.Sprintf("%d", int64(math.Round(value)))
	for i := len(digits) - 3; i > 0; i -= 3 {
		digits = digits[:i] + "," + digits[i:]
	}
	if negative {
		return "-" + digits
	}
	return digits
}

// seedTotals restores the spend already in the session log, so a resumed
// session starts its footer and meter from the previous cost instead of zero.
func (s *state) seedTotals(ctx sdk.Context) {
	entries, err := ctx.GetEntries()
	if err != nil {
		return
	}
	s.totals = totalsFromEntries(entries)
	s.lastContextTokens = lastPromptFromEntries(entries)
	s.contextEst = nil
}

// lastPromptFromEntries is the prompt-token count of the last assistant reply
// in the session log, so a resumed footer starts from the previous context.
func lastPromptFromEntries(entries []json.RawMessage) *float64 {
	var last *float64
	for _, raw := range entries {
		var entry struct {
			Type    string `json:"type"`
			Message struct {
				Role  string         `json:"role"`
				Usage map[string]any `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &entry) != nil || entry.Type != "message" || entry.Message.Role != "assistant" {
			continue
		}
		usage := entry.Message.Usage
		if usage == nil {
			continue
		}
		prompt := numberOrZero(usage["input"]) + numberOrZero(usage["cacheRead"]) + numberOrZero(usage["cacheWrite"])
		if prompt > 0 {
			tokens := prompt
			last = &tokens
		}
	}
	return last
}

func totalsFromEntries(entries []json.RawMessage) totals {
	var total totals
	for _, raw := range entries {
		var entry struct {
			Type    string `json:"type"`
			Message struct {
				Role  string         `json:"role"`
				Usage map[string]any `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(raw, &entry) != nil {
			continue
		}
		if entry.Type != "message" || entry.Message.Role != "assistant" {
			continue
		}
		usage := entry.Message.Usage
		if usage == nil {
			continue
		}
		total.input += numberOrZero(usage["input"])
		total.cacheRead += numberOrZero(usage["cacheRead"])
		total.cacheWrite += numberOrZero(usage["cacheWrite"])
		total.output += numberOrZero(usage["output"])
		if cost := mapValue(usage["cost"]); cost != nil {
			total.cost += numberOrZero(cost["total"])
		}
	}
	return total
}

func (s *state) meterLine(turn int, ctx sdk.Context) string {
	window := 0
	last := s.lastContextTokens
	if usage, err := ctx.GetContextUsage(); err == nil && usage != nil {
		window = usage.ContextWindow
		if last == nil && usage.Tokens != nil {
			tokens := float64(*usage.Tokens)
			last = &tokens
		}
	}
	context := contextFigure(last, s.contextEst, window)
	elapsed := time.Since(s.startedAt).Minutes()
	if elapsed < 0 {
		elapsed = 0
	}
	return meterText(turn, context, s.totals, elapsed)
}

func meterText(turn int, context string, totals totals, elapsed float64) string {
	return fmt.Sprintf("[harness] turn %d | context %s | total in %s (cached %s) out %s | $%.2f | %.1f min elapsed",
		turn, context, commas(totals.input), commas(totals.cacheRead), commas(totals.output), totals.cost, elapsed)
}

// restoreLastGood puts back the last transcript the provider accepted, keeping
// messages added since then (the prompt that triggered the failed request).
func (s *state) restoreLastGood(reason string) {
	restored := make([]map[string]any, 0, len(s.lastGood)+len(s.extraSinceGood)+1)
	restored = append(restored, s.lastGood...)
	restored = append(restored, s.extraSinceGood...)
	restored = append(restored, map[string]any{
		"role":       "custom",
		"customType": noteType,
		"content":    "[harness] the API rejected your edited transcript (" + reason + "); the last accepted transcript was restored.",
		"display":    true,
		"timestamp":  time.Now().UnixMilli(),
	})
	s.items = restored
	s.ids = s.freshIDs(len(restored))
	s.extraSinceGood = nil
	s.lastGood = cloneMessages(restored)
	s.editedPending = false
	s.contextEst = nil
}

func renderSystemPrompt(ctx sdk.Context) (string, bool) {
	template := promptTemplate(ctx.Cwd())
	if len(template) == 0 {
		return "", false
	}
	return renderPrompt(string(template), transcriptPath(ctx), ctx.Mode()), true
}

func renderPrompt(template, transcript, mode string) string {
	prompt := strings.ReplaceAll(template, "{transcript_path}", transcript)
	prompt = strings.ReplaceAll(prompt, "{image_part}", `{"type":"image","path":"screenshot.png"}`)
	if mode == "tui" || mode == "rpc" {
		prompt += "\nThis is an interactive session with a person. A reply without a tool call ends your turn and is shown to them; their next message continues the session.\n"
	}
	return prompt
}

func enforceLoadout(ctx sdk.Context) {
	if !active(ctx) {
		return
	}
	ctx.SetActiveTools([]string{"bash", "codemode"})
}
