package agent

import (
	"testing"

	"qcode/internal/llm"
)

func TestConversationSnapshotOwnsReplayData(t *testing.T) {
	history := conversation{messages: []llm.Message{{
		Role: "assistant", ReasoningDetails: []byte("reason"),
		ToolCalls: []llm.ToolCall{{Arguments: []byte("args")}},
		Images:    []llm.Image{{Data: []byte("image")}},
	}}}
	msg := history.ContextSnapshot()[0]
	msg.ReasoningDetails[0], msg.ToolCalls[0].Arguments[0], msg.Images[0].Data[0] = 'X', 'X', 'X'
	got := history.messages[0]
	if string(got.ReasoningDetails) != "reason" || string(got.ToolCalls[0].Arguments) != "args" || string(got.Images[0].Data) != "image" {
		t.Fatalf("snapshot mutation reached durable history: %+v", got)
	}
}
