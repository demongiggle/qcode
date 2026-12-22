package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"qcode/internal/llm"
	"qcode/internal/session"
)

// DefaultConsultationTimeout includes time spent behind an agent's existing work.
const DefaultConsultationTimeout = 5 * time.Minute

type ConsultationRequest struct {
	AgentID string `json:"agent_id"`
	Prompt  string `json:"prompt"`
}

type ConsultationReply struct {
	Steers    []session.SteeringInput `json:"user_steering,omitempty"`
	AgentID   string                  `json:"agent_id"`
	RequestID string                  `json:"request_id,omitempty"`
	Status    string                  `json:"status"`
	Response  string                  `json:"response,omitempty"`
	Error     string                  `json:"error,omitempty"`
}

func (m *AgentManager) SetConsultationTimeout(timeout time.Duration) error {
	if timeout <= 0 {
		return fmt.Errorf("agent timeout must be positive")
	}
	m.mu.Lock()
	m.consultationTimeout = timeout
	m.mu.Unlock()
	return nil
}

// Consult dispatches the entire batch before waiting. Errors belong to individual
// replies; only caller cancellation or manager shutdown fails the overall call.
func (m *AgentManager) Consult(ctx context.Context, requests []ConsultationRequest) ([]ConsultationReply, error) {
	return m.consult(ctx, requests, "")
}

func (m *AgentManager) consult(ctx context.Context, requests []ConsultationRequest, actor string) ([]ConsultationReply, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(requests) == 0 || len(requests) > DefaultMaxAgents-1 {
		return nil, fmt.Errorf("consultation requires between 1 and %d requests", DefaultMaxAgents-1)
	}
	seen := map[string]bool{}
	for _, request := range requests {
		if request.AgentID == "" || request.AgentID == "main" || strings.TrimSpace(request.Prompt) == "" || seen[request.AgentID] {
			return nil, fmt.Errorf("consultation requires distinct non-main agent IDs and non-empty prompts")
		}
		seen[request.AgentID] = true
	}
	m.mu.Lock()
	if m.shutdown {
		m.mu.Unlock()
		return nil, ErrManagerClosed
	}
	timeout := m.consultationTimeout
	// External callers may consult as well as the running main agent. Register
	// with Shutdown before spawning waiters or publishing events.
	m.wg.Add(1)
	m.mu.Unlock()
	defer m.wg.Done()
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline, _ := waitCtx.Deadline()
	pending := make([]*promptRequest, len(requests))
	replies := make([]ConsultationReply, len(requests))
	for i, request := range requests {
		replies[i].AgentID = request.AgentID
		var err error
		if err = waitCtx.Err(); err == nil {
			if strings.TrimSpace(request.Prompt) == "" {
				err = fmt.Errorf("task must not be empty")
			} else {
				m.mu.Lock()
				pending[i], _, err = m.submitRequestLocked(session.PromptSubmission{AgentID: request.AgentID, Prompt: strings.TrimSpace(request.Prompt), Source: "consultation", Actor: actor}, deadline, false)
				m.mu.Unlock()
			}
		}
		if err != nil {
			replies[i].Status, replies[i].Error = requestStatus(err), err.Error()
			m.mu.Lock()
			m.recordConsultationEventLocked(session.ConsultationEvent{AgentID: request.AgentID, Status: replies[i].Status, Error: err.Error()})
			m.mu.Unlock()
		}
	}
	var waiters sync.WaitGroup
	for i, req := range pending {
		if req == nil {
			continue
		}
		waiters.Add(1)
		go func(i int, req *promptRequest) {
			defer waiters.Done()
			select {
			case <-req.done:
			case <-waitCtx.Done():
				m.abortRequest(req, waitCtx.Err())
			case <-m.ctx.Done():
				m.abortRequest(req, context.Canceled)
			}
			// Completion, expiry, and cancellation all close done exactly once.
			<-req.done
			m.mu.RLock()
			for _, item := range m.work[req.journalIndex].Steers {
				if item.State == session.InputDelivered {
					replies[i].Steers = append(replies[i].Steers, item)
				}
			}
			m.mu.RUnlock()
			replies[i].RequestID = req.id
			replies[i].Status = requestStatus(req.err)
			if req.err != nil {
				replies[i].Error = req.err.Error()
			} else {
				replies[i].Response = truncateUTF8(req.result.Response, maxHandoffBytes)
			}
		}(i, req)
	}
	waiters.Wait()
	if ctx.Err() != nil {
		return replies, ctx.Err()
	}
	if m.ctx.Err() != nil {
		return replies, ErrManagerClosed
	}
	return replies, nil
}

