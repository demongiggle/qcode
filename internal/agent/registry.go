package agent

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
)

type agentRegistry struct {
	sessions map[string]*managedSession
	closed   map[string]struct{}
	order    []string
	nextID   int
	max      int
}

func (m *agentRegistry) register(s *managedSession) error {
	id := s.summary.ID
	if _, exists := m.sessions[id]; exists {
		return fmt.Errorf("agent %q already exists", id)
	}
	if len(m.sessions) >= m.max {
		return fmt.Errorf("agent limit reached (%d including main)", m.max)
	}
	m.sessions[id] = s
	m.order = append(m.order, id)
	return nil
}

func (m *agentRegistry) unregister(id string) {
	delete(m.sessions, id)
	m.closed[id] = struct{}{}
	for i, candidate := range m.order {
		if candidate == id {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
}

func (m *agentRegistry) summaries() []AgentSummary {
	result := make([]AgentSummary, 0, len(m.order))
	for _, id := range m.order {
		if s := m.sessions[id]; s != nil {
			result = append(result, cloneSummary(s.summary))
		}
	}
	return result
}

func (m *agentRegistry) closedIDs() []string {
	ids := make([]string, 0, len(m.closed))
	for id := range m.closed {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (m *agentRegistry) runner(id string) (*Agent, bool) {
	s, ok := m.sessions[id]
	if !ok {
		return nil, false
	}
	return s.runner, true
}

func (m *agentRegistry) availableSession(id string) (*managedSession, error) {
	s, ok := m.sessions[id]
	if !ok {
		if _, closed := m.closed[id]; closed {
			return nil, fmt.Errorf("%w %q", ErrClosedAgent, id)
		}
		return nil, fmt.Errorf("%w %q", ErrUnknownAgent, id)
	}
	if s.summary.Status == StatusClosing {
		return nil, fmt.Errorf("%w %q", ErrClosedAgent, id)
	}
	return s, nil
}

func (s *managedSession) finishSummary(outcome string, err error) {
	if err == nil {
		s.summary.Status = StatusCompleted
		s.summary.LastOutcome = truncateUTF8(strings.TrimSpace(outcome), maxHandoffBytes)
		s.summary.Error = ""
	} else if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.summary.Status = StatusCancelled
		s.summary.Error = ""
		if errors.Is(err, context.DeadlineExceeded) {
			s.summary.Error = "Agent consultation timed out"
		}
	} else {
		// Provider, network, and tool errors are routinely transient. Keep the
		// error for the tab and roster, but leave every agent ready for its next
		// prompt without requiring a session reset.
		s.summary.Status = StatusIdle
		s.summary.Error = truncateUTF8(err.Error(), 1024)
	}
	s.summary.QueueDepth = len(s.queue)
}

func (m *agentRegistry) allocateAgentID() (string, error) {
	if len(m.sessions) >= m.max {
		return "", fmt.Errorf("agent limit reached (%d including main)", m.max)
	}
	m.nextID++
	return fmt.Sprintf("agent-%d", m.nextID), nil
}
