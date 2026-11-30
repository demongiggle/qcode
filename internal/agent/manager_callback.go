package agent

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"qcode/internal/prompt"
	"qcode/internal/session"
)

// DelegationEvents returns durable sub-agent completion callbacks after a cursor.
// Consumers replay the log instead of relying on the buffered event channel.
func (m *AgentManager) DelegationEvents(after uint64) []session.DelegationEvent {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if after >= uint64(len(m.delegationEvents)) {
		return nil
	}
	return append([]session.DelegationEvent(nil), m.delegationEvents[after:]...)
}

func (m *AgentManager) recordDelegationEventLocked(event session.DelegationEvent) {
	event.Sequence = uint64(len(m.delegationEvents)) + 1
	event.Time = time.Now().UTC()
	m.delegationEvents = append(m.delegationEvents, event)
	// The channel is only a wakeup. Consumers replay the durable log after
	// every event, so saturation cannot lose delegation outcomes.
	select {
	case m.events <- ManagerEvent{Delegation: true}:
	default:
	}
}

// formatDelegationCallback builds the bounded automatic prompt queued for main
// when a delegated sub-agent task finishes. The text is framed as untrusted
// reference data; full findings stay in the work journal for search/consult.
func formatDelegationCallback(agentID, requestID, status, task, response, errText string, files []string) string {
	var b strings.Builder
	b.WriteString(prompt.DelegationCallbackReference)
	b.WriteString("\nAgent: ")
	b.WriteString(agentID)
	b.WriteString(" Request: ")
	b.WriteString(requestID)
	b.WriteString(" Status: ")
	b.WriteString(status)
	if task != "" {
		b.WriteString("\nTask: ")
		b.WriteString(truncateUTF8(task, 512))
	}
	if status == "completed" {
		if response != "" {
			b.WriteString("\nOutcome: ")
			b.WriteString(truncateUTF8(strings.TrimSpace(response), maxHandoffBytes))
		}
	} else if errText != "" {
		b.WriteString("\nError: ")
		b.WriteString(truncateUTF8(errText, 1024))
	}
	if len(files) > 0 {
		joined := truncateUTF8(strings.Join(files, ","), 256)
		if strings.TrimSpace(joined) != "" {
			b.WriteString("\nFiles: ")
			b.WriteString(joined)
		}
	}
	return truncateUTF8(b.String(), 2*maxHandoffBytes)
}

// enqueueDelegationCallbackLocked queues one automatic callback for main when a
// delegated sub-agent request finishes. It must be called with m.mu held.
// Idle main starts immediately via the normal FIFO path; busy main queues
// behind current work. Consecutive completions merge into the last pending
// callback to avoid filling the queue one-by-one.
func (m *AgentManager) enqueueDelegationCallbackLocked(completed *promptRequest, status, response, errText string, files []string, elapsed time.Duration) {
	if completed == nil || completed.source != delegationSource {
		return
	}
	if completed.targetID == "main" {
		return
	}
	if m.shutdown {
		return
	}
	main, ok := m.sessions["main"]
	if !ok {
		m.recordDelegationEventLocked(session.DelegationEvent{
			AgentID: completed.targetID, RequestID: completed.id,
			Status: status, Error: truncateUTF8(errText, 1024), Elapsed: elapsed,
		})
		return
	}
	callbackText := formatDelegationCallback(completed.targetID, completed.id, status, completed.prompt, response, errText, files)
	// Coalesce into the last pending callback so a burst of completions
	// produces one main wakeup instead of one queue entry per sub-agent.
	for i := len(main.queue) - 1; i >= 0; i-- {
		pending := main.queue[i]
		if pending.source != delegationCallbackSource || pending.finished {
			continue
		}
		// Only merge into the tail callback; older entries keep FIFO order.
		if i != len(main.queue)-1 {
			break
		}
		merged := pending.prompt + "\n\n---\n\n" + callbackText
		merged = truncateUTF8(merged, 2*maxHandoffBytes)
		pending.prompt = merged
		pending.files = mergeDelegationFiles(pending.files, files)
		m.work[pending.journalIndex].Prompt = merged
		m.work[pending.journalIndex].ChangedFiles = append([]string(nil), pending.files...)
		m.recordDelegationEventLocked(session.DelegationEvent{
			AgentID: completed.targetID, RequestID: completed.id,
			CallbackID: pending.id, Status: status,
			Error: truncateUTF8(errText, 1024), Elapsed: elapsed,
		})
		main.summary.QueueDepth = len(main.queue)
		m.emitLocked(main.summary, 0)
		return
	}
	// Also merge into a currently queued tail when main is busy but the
	// active task itself is a callback being processed? No: active work is
	// already running, so queue a new FIFO entry instead.
	if m.nextRequestID == ^uint64(0) {
		return
	}
	m.nextRequestID++
	req := &promptRequest{
		id: fmt.Sprintf("request-%d", m.nextRequestID), targetID: "main",
		prompt: callbackText, source: delegationCallbackSource, actor: completed.targetID,
		done: make(chan struct{}), journalIndex: len(m.work),
		files: append([]string(nil), files...),
	}
	m.work = append(m.work, session.WorkRecord{
		Source: req.source, Actor: req.actor, RequestID: req.id, AgentID: "main", AgentName: main.summary.Name, Model: main.summary.Model,
		Prompt: req.prompt, Status: "queued", Created: time.Now().UTC(), ChangedFiles: append([]string(nil), files...),
	})
	if main.active == nil {
		m.startRequestLocked("main", main, req)
	} else {
		if len(main.queue) >= m.queueLimit {
			// Queue full: keep the completion searchable via the journal and
			// the delegation event log instead of dropping it silently.
			// Mark the callback record as failed so resume does not revive it.
			m.work[req.journalIndex].Status = "failed"
			m.work[req.journalIndex].Error = fmt.Sprintf("main queue is full (limit %d)", m.queueLimit)
			m.work[req.journalIndex].Finished = time.Now().UTC()
			m.recordDelegationEventLocked(session.DelegationEvent{
				AgentID: completed.targetID, RequestID: completed.id,
				CallbackID: req.id, Status: status,
				Error: truncateUTF8(errText, 1024), Elapsed: elapsed,
			})
			return
		}
		main.queue = append(main.queue, req)
		main.summary.QueueDepth = len(main.queue)
		m.emitLocked(main.summary, 0)
	}
	m.recordDelegationEventLocked(session.DelegationEvent{
		AgentID: completed.targetID, RequestID: completed.id,
		CallbackID: req.id, Status: status,
		Error: truncateUTF8(errText, 1024), Elapsed: elapsed,
	})
}

// mergeDelegationFiles unions delegated ChangedFiles for coalesced main
// callbacks, preserving sorted order for stable prompts and tests.
func mergeDelegationFiles(dst, src []string) []string {
	if len(src) == 0 {
		return dst
	}
	seen := make(map[string]bool, len(dst)+len(src))
	for _, p := range dst {
		if strings.TrimSpace(p) != "" {
			seen[p] = true
		}
	}
	for _, p := range src {
		if strings.TrimSpace(p) != "" {
			seen[p] = true
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}
