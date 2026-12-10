package freehand

import (
	"reflect"
	"testing"

	sdk "github.com/MichaelKinsy/PiG/extensions/sdk"
)

func messageEntry(id, parent, role string, content any) map[string]any {
	return map[string]any{
		"id":       id,
		"parentId": parent,
		"type":     "message",
		"message":  map[string]any{"role": role, "content": content},
	}
}

func projected(entries ...map[string]any) []sdk.ProjectedSessionEntry {
	out := make([]sdk.ProjectedSessionEntry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, sdk.ProjectedSessionEntry{
			SourceEntry: entry,
			Messages:    []map[string]any{{"role": "visible"}},
		})
	}
	return out
}

func draftList(t *testing.T, drafts []any) []map[string]any {
	t.Helper()
	out := make([]map[string]any, len(drafts))
	for i, raw := range drafts {
		draft, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("draft %d is %T, want map", i, raw)
		}
		out[i] = draft
	}
	return out
}

func TestStableIgnoresKeyOrder(t *testing.T) {
	a := map[string]any{"b": []any{map[string]any{"y": 2, "x": 1}}, "a": "text"}
	b := map[string]any{"a": "text", "b": []any{map[string]any{"x": 1, "y": 2}}}
	if stable(a) != stable(b) {
		t.Fatalf("stable differs for equal values:\n%s\n%s", stable(a), stable(b))
	}
	if stable(nil) == stable("null") {
		t.Fatal("null and the string \"null\" must differ")
	}
}

func TestDeletedUserMessageIsOmitted(t *testing.T) {
	user := messageEntry("u1", "", "user", []any{map[string]any{"type": "text", "text": "hello"}})
	drafts := draftList(t, buildContextEdits(
		map[string]map[string]any{},
		projected(user),
		[]map[string]any{user},
	))
	want := []map[string]any{{"type": "context_edit", "targetId": "u1", "replacement": nil}}
	if !reflect.DeepEqual(drafts, want) {
		t.Fatalf("drafts = %#v, want %#v", drafts, want)
	}
}

func TestRewrittenUserMessageCarriesNewContent(t *testing.T) {
	user := messageEntry("u1", "", "user", []any{map[string]any{"type": "text", "text": "hello"}})
	edited := messageEntry("u1", "", "user", []any{map[string]any{"type": "text", "text": "short"}})
	drafts := draftList(t, buildContextEdits(
		map[string]map[string]any{"u1": edited},
		projected(user),
		[]map[string]any{user},
	))
	want := []map[string]any{{
		"type":        "context_edit",
		"targetId":    "u1",
		"replacement": map[string]any{"content": []any{map[string]any{"type": "text", "text": "short"}}},
	}}
	if !reflect.DeepEqual(drafts, want) {
		t.Fatalf("drafts = %#v, want %#v", drafts, want)
	}
}

func TestReformattedContentIsNotAnEdit(t *testing.T) {
	user := messageEntry("u1", "", "user", map[string]any{"text": "hello", "kind": "note"})
	edited := messageEntry("u1", "", "user", map[string]any{"kind": "note", "text": "hello"})
	drafts := buildContextEdits(
		map[string]map[string]any{"u1": edited},
		projected(user),
		[]map[string]any{user},
	)
	if len(drafts) != 0 {
		t.Fatalf("drafts = %#v, want none", drafts)
	}
}

func TestOmittingToolResultOmitsTheWholeCallGroup(t *testing.T) {
	assistant := messageEntry("a1", "", "assistant", []any{map[string]any{
		"type": "toolCall", "id": "call-1", "name": "bash", "arguments": map[string]any{"command": "ls"},
	}})
	result := messageEntry("t1", "a1", "toolResult", []any{map[string]any{"type": "text", "text": "out"}})
	answer := messageEntry("a2", "t1", "assistant", []any{map[string]any{"type": "text", "text": "done"}})
	branch := []map[string]any{assistant, result, answer}
	drafts := draftList(t, buildContextEdits(
		map[string]map[string]any{
			"a1": assistant,
			"a2": answer,
		},
		projected(result),
		branch,
	))
	want := []map[string]any{
		{"type": "context_edit", "targetId": "a1", "replacement": nil},
		{"type": "context_edit", "targetId": "t1", "replacement": nil},
	}
	if !reflect.DeepEqual(drafts, want) {
		t.Fatalf("drafts = %#v, want %#v", drafts, want)
	}
}

func TestAssistantWithToolCallsCannotBeRewritten(t *testing.T) {
	assistant := messageEntry("a1", "", "assistant", []any{map[string]any{
		"type": "toolCall", "id": "call-1", "name": "bash", "arguments": map[string]any{"command": "ls"},
	}})
	edited := messageEntry("a1", "", "assistant", []any{map[string]any{
		"type": "toolCall", "id": "call-1", "name": "bash", "arguments": map[string]any{"command": "pwd"},
	}})
	drafts := buildContextEdits(
		map[string]map[string]any{"a1": edited},
		projected(assistant),
		[]map[string]any{assistant},
	)
	if len(drafts) != 0 {
		t.Fatalf("drafts = %#v, want none", drafts)
	}
}

func TestCustomMessageEditAndDelete(t *testing.T) {
	custom := map[string]any{"id": "c1", "type": "custom_message", "customType": "note", "content": "old"}
	edited := map[string]any{"id": "c1", "type": "custom_message", "customType": "note", "content": "new"}
	drafts := draftList(t, buildContextEdits(
		map[string]map[string]any{"c1": edited},
		projected(custom),
		[]map[string]any{custom},
	))
	want := []map[string]any{{
		"type":        "context_edit",
		"targetId":    "c1",
		"replacement": map[string]any{"content": "new"},
	}}
	if !reflect.DeepEqual(drafts, want) {
		t.Fatalf("rewrite drafts = %#v, want %#v", drafts, want)
	}

	drafts = draftList(t, buildContextEdits(
		map[string]map[string]any{},
		projected(custom),
		[]map[string]any{custom},
	))
	want = []map[string]any{{"type": "context_edit", "targetId": "c1", "replacement": nil}}
	if !reflect.DeepEqual(drafts, want) {
		t.Fatalf("delete drafts = %#v, want %#v", drafts, want)
	}
}

func TestUndefinedIsNotAnEdit(t *testing.T) {
	custom := map[string]any{"id": "c1", "type": "custom_message", "customType": "note"}
	edited := map[string]any{"id": "c1", "type": "custom_message", "customType": "note"}
	drafts := buildContextEdits(
		map[string]map[string]any{"c1": edited},
		projected(custom),
		[]map[string]any{custom},
	)
	if len(drafts) != 0 {
		t.Fatalf("drafts = %#v, want none", drafts)
	}
}
