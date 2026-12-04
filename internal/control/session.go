package control

import (
	"encoding/json"

	"qcode/internal/agent"
	"qcode/internal/session"
)

// SessionHostFactory supplies the application-specific provider and tool wiring
// for a replacement host. The caller owns each successfully prepared host.
type SessionHostFactory func(saved map[string]agent.SavedState) *Host

func (factory SessionHostFactory) Restore(snap session.Snapshot) (*Host, error) {
	saved := make(map[string]agent.SavedState, len(snap.Agents))
	for _, item := range snap.Agents {
		var state agent.SavedState
		if err := json.Unmarshal(item.State, &state); err != nil {
			return nil, err
		}
		saved[item.Summary.ID] = state
	}
	host := factory(saved)
	if err := host.RestoreAgents(snap.Agents, snap.NextID); err != nil {
		host.Shutdown()
		return nil, err
	}
	if err := host.RestoreWorkHistory(snap.Work); err != nil {
		host.Shutdown()
		return nil, err
	}
	return host, nil
}

func (factory SessionHostFactory) Fresh(main session.SavedAgent) (*Host, error) {
	var state agent.SavedState
	if err := json.Unmarshal(main.State, &state); err != nil {
		return nil, err
	}
	host := factory(map[string]agent.SavedState{"main": state})
	if _, err := host.CreateMain(state.Model); err != nil {
		host.Shutdown()
		return nil, err
	}
	runner, _ := host.Agent("main")
	if err := runner.RestoreFreshState(main.State); err != nil {
		host.Shutdown()
		return nil, err
	}
	return host, nil
}
