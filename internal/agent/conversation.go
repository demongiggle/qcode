package agent

import (
	"slices"
	"sync"
	"sync/atomic"

	"qcode/internal/llm"
)

// conversation is owned by the running prompt. The checkpoint is its published snapshot.
type conversation struct {
	responseMu     sync.RWMutex
	lastResponse   string
	system         string
	messages       []llm.Message
	chatGPTContext chatGPTContextHistory
	skillContext   skillContextHistory
	pendingImages  []llm.Image
	taskContext    string
	dynamicContext string
	checkpoint     atomic.Pointer[[]byte]
}

// ContextSnapshot returns an independent copy of the conversation.
func (a *conversation) ContextSnapshot() []llm.Message {
	messages := make([]llm.Message, len(a.messages))
	for i, msg := range a.messages {
		next := msg
		next.ToolCalls = slices.Clone(msg.ToolCalls)
		for j := range next.ToolCalls {
			next.ToolCalls[j].Arguments = slices.Clone(msg.ToolCalls[j].Arguments)
		}
		next.Images = slices.Clone(msg.Images)
		for j := range next.Images {
			next.Images[j].Data = slices.Clone(msg.Images[j].Data)
		}
		next.ReasoningDetails = slices.Clone(msg.ReasoningDetails)
		messages[i] = next
	}
	return messages
}

// Repair unfinished calls only when the user elects to run another turn.
// Reports whether the message slice was modified.
func (a *conversation) repairInterruptedCalls() bool {
	var repaired []llm.Message
	for i, m := range a.messages {
		if m.Role == "tool" {
			continue
		}
		repaired = append(repaired, m)
		for _, call := range m.ToolCalls {
			result := llm.Message{Role: "tool", Name: call.Name, ToolCallID: call.ID, Content: "Interrupted before a result was recorded; execution outcome is unknown. Inspect current state before retrying."}
			for j := i + 1; j < len(a.messages) && a.messages[j].Role == "tool"; j++ {
				if a.messages[j].ToolCallID == call.ID {
					result = a.messages[j]
					break
				}
			}
			repaired = append(repaired, result)
		}
	}
	changed := len(repaired) != len(a.messages)
	if changed {
		a.chatGPTContext = chatGPTContextHistory{}
	}
	a.messages = repaired
	a.appendPendingImages()
	return changed
}

func (a *conversation) setLastResponse(text string) {
	a.responseMu.Lock()
	a.lastResponse = text
	a.responseMu.Unlock()
}

// LastResponse returns the final assistant text from the latest run.
func (a *conversation) LastResponse() string {
	a.responseMu.RLock()
	defer a.responseMu.RUnlock()
	return a.lastResponse
}

func loadedImagesMessage(images []llm.Image) llm.Message {
	return llm.Message{Role: "user", Content: "Image data loaded by the requested tool calls.", Images: images}
}

func (a *conversation) appendPendingImages() bool {
	if len(a.pendingImages) == 0 {
		return false
	}
	a.messages = append(a.messages, loadedImagesMessage(a.pendingImages))
	a.pendingImages = nil
	return true
}
