package core

import (
	"testing"

	"simplgent/internal/llm"
	"simplgent/internal/store"
)

func TestRebuildMessagesPatchesDanglingToolCalls(t *testing.T) {
	call := func(id string) llm.ToolCall {
		var tc llm.ToolCall
		tc.ID = id
		tc.Type = "function"
		tc.Function.Name = "bash"
		return tc
	}
	hist := []store.StoredMessage{
		{Role: "user", Content: store.PartsFromUser("hi")},
		{Role: "assistant", Content: store.PartsFromAssistant("", []llm.ToolCall{call("a"), call("b")})},
		{Role: "tool", Content: store.PartsFromToolResult("a", "ok")},
		{Role: "user", Content: store.PartsFromUser("again")},
		{Role: "assistant", Content: store.PartsFromAssistant("", []llm.ToolCall{call("c")})},
	}
	got := rebuildMessages(hist)

	var roles, ids []string
	for _, m := range got {
		roles = append(roles, m.Role)
		ids = append(ids, m.ToolCallID)
	}
	wantRoles := []string{"user", "assistant", "tool", "tool", "user", "assistant", "tool"}
	wantIDs := []string{"", "", "a", "b", "", "", "c"}
	if len(roles) != len(wantRoles) {
		t.Fatalf("roles = %v, want %v", roles, wantRoles)
	}
	for i := range wantRoles {
		if roles[i] != wantRoles[i] || ids[i] != wantIDs[i] {
			t.Fatalf("message %d = %s/%q, want %s/%q (all: %v %v)", i, roles[i], ids[i], wantRoles[i], wantIDs[i], roles, ids)
		}
	}
	if got[3].Content == "" || got[1].ToolCalls == nil {
		t.Fatalf("placeholder or tool calls lost: %+v", got)
	}
}
