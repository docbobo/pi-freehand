// Package transcript is the wire format of FreeHand's editable transcript: one
// JSON message per line. The harness writes it and the thread replays it, so
// both sides share this encoder and decoder rather than their own map shapes.
package transcript

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Entry is one transcript line. Content is kept as the raw JSON the file
// holds, so a decode and encode round trip keeps the file's bytes.
type Entry struct {
	ID         string          `json:"id"`
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	CustomType string          `json:"customType,omitempty"`
	ToolCallID string          `json:"toolCallId,omitempty"`
	ToolName   string          `json:"toolName,omitempty"`
	IsError    *bool           `json:"isError,omitempty"`
}

// Decode reads a transcript file. A line that is not a message is an error
// naming the line, so the caller can show it rather than drop the turn.
func Decode(text string) ([]Entry, error) {
	var entries []Entry
	for i, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var entry Entry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// Encode writes entries back as the file's lines, one message per line.
func Encode(entries []Entry) string {
	var out bytes.Buffer
	for _, entry := range entries {
		if entry.Role == "toolResult" && entry.IsError == nil {
			isError := false
			entry.IsError = &isError
		}
		line, err := json.Marshal(lineMap(entry))
		if err != nil {
			continue
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	return out.String()
}

// lineMap is the entry as the harness writes it: a map, so keys come out in
// alphabetical order, as marshalJS produces them.
func lineMap(entry Entry) map[string]any {
	line := map[string]any{"id": entry.ID, "role": entry.Role, "content": entry.Content}
	switch entry.Role {
	case "custom":
		line["customType"] = entry.CustomType
	case "toolResult":
		line["toolCallId"] = entry.ToolCallID
		line["toolName"] = entry.ToolName
		line["isError"] = entry.IsError != nil && *entry.IsError
	}
	return line
}
