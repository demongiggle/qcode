package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"qcode/internal/llm"
	"qcode/internal/session"
)

// Keep immutable snapshots outside checkpoints and context compaction. Requests
// usually repeat the entire conversation, so store each distinct payload once.
type debugJournal struct {
	mu    sync.Mutex
	index map[[32]byte]int
	trace session.DebugTrace
}

type debugRecorder struct {
	journal            *debugJournal
	agentID, requestID string
}

func (m *AgentManager) DebugTrace() session.DebugTrace {
	j := &m.debug
	j.mu.Lock()
	defer j.mu.Unlock()
	return session.DebugTrace{
		Values: append([]json.RawMessage{}, j.trace.Values...),
		Events: append([]session.DebugEvent{}, j.trace.Events...),
	}
}

func debugJSON(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		data, _ = json.Marshal(map[string]string{"capture_error": err.Error()})
	}
	return data
}

func (j *debugJournal) intern(v any) int {
	data := debugJSON(v)
	key := sha256.Sum256(data)
	j.mu.Lock()
	defer j.mu.Unlock()
	if id, ok := j.index[key]; ok {
		return id
	}
	if j.index == nil {
		j.index = make(map[[32]byte]int)
	}
	id := len(j.trace.Values)
	j.index[key] = id
	j.trace.Values = append(j.trace.Values, data)
	return id
}

func (d debugRecorder) record(kind string, data any, err error) {
	if d.journal == nil {
		return
	}
	event := session.DebugEvent{AgentID: d.agentID, RequestID: d.requestID, Kind: kind, Data: debugJSON(data)}
	if err != nil {
		event.Error = err.Error()
	}
	j := d.journal
	j.mu.Lock()
	defer j.mu.Unlock()
	event.Time = time.Now().UTC()
	j.trace.Events = append(j.trace.Events, event)
}

// Keep even malformed function arguments readable and include images omitted
// by llm.Message's normal JSON encoding.
func debugCall(call llm.ToolCall) any {
	return struct {
		llm.ToolCall
		Arguments string `json:"arguments"`
	}{call, string(call.Arguments)}
}

func debugMessage(msg llm.Message) any {
	calls := make([]any, 0, len(msg.ToolCalls))
	for _, call := range msg.ToolCalls {
		calls = append(calls, debugCall(call))
	}
	return struct {
		llm.Message
		Calls  []any       `json:"tool_calls,omitempty"`
		Images []llm.Image `json:"images,omitempty"`
	}{msg, calls, msg.Images}
}

func (d debugRecorder) messages(messages []llm.Message) []int {
	refs := make([]int, len(messages))
	for i, msg := range messages {
		refs[i] = d.journal.intern(debugMessage(msg))
	}
	return refs
}

func (a *Agent) completeRecorded(ctx context.Context, req llm.Request, stream llm.StreamCallback) (llm.Response, error) {
	d := a.debug
	if d.journal == nil {
		return a.provider.Complete(ctx, req, stream)
	}
	d.record("request", struct {
		llm.Request
		Provider string
		Messages []int
		Tools    int
	}{req, a.provider.Name(), d.messages(req.Messages), d.journal.intern(req.Tools)}, nil)

	// Join consecutive chunks so a secret split across tokens can be redacted.
	var chunks []map[string]string
	var buf strings.Builder
	var kind llm.StreamKind
	flush := func() {
		if buf.Len() == 0 {
			return
		}
		key := "output"
		if kind == llm.StreamThinking {
			key = "thinking"
		}
		chunks = append(chunks, map[string]string{key: buf.String()})
		buf.Reset()
	}
	callback := stream
	if stream != nil {
		callback = func(event llm.StreamEvent) {
			if event.Kind != kind {
				flush()
				kind = event.Kind
			}
			buf.WriteString(event.Text)
			stream(event)
		}
	}
	response, err := a.provider.Complete(ctx, req, callback)
	flush()
	d.record("response", struct {
		llm.Response
		Message any
		Stream  []map[string]string `json:"stream,omitempty"`
	}{response, debugMessage(response.Message), chunks}, err)
	return response, err
}

func (d debugRecorder) tool(call llm.ToolCall, result llm.ToolResult, err error) {
	d.record("tool_result", map[string]any{"call": debugCall(call), "result": result}, err)
}