// abortRequest never cancels whichever other request happens to be active in
// this agent. An uncooperative running provider keeps its slot until it exits;
// its late output cannot overwrite the expired request's recorded outcome.
func (m *AgentManager) abortRequest(req *promptRequest, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if req.finished {
		return
	}
	s := m.sessions[req.targetID]
	if s == nil {
		return
	}
	if s.active == req {
		req.abortErr = err
		m.completeRequestLocked(req, "", err, s.summary.ChangedFiles)
		s.cancel()
		return
	}
	if req := s.removeQueued(req.id); req != nil {
		s.summary.QueueDepth = len(s.queue)
		// Emit before releasing the waiter so a FlushEvents barrier sent by
		// the just-unblocked waiter cannot overtake this notification.
		if m.recordRequestLocked(req, "", err, nil) {
			m.emitLocked(s.summary, 0)
			close(req.done)
		}
		return
	}
}

func requestStatus(err error) string {
	switch {
	case err == nil:
		return "completed"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed_out"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	default:
		return "failed"
	}
}

// recordRequestLocked records the outcome without releasing waiters. Callers
// that emit a terminal event close req.done themselves after the event is
// queued, so a FlushEvents barrier sent by a just-unblocked waiter cannot
// overtake the notification. It reports whether this call recorded the
// outcome (a previously aborted request is already finished and released).
func (m *AgentManager) recordRequestLocked(req *promptRequest, response string, err error, files []string) bool {
	if req.finished {
		return false
	}
	m.cancelSteersLocked(req)
	// Cancelled queued prompts never transfer their attachments to the runner.
	if req.input == nil {
		req.images = nil
	}
	req.finished = true
	work := m.recordFinished(req.journalIndex, response, err, files)
	work.HelperOnly = work.HelperOnly || len(m.helperOnlyDirsLocked(req.targetID)) > 0
	m.storeResultLocked(req, PromptResult{RequestID: req.id, TargetID: req.targetID, Response: work.Response}, err)
	if work.Consultation {
		m.recordConsultationEventLocked(session.ConsultationEvent{
			AgentID: work.AgentID, RequestID: work.RequestID, Status: work.Status,
			Error: work.Error, Elapsed: work.Finished.Sub(work.Created),
		})
	}
	return true
}

func (m *AgentManager) completeRequestLocked(req *promptRequest, response string, err error, files []string) {
	if m.recordRequestLocked(req, response, err, files) {
		close(req.done)
	}
}

func (m *AgentManager) ConsultationEvents(after uint64) []session.ConsultationEvent {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return eventsAfter(m.consultationEvents, after)
}

func (t *managedToolset) consult(ctx context.Context, arguments json.RawMessage) (llm.ToolResult, error) {
	var args struct {
		Requests []ConsultationRequest `json:"requests"`
	}
	if err := json.Unmarshal(arguments, &args); err != nil {
		return llm.ToolResult{}, fmt.Errorf("invalid consult_agents arguments: %w", err)
	}
	replies, err := t.manager.consult(ctx, args.Requests, t.id)
	if err != nil {
		return llm.ToolResult{}, err
	}
	t.manager.mu.RLock()
	for i := range replies {
		reply := &replies[i]
		if extra := t.manager.helperOnlyDirsLocked(reply.AgentID); len(extra) > 0 {
			reply.Steers = nil
			reply.Error = ""
			reply.Response = sharedReply(reply.Response, extra)
		}
	}
	t.manager.mu.RUnlock()
	data, _ := json.Marshal(replies)
	return llm.ToolResult{Output: string(data)}, nil
}
