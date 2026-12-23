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
	return eventsAfter(m.delegationEvents, after)
}

// formatDelegationCallback builds the automatic prompt queued for main
// when a delegated sub-agent task finishes. The text is framed as untrusted
// reference data. Keep every result intact, including when callbacks merge.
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
		b.WriteString(task)
	}
	if status == "completed" {
		if response != "" {
			b.WriteString("\nOutcome: ")
			b.WriteString(response)
		}
	} else if errText != "" {
		b.WriteString("\nError: ")
		b.WriteString(errText)
	}
	if len(files) > 0 {
		joined := strings.Join(files, ",")
		if strings.TrimSpace(joined) != "" {
			b.WriteString("\nFiles: ")
			b.WriteString(joined)
		}
	}
	return b.String()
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
	event := session.DelegationEvent{
		AgentID: completed.targetID, RequestID: completed.id,
		Status: status, Error: errText, Elapsed: elapsed,
	}
	main, ok := m.sessions["main"]
	if !ok {
		m.recordDelegationEventLocked(event, 0)
		return
	}
	task := completed.prompt
	if extra := m.helperOnlyDirsLocked(completed.targetID); len(extra) > 0 {
		response = sharedReply(response, extra)
		task, errText = "", ""
		parent := main.runner.directorySettings().(directorySelection)
		helper := m.sessions[completed.targetID].runner.directorySettings().(directorySelection)
		var shared []string
		for _, file := range files {
			if parent.IncludesChangedFile(file) && helper.IncludesChangedFile(file) {
				shared = append(shared, file)
			}
		}
		files = shared
	}
	callbackText := formatDelegationCallback(completed.targetID, completed.id, status, task, response, errText, files)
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
		previousBytes := len(pending.prompt)
		merged := pending.prompt + "\n\n---\n\n" + callbackText
		pending.prompt = merged
		pending.files = mergeDelegationFiles(pending.files, files)
		m.work[pending.journalIndex].Prompt = merged
		m.work[pending.journalIndex].ChangedFiles = append([]string(nil), pending.files...)
		event.CallbackID = pending.id
		event.CallbackBytes = len(merged)
		m.recordDelegationEventLocked(event, len(merged)-previousBytes)
		main.summary.QueueDepth = len(main.queue)
		m.emitLocked(main.summary, 0)
		return
	}
	// Also merge into a currently queued tail when main is busy but the
	// active task itself is a callback being processed? No: active work is
	// already running, so queue a new FIFO entry instead.
	requestID, ok := m.allocateRequestID()
	if !ok {
		return
	}

	req := &promptRequest{
		id: requestID, targetID: "main",
		prompt: callbackText, source: delegationCallbackSource, actor: completed.targetID,
		done:  make(chan struct{}),
		files: append([]string(nil), files...),
	}
	req.journalIndex = m.recordQueued(req, main.summary)
	event.CallbackID = req.id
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
			m.recordDelegationEventLocked(event, 0)
			return
		}
		main.summary.QueueDepth = main.enqueue(req)
		m.emitLocked(main.summary, 0)
	}
	event.CallbackBytes = len(callbackText)
	m.recordDelegationEventLocked(event, len(callbackText))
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
