package agent

import (
	"context"
	"slices"
	"strings"
	"time"

	"qcode/internal/session"
)

// Each agent has one FIFO and at most one active request, guarded by the manager lock.
type promptScheduler struct {
	cancel       context.CancelFunc
	started      time.Time
	active       *promptRequest
	queue        []*promptRequest
	latestPrompt string
}

func (s *promptScheduler) begin(parent context.Context, req *promptRequest) (context.Context, context.CancelFunc) {
	var runCtx context.Context
	var cancel context.CancelFunc
	if req.deadline.IsZero() {
		runCtx, cancel = context.WithCancel(parent)
	} else {
		runCtx, cancel = context.WithDeadline(parent, req.deadline)
	}
	s.active = req
	s.cancel = cancel
	s.started = time.Now()
	if req.source != delegationCallbackSource && !req.compact && !strings.HasPrefix(req.prompt, "/") {
		s.latestPrompt = req.prompt
	}
	return runCtx, cancel
}

func (s *promptScheduler) finishRun() time.Duration {
	s.active = nil
	s.cancel = nil
	return time.Since(s.started)
}

func (s *promptScheduler) enqueue(req *promptRequest) int {
	s.queue = append(s.queue, req)
	return len(s.queue)
}

func (s *promptScheduler) dequeue() *promptRequest {
	req := s.queue[0]
	s.queue[0] = nil
	s.queue = s.queue[1:]
	return req
}

func (s *promptScheduler) removeQueued(id string) *promptRequest {
	for i, req := range s.queue {
		if req.id == id {
			s.queue = slices.Delete(s.queue, i, i+1)
			return req
		}
	}
	return nil
}

func (s *promptScheduler) pending(id string) bool {
	if s.active != nil && s.active.id == id {
		return true
	}
	for _, req := range s.queue {
		if req.id == id {
			return true
		}
	}
	return false
}

func (s *promptScheduler) queuedPrompts() []session.QueuedPrompt {
	items := make([]session.QueuedPrompt, len(s.queue))
	for i, req := range s.queue {
		prompt := req.prompt
		if req.source == delegationCallbackSource {
			prompt = "Sub-agent callback"
		}
		items[i] = session.QueuedPrompt{RequestID: req.id, Prompt: prompt, Source: req.source, Actor: req.actor, Intent: session.IntentQueue, State: session.InputPending}
	}
	return items
}

func (s *promptScheduler) cancelTask(observedID string) error {
	if s.active == nil || s.active.id != observedID || s.cancel == nil {
		return ErrStaleTask
	}
	s.cancel()
	return nil
}
