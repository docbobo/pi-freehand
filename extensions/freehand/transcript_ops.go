package freehand

import (
	"crypto/sha256"
	"encoding/hex"
	wire "example.com/freehand-transcript"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	sdk "github.com/Pi-in-Go/PiG/extensions/sdk"
)

func (s *transcript) reset() {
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

func (s *transcript) newID() string {
	id := fmt.Sprintf("m%d", s.nextID)
	s.nextID++
	return id
}

func (s *transcript) writeTranscript(ctx sdk.Context) {
	s.writeTranscriptAt(transcriptPath(ctx))
}

func (s *transcript) writeTranscriptAt(path string) {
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
	var entries []wire.Entry
	for i, message := range s.items {
		line, err := marshalJS(lineFor(message, s.ids[i]))
		if err != nil {
			continue
		}
		decoded, err := wire.Decode(string(line))
		if err != nil || len(decoded) != 1 {
			continue
		}
		entries = append(entries, decoded[0])
	}
	body := wire.Encode(entries)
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

func (s *transcript) note(ctx sdk.Context, text string) {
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

func (s *transcript) addedMessage(line map[string]any, ctx sdk.Context) map[string]any {
	return s.addedMessageAt(line, ctx.Cwd(), ctx)
}

func (s *transcript) addedMessageAt(line map[string]any, cwd string, ctx sdk.Context) map[string]any {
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

func (s *transcript) constructed(line map[string]any, ctx sdk.Context) map[string]any {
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

func (s *transcript) modelIdentity(ctx sdk.Context) (api, provider, model string) {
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

func (s *transcript) byID() map[string]map[string]any {
	index := make(map[string]map[string]any, len(s.items))
	for i, message := range s.items {
		if i < len(s.ids) && s.ids[i] != "" {
			index[s.ids[i]] = message
		}
	}
	return index
}

func (s *transcript) fromLines(lines, pool, tail []map[string]any, cwd string, ctx sdk.Context) ([]map[string]any, []string, bool) {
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

func (s *transcript) adoptIfEdited(ctx sdk.Context, pool []map[string]any) bool {
	return s.adoptIfEditedAt(transcriptPath(ctx), ctx.Cwd(), pool, ctx)
}

func (s *transcript) adoptIfEditedAt(path, cwd string, pool []map[string]any, ctx sdk.Context) bool {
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

// seedTotals restores the spend already in the session log, so a resumed
// session starts its footer and meter from the previous cost instead of zero.
func (s *transcript) seedTotals(ctx sdk.Context) {
	entries, err := ctx.GetEntries()
	if err != nil {
		return
	}
	s.totals = totalsFromEntries(entries)
	s.lastContextTokens = lastPromptFromEntries(entries)
	s.contextEst = nil
}

func (s *transcript) meterLine(turn int, ctx sdk.Context) string {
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

// restoreLastGood puts back the last transcript the provider accepted, keeping
// messages added since then (the prompt that triggered the failed request).
func (s *transcript) restoreLastGood(reason string) {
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

// injectContext prepends the context block to the first user message of a new
// session. It returns whether it changed the transcript.
func (s *transcript) injectContext(ctx sdk.Context) bool {
	if !s.contextPending {
		return false
	}
	block := s.contextBlock(ctx)
	if block == "" {
		return false
	}
	return s.injectContextBlock(block)
}

func (s *transcript) injectContextBlock(block string) bool {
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

func (s *transcript) freshIDs(count int) []string {
	ids := make([]string, count)
	for i := range ids {
		ids[i] = s.newID()
	}
	return ids
}

// contextBlock builds the <context> block FreeHand puts before the first user
// message. PiG hands the extension the context files and skills it loaded; the
// environment and the MCP server list are gathered here. The block is built
// once, on the first request of a new session, and then lives in the
// transcript like upstream's first message.
func (s *transcript) contextBlock(ctx sdk.Context) string {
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

// emitHUD publishes the figures the footer draws. It runs after a mutation, so
// the lock is not held while the event bus calls into the UI extension.
func (s *transcript) emitHUD(ctx sdk.Context) {
	if !connected(ctx) || !active(ctx) {
		return
	}
	s.mu.Lock()
	payload := map[string]any{"cost": s.totals.cost}
	if s.lastContextTokens != nil {
		payload["last"] = *s.lastContextTokens
	}
	if s.contextEst != nil {
		payload["estimate"] = *s.contextEst
	}
	s.mu.Unlock()
	_ = ctx.Events().Emit(hudChannel, payload)
}

// OnContext answers the host's context event with the transcript the provider
// should see: the branch's pool, the model's edits, and the context block on
// the first message.
func (s *transcript) OnContext(ctx sdk.Context, data map[string]any) map[string]any {
	s.mu.Lock()
	pool := messagesFrom(data["messages"])

	if s.resetFromBranch {
		s.items = cloneMessages(pool)
		s.ids = s.freshIDs(len(s.items))
		s.poolLen = len(pool)
		s.extraSinceGood = nil
		s.editedPending = false
		s.lastGood = cloneMessages(s.items)
		s.resetFromBranch = false
		s.writeTranscript(ctx)
		messages := messageList(s.items)
		s.mu.Unlock()
		s.emitHUD(ctx)
		return map[string]any{"messages": messages}
	}

	if len(s.items) == 0 {
		// A resumed session: the file is the transcript. The branch is only a
		// pool to reuse untouched message objects from; the new prompt at the
		// end is appended to it.
		before := cloneMessages(pool)
		if s.adoptIfEdited(ctx, pool) {
			s.contextEst = estimateTokens(s.lastContextTokens, before, s.items)
			if len(pool) > 0 {
				last := pool[len(pool)-1]
				role := stringValue(last["role"])
				if (role == "user" || role == "custom") &&
					(len(s.items) == 0 || stable(s.items[len(s.items)-1]["content"]) != stable(last["content"])) {
					s.items = append(s.items, last)
					s.ids = append(s.ids, s.newID())
					s.extraSinceGood = append(s.extraSinceGood, last)
				}
			}
			s.editedPending = false
			s.lastGood = cloneMessages(s.items)
			s.poolLen = len(pool)
			s.writeTranscript(ctx)
			messages := messageList(s.items)
			s.mu.Unlock()
			s.emitHUD(ctx)
			return map[string]any{"messages": messages}
		}
		// No file (a new session): PiG's messages are the transcript from here on.
		s.items = cloneMessages(pool)
		s.ids = s.freshIDs(len(s.items))
		s.lastGood = cloneMessages(s.items)
		s.extraSinceGood = nil
		s.poolLen = len(pool)
		s.contextPending = true
		s.injectContext(ctx)
		if len(s.items) > 0 {
			s.writeTranscript(ctx)
		}
		messages := messageList(s.items)
		s.mu.Unlock()
		return map[string]any{"messages": messages}
	}

	// PiG rebuilds and clones its messages for every request, so identity cannot
	// say what is new. The branch grows by exactly the messages PiG appended since
	// the last event; the ones we own (assistant, tool results) were already added
	// at turn_end, leaving user/extension messages.
	fresh := len(pool) - s.poolLen
	if fresh < 0 {
		fresh = 0
	}
	added := 0
	if fresh > 0 {
		for _, message := range pool[len(pool)-fresh:] {
			switch stringValue(message["role"]) {
			case "user", "custom", "bashExecution":
				s.items = append(s.items, message)
				s.ids = append(s.ids, s.newID())
				s.extraSinceGood = append(s.extraSinceGood, message)
				added++
			}
		}
	}
	s.poolLen = len(pool)
	before := cloneMessages(s.items)
	adopted := s.adoptIfEdited(ctx, pool)
	if adopted {
		s.contextEst = estimateTokens(s.lastContextTokens, before, s.items)
	}
	injected := s.injectContext(ctx)
	if added > 0 || adopted || injected {
		s.writeTranscript(ctx)
	}
	messages := messageList(s.items)
	s.mu.Unlock()
	if adopted {
		s.emitHUD(ctx)
	}
	return map[string]any{"messages": messages}
}

// OnTurnEnd records the turn's usage, appends the assistant message and its
// tool results, and writes the meter line the thread and the file carry.
func (s *transcript) OnTurnEnd(ctx sdk.Context, data map[string]any) {
	s.mu.Lock()
	message := mapValue(data["message"])
	if usage := mapValue(message["usage"]); usage != nil {
		s.totals.input += numberOrZero(usage["input"])
		s.totals.cacheRead += numberOrZero(usage["cacheRead"])
		s.totals.cacheWrite += numberOrZero(usage["cacheWrite"])
		s.totals.output += numberOrZero(usage["output"])
		if cost := mapValue(usage["cost"]); cost != nil {
			s.totals.cost += numberOrZero(cost["total"])
		}
		// What the request really cost in prompt tokens. A failed request
		// reports no usable number, which leaves the previous one in place.
		prompt := numberOrZero(usage["input"]) + numberOrZero(usage["cacheRead"]) + numberOrZero(usage["cacheWrite"])
		if prompt > 0 {
			s.lastContextTokens = &prompt
			s.contextEst = nil
		}
	}
	// A failed request never produced a turn: there is nothing to add to the
	// transcript, and the edited transcript it carried is not accepted.
	// agent_before_settle restores it.
	if stringValue(message["stopReason"]) == "error" {
		s.mu.Unlock()
		s.emitHUD(ctx)
		return
	}

	tail := make([]map[string]any, 0, 1+len(listValue(data["toolResults"])))
	if message != nil {
		tail = append(tail, message)
	}
	for _, raw := range listValue(data["toolResults"]) {
		if result := mapValue(raw); result != nil {
			tail = append(tail, result)
		}
	}
	for _, item := range tail {
		s.items = append(s.items, item)
		s.ids = append(s.ids, s.newID())
	}
	s.poolLen += len(tail)
	s.extraSinceGood = nil
	s.lastGood = cloneMessages(s.items)
	s.editedPending = false

	before := cloneMessages(s.items)
	if !s.compacting && s.adoptIfEdited(ctx, nil) {
		// The edit is what the next request carries, so the number must
		// describe it before that request reports real usage.
		s.contextEst = estimateTokens(s.lastContextTokens, before, s.items)
	}
	meterTurn := 1
	for _, item := range s.items {
		if stringValue(item["customType"]) == meterType {
			meterTurn++
		}
	}
	s.items = append(s.items, map[string]any{
		"role":       "custom",
		"customType": meterType,
		"content":    s.meterLine(meterTurn, ctx),
		"display":    true,
		"timestamp":  time.Now().UnixMilli(),
	})
	s.ids = append(s.ids, s.newID())
	s.writeTranscript(ctx)
	s.mu.Unlock()
	s.emitHUD(ctx)
}

// OnBeforeSettle restores the last transcript the provider accepted when a
// request ends in an error after the model edited it.
func (s *transcript) OnBeforeSettle(ctx sdk.Context, data map[string]any) (map[string]any, bool) {
	s.mu.Lock()
	if stringValue(data["outcome"]) != "error" || !s.editedPending || s.lastGood == nil {
		s.mu.Unlock()
		return nil, false
	}
	// The failed reply is a session entry of its own; it is hidden so the
	// continuation ends on a message the provider accepts (not an assistant error).
	errorID, reason, _ := findErrorEntry(ctx)
	s.restoreLastGood(reason)
	s.writeTranscript(ctx)
	s.mu.Unlock()
	s.emitHUD(ctx)

	entries := []any{}
	if errorID != "" {
		entries = append(entries, map[string]any{
			"type":        "context_edit",
			"targetId":    errorID,
			"replacement": nil,
		})
	}
	return map[string]any{"entries": entries, "continue": true}, true
}

// Reset starts a session's transcript from nothing.
func (s *transcript) Reset() {
	s.mu.Lock()
	s.reset()
	s.mu.Unlock()
}

// SeedTotals reads the session's prior usage, so a resumed session's footer
// and meter start where they left off.
func (s *transcript) SeedTotals(ctx sdk.Context) {
	s.mu.Lock()
	s.seedTotals(ctx)
	s.mu.Unlock()
}

// Write persists the transcript now; the model may edit the file at any time.
func (s *transcript) Write(ctx sdk.Context) {
	s.mu.Lock()
	s.writeTranscript(ctx)
	s.mu.Unlock()
}

// CaptureContext records the context files and skills PiG loaded for the
// first request; the context block is built from them once.
func (s *transcript) CaptureContext(options map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.contextCaptured {
		return
	}
	s.contextFiles = contextFilesFromOptions(options["contextFiles"])
	s.contextSkills = skillsFromOptions(options["skills"])
	s.contextCaptured = true
}

func (s *transcript) BeginCompact() {
	s.mu.Lock()
	s.compacting = true
	s.mu.Unlock()
}

func (s *transcript) EndCompact() {
	s.mu.Lock()
	s.compacting = false
	s.resetFromBranch = true
	s.mu.Unlock()
}

func (s *transcript) FailedCompact() {
	s.mu.Lock()
	s.compacting = false
	s.mu.Unlock()
}

func (s *transcript) MarkBranchReset() {
	s.mu.Lock()
	s.resetFromBranch = true
	s.mu.Unlock()
}

func (s *transcript) SetStartedAt(at time.Time) {
	s.mu.Lock()
	s.startedAt = at
	s.mu.Unlock()
}
