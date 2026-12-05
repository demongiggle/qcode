package config

import "qcode/internal/settings"

type AllowedAgentModel = settings.AllowedAgentModel

// Agents holds the human-curated roster of models main may use for sub-agents.
// An empty roster uses main's current provider and model.
type Agents struct {
	AllowModels []AllowedAgentModel `toml:"allow_models"`
}

const (
	AgentRoleSmart    = settings.AgentRoleSmart
	AgentRoleBalanced = settings.AgentRoleBalanced
	AgentRoleCheap    = settings.AgentRoleCheap
)

// NormalizedAllowedAgentModels returns the valid roster for the merged config.
func (c Config) NormalizedAllowedAgentModels() []AllowedAgentModel {
	normalized, _ := settings.NormalizeAllowedAgentModels(c.Agents.AllowModels, c.HasProvider)
	return normalized
}

// An explicit empty list overrides lower layers. Provider membership is
// resolved after all layers are merged, so this stage checks syntax only.
func mergeAllowedAgentModels(dst *Agents, incoming Agents) {
	if incoming.AllowModels != nil {
		dst.AllowModels, _ = settings.NormalizeAllowedAgentModels(incoming.AllowModels, nil)
	}
}
