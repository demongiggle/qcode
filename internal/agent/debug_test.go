package agent

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"qcode/internal/llm"
	"qcode/internal/trace"
)

func TestDebugTraceRoundTrip(t *testing.T) {
	m := NewAgentManager(context.Background(), 2)
	t.Cleanup(m.Shutdown)
	m.SetFactory(func(id, name, model string, main bool) (*Agent, error) {
		return New(&fakeProvider{}, model, &skillToolset{}, trace.New(io.Discard, false), io.Discard, 4), nil
	})
	if _, err := m.CreateMain("model"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SubmitAndWait(context.Background(), "main", "do work"); err != nil {
		t.Fatal(err)
	}
	log := m.DebugTrace()
	want := []string{"request", "response", "tool_result", "request", "response"}
	if len(log.Events) != len(want) {
		t.Fatalf("events = %+v", log.Events)
	}
	for i, event := range log.Events {
		if event.Kind != want[i] || event.AgentID != "main" || event.RequestID == "" || event.RequestID != log.Events[0].RequestID {
			t.Fatalf("event %d = %+v", i, event)
		}
	}
	var first, next struct {
		Messages []int
		Tools    int
	}
	if err := json.Unmarshal(log.Events[0].Data, &first); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(log.Events[3].Data, &next); err != nil {
		t.Fatal(err)
	}
	if first.Tools != next.Tools || first.Messages[0] != next.Messages[0] || !strings.Contains(string(log.Values[first.Tools]), "skill") {
		t.Fatal("repeated request data lost")
	}
	for i, text := range map[int]string{1: "result.txt", 2: "skill instructions", 4: `"output":"finished"`} {
		if !strings.Contains(string(log.Events[i].Data), text) {
			t.Fatalf("missing %s in %s", text, log.Events[i].Data)
		}
	}
	if !strings.Contains(string(log.Values[next.Messages[len(next.Messages)-1]]), "skill instructions") {
		t.Fatal("missing tool reply")
	}
}

func TestDebugTraceFailedCall(t *testing.T) {
	m := newTestManager(t, 2)
	if _, err := m.SubmitAndWait(context.Background(), "main", "fail"); err == nil {
		t.Fatal("expected provider error")
	}
	log := m.DebugTrace()
	if len(log.Events) != 2 || log.Events[1].Error != "provider failed" {
		t.Fatalf("events = %+v", log.Events)
	}
	msg := llm.Message{Images: []llm.Image{{MediaType: "image/png", Data: []byte("abc")}}, ToolCalls: []llm.ToolCall{{Arguments: json.RawMessage("broken")}}}
	data := string(debugJSON(debugMessage(msg)))
	if !strings.Contains(data, "YWJj") || !strings.Contains(data, "broken") {
		t.Fatal(data)
	}
}
