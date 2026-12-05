package agent

import "qcode/internal/settings"

// AllowedAgentModel describes a configured provider/model pair and its role.
type AllowedAgentModel = settings.AllowedAgentModel

// AllowedAgentView is the tool-facing row enriched with live thinking data.
type AllowedAgentView struct {
	Available         bool     `json:"available"`
	UnavailableReason string   `json:"unavailable_reason,omitempty"`
	Provider          string   `json:"provider"`
	Model             string   `json:"model"`
	Role              string   `json:"role"`
	ThinkingLevels    []string `json:"thinking_levels"`
	ThinkingDefault   string   `json:"thinking_default"`
}

// SetAllowedAgentModels replaces the in-memory roster used by
// list_allow_agent_models. Empty makes children use main's current provider/model.
func (m *AgentManager) SetAllowedAgentModels(entries []AllowedAgentModel) {
	normalized, _ := settings.NormalizeAllowedAgentModels(entries, nil)
	m.mu.Lock()
	m.allowedModels = normalized
	m.mu.Unlock()
}

// AllowedAgentModels returns a copy of the in-memory roster.
func (m *AgentManager) AllowedAgentModels() []AllowedAgentModel {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.allowedModels == nil {
		return nil
	}
	out := append([]AllowedAgentModel(nil), m.allowedModels...)
	if len(out) == 0 {
		return []AllowedAgentModel{}
	}
	return out
}
