package interactive

import (
	"encoding/json"
	"testing"
)

func TestUpdateArgsSkipsUnchangedRawMessage(t *testing.T) {
	_, cleanup := newTestAppB(t)
	defer cleanup()
	raw := json.RawMessage(`{"path":"a.txt","content":"body"}`)
	component := NewToolExecutionComponent("write", "id", raw, ToolExecutionOptions{}, nil, nil, "")
	component.UpdateArgs(raw)
	if component.argsPending {
		t.Fatal("equal raw arguments marked the display pending")
	}
	component.UpdateArgs(json.RawMessage(`{"path":"b.txt","content":"body"}`))
	if !component.argsPending {
		t.Fatal("changed raw arguments did not mark the display pending")
	}
}
