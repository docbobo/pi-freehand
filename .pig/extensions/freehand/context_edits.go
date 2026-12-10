package freehand

import (
	"encoding/json"
	"os"
	"sort"
	"strconv"
	"strings"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

var editableRoles = map[string]bool{
	"user":       true,
	"assistant":  true,
	"toolResult": true,
}

// stable serializes a JSON value independent of object key order, so a model
// that reformats an entry without changing what it says produces no edit.
func stable(value any) string {
	var b strings.Builder
	writeStable(&b, value)
	return b.String()
}

func writeStable(b *strings.Builder, value any) {
	switch v := value.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if v {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		encoded, _ := json.Marshal(v)
		b.Write(encoded)
	case float64:
		b.WriteString(strconv.FormatFloat(v, 'g', -1, 64))
	case json.Number:
		b.WriteString(string(v))
	case int:
		b.WriteString(strconv.Itoa(v))
	case int64:
		b.WriteString(strconv.FormatInt(v, 10))
	case []any:
		b.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			writeStable(b, item)
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			encoded, _ := json.Marshal(key)
			b.Write(encoded)
			b.WriteByte(':')
			writeStable(b, v[key])
		}
		b.WriteByte('}')
	default:
		encoded, err := json.Marshal(v)
		if err != nil {
			b.WriteString(strconv.Quote(err.Error()))
			return
		}
		b.Write(encoded)
	}
}

func transcriptMap(path string) map[string]map[string]any {
	byID := map[string]map[string]any{}
	raw, err := os.ReadFile(path)
	if err != nil {
		return byID
	}
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		var entry map[string]any
		if json.Unmarshal([]byte(trimmed), &entry) != nil {
			continue // half-written or hand-edited line: keep PiG's copy
		}
		if id, ok := entry["id"].(string); ok {
			byID[id] = entry
		}
	}
	return byID
}

func storedContent(entry map[string]any) (any, bool) {
	switch entry["type"] {
	case "custom_message":
		content, ok := entry["content"]
		return content, ok
	case "message":
		message, _ := entry["message"].(map[string]any)
		content, ok := message["content"]
		return content, ok
	}
	return nil, false
}

func proposedContent(source, inFile map[string]any) (any, bool) {
	if source["type"] == "custom_message" {
		if inFile["type"] != "custom_message" {
			return nil, false
		}
		content, ok := inFile["content"]
		return content, ok
	}
	if source["type"] != "message" {
		return nil, false
	}
	sourceMessage, _ := source["message"].(map[string]any)
	role, _ := sourceMessage["role"].(string)
	if !editableRoles[role] {
		return nil, false
	}
	inFileMessage, _ := inFile["message"].(map[string]any)
	if inFile["type"] != "message" || inFileMessage["role"] != role {
		return nil, false
	}

	// An assistant message that carries tool calls cannot be rewritten without
	// orphaning its results, so it can only be omitted whole.
	if role == "assistant" {
		parts, _ := sourceMessage["content"].([]any)
		for _, raw := range parts {
			part, _ := raw.(map[string]any)
			if part["type"] == "toolCall" {
				return nil, false
			}
		}
	}
	content, ok := inFileMessage["content"]
	return content, ok
}

// buildContextEdits turns transcript deletions and rewrites into context edits.
func buildContextEdits(
	file map[string]map[string]any,
	projection []sdk.ProjectedSessionEntry,
	branch []map[string]any,
) []any {
	byID := make(map[string]map[string]any, len(branch))
	for _, entry := range branch {
		if id, ok := entry["id"].(string); ok {
			byID[id] = entry
		}
	}

	omit := map[string]bool{}
	rewrite := map[string]any{}

	for _, projected := range projection {
		source := projected.SourceEntry
		// Empty means the entry is not model-visible, or a previous edit already removed it.
		if len(projected.Messages) == 0 {
			continue
		}
		if source["type"] == "context_edit" {
			continue
		}
		editable := source["type"] == "custom_message"
		if source["type"] == "message" {
			message, _ := source["message"].(map[string]any)
			role, _ := message["role"].(string)
			editable = editableRoles[role]
		}
		// Compaction and branch-summary entries carry model content but cannot be edited.
		if !editable {
			continue
		}
		id, ok := source["id"].(string)
		if !ok {
			continue
		}
		if _, ok := byID[id]; !ok {
			continue
		}
		fileEntry, ok := file[id]
		if !ok {
			omit[id] = true
			continue
		}
		proposed, ok := proposedContent(source, fileEntry)
		if !ok {
			continue
		}
		stored, hasStored := storedContent(source)
		if stableOrUndefined(proposed, true) != stableOrUndefined(stored, hasStored) {
			rewrite[id] = proposed
		}
	}

	// A tool call without its results, or a result without its call, is rejected
	// by the provider, so omissions travel in complete assistant/tool-result groups.
	for id := range omit {
		entry := byID[id]
		if entry["type"] != "message" {
			continue
		}
		message, _ := entry["message"].(map[string]any)
		role, _ := message["role"].(string)
		assistantID := ""
		switch role {
		case "assistant":
			assistantID = id
		case "toolResult":
			assistantID, _ = entry["parentId"].(string)
		}
		if assistantID == "" {
			continue
		}
		assistant := byID[assistantID]
		if assistant == nil {
			continue
		}
		assistantMessage, _ := assistant["message"].(map[string]any)
		calls, _ := assistantMessage["content"].([]any)
		hasCall := false
		for _, raw := range calls {
			part, _ := raw.(map[string]any)
			if part["type"] == "toolCall" {
				hasCall = true
				break
			}
		}
		if !hasCall {
			continue
		}
		omit[assistantID] = true
		for _, child := range branch {
			parentID, _ := child["parentId"].(string)
			if parentID == assistantID {
				if childID, ok := child["id"].(string); ok {
					omit[childID] = true
				}
			}
		}
	}

	drafts := make([]any, 0, len(omit)+len(rewrite))
	omittedIDs := make([]string, 0, len(omit))
	for id := range omit {
		omittedIDs = append(omittedIDs, id)
	}
	sort.Strings(omittedIDs)
	for _, id := range omittedIDs {
		delete(rewrite, id)
		drafts = append(drafts, map[string]any{
			"type":        "context_edit",
			"targetId":    id,
			"replacement": nil,
		})
	}
	rewrittenIDs := make([]string, 0, len(rewrite))
	for id := range rewrite {
		rewrittenIDs = append(rewrittenIDs, id)
	}
	sort.Strings(rewrittenIDs)
	for _, id := range rewrittenIDs {
		drafts = append(drafts, map[string]any{
			"type":        "context_edit",
			"targetId":    id,
			"replacement": map[string]any{"content": rewrite[id]},
		})
	}
	return drafts
}

func stableOrUndefined(value any, present bool) string {
	if !present {
		return "undefined"
	}
	return stable(value)
}

func contextEdits(ctx sdk.Context) []any {
	file, err := ctx.GetSessionFile()
	if err != nil || file == nil || *file == "" {
		return nil
	}
	projection, err := ctx.SessionManager().BuildSessionProjection()
	if err != nil {
		return nil
	}
	branch, err := ctx.SessionManager().GetBranch(nil)
	if err != nil {
		return nil
	}
	return buildContextEdits(transcriptMap(*file), projection.Entries, branch)
}
