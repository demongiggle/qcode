package agent

import (
	"fmt"
	"time"

	"qcode/internal/session"
)

type eventHub struct {
	events             chan ManagerEvent
	delegationEvents   []session.DelegationEvent
	consultationEvents []session.ConsultationEvent
	steeringEvents     []session.SteeringEvent
}

func (m *eventHub) emitLocked(summary AgentSummary, duration time.Duration) {
	m.emitEventLocked(ManagerEvent{Agent: summary, Duration: duration})
}

func (m *eventHub) emitEventLocked(event ManagerEvent) {
	event.Agent = cloneSummary(event.Agent)
	select {
	case m.events <- event:
	default:
	}
}

func (m *eventHub) recordConsultationEventLocked(event session.ConsultationEvent) {
	event.Sequence = uint64(len(m.consultationEvents)) + 1
	event.Time = time.Now().UTC()
	m.consultationEvents = append(m.consultationEvents, event)
	// The channel is only a wakeup. Consumers replay the durable log after
	// every event, so saturation cannot lose consultation outcomes.
	m.emitEventLocked(ManagerEvent{Consultation: true})
}

func (m *eventHub) recordDelegationEventLocked(event session.DelegationEvent, addedBytes int) {
	// A merge adds only the separator and new callback to the session total.
	if n := len(m.delegationEvents); n > 0 {
		event.TotalCallbackBytes = m.delegationEvents[n-1].TotalCallbackBytes
	}
	event.TotalCallbackBytes += int64(addedBytes)
	event.Sequence = uint64(len(m.delegationEvents)) + 1
	event.Time = time.Now().UTC()
	m.delegationEvents = append(m.delegationEvents, event)
	// The channel is only a wakeup. Consumers replay the durable log after
	// every event, so saturation cannot lose delegation outcomes.
	m.emitEventLocked(ManagerEvent{Delegation: true})
}

func (m *eventHub) recordSteeringEventLocked(id string, item session.SteeringInput) {
	m.steeringEvents = append(m.steeringEvents, session.SteeringEvent{Sequence: uint64(len(m.steeringEvents) + 1), AgentID: id, Input: item})
}

func validateEventSequences(saved *session.WorkHistory) error {
	for i, event := range saved.Events {
		if event.Sequence != uint64(i+1) {
			return fmt.Errorf("invalid consultation event sequence")
		}
	}
	for i, event := range saved.SteeringEvents {
		if event.Sequence != uint64(i+1) {
			return fmt.Errorf("invalid steering event sequence")
		}
	}
	for i, event := range saved.Delegations {
		if event.Sequence != uint64(i+1) {
			return fmt.Errorf("invalid delegation event sequence")
		}
	}
	return nil
}

func (m *eventHub) restoreEvents(saved *session.WorkHistory) {
	m.steeringEvents = append([]session.SteeringEvent(nil), saved.SteeringEvents...)
	m.consultationEvents = append([]session.ConsultationEvent(nil), saved.Events...)
	m.delegationEvents = append([]session.DelegationEvent(nil), saved.Delegations...)
}

// Sequence numbers start at one and restored logs must be contiguous.
func eventsAfter[T any](events []T, after uint64) []T {
	if after >= uint64(len(events)) {
		return nil
	}
	return append([]T(nil), events[after:]...)
}
